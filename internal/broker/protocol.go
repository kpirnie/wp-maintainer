// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/malwarescanner"
	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

const gitRoute = "/v1/git/preflight"

// Site binds an application site and path to a dedicated host checkout.
type Site struct {
	Health                         map[string]HealthEndpoint `json:"health_endpoints,omitempty"`
	Components                     []ComponentArchive        `json:"component_packages,omitempty"`
	Core                           *CorePackage              `json:"core_package,omitempty"`
	ID                             int64                     `json:"id"`
	Application                    string                    `json:"application_path"`
	Host                           string                    `json:"host_path"`
	Source                         string                    `json:"source_path,omitempty"`
	WPCLIImage                     string                    `json:"wp_cli_image,omitempty"`
	StagingDatabase                *WordPressDatabase        `json:"staging_database,omitempty"`
	ProductionDatabase             *WordPressDatabase        `json:"production_database,omitempty"`
	DatabaseRefreshCandidate       *DatabaseRefreshCandidate `json:"database_refresh_candidate,omitempty"`
	DatabaseCutover                *DatabaseCutover          `json:"database_cutover,omitempty"`
	DatabaseTransferTimeoutSeconds int                       `json:"database_transfer_timeout_seconds,omitempty"`
	Remote                         *Remote                   `json:"remote,omitempty"`
}

type request struct {
	SiteID int64  `json:"site_id"`
	Path   string `json:"path"`
}

// ReadToken reads a private 32-byte credential shared by the broker and primary process.
func ReadToken(name string) (string, error) {
	info, err := os.Stat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != 32 {
		return "", errors.New("broker token must be a private 32-byte file")
	}
	file, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 || opened.Size() != 32 {
		return "", errors.New("broker token changed while opening")
	}
	var token [32]byte
	defer clear(token[:])
	if _, err := io.ReadFull(file, token[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(token[:]), nil
}

// Handler serves authenticated, allowlisted Git inspection operations.
func Handler(engine Engine, sites []Site, token string) (http.Handler, error) {
	if len(token) != 43 {
		return nil, errors.New("invalid broker token")
	}
	if engine.SyncArtifacts != "" {
		if err := safeArtifactRoot(engine.SyncArtifacts); err != nil {
			return nil, err
		}
	}
	registered := make(map[int64]Site, len(sites))
	probes := make(map[int64]*remoteProbe)
	health := make(map[int64]map[string]*healthProbe)
	for _, site := range sites {
		if site.DatabaseTransferTimeoutSeconds < 0 || site.DatabaseTransferTimeoutSeconds > maxDatabaseTransferSeconds {
			return nil, fmt.Errorf("database transfer timeout for site %d must be between 0 and %d seconds", site.ID, maxDatabaseTransferSeconds)
		}
		if site.WPCLIImage != "" && (len(site.WPCLIImage) > 255 || !wpCLIImage.MatchString(site.WPCLIImage)) {
			return nil, fmt.Errorf("WP-CLI image for site %d must be pinned by SHA-256 digest", site.ID)
		}
		for _, registration := range []struct {
			scope    string
			database *WordPressDatabase
		}{{"staging", site.StagingDatabase}, {"production", site.ProductionDatabase}} {
			if registration.database != nil {
				if err := registration.database.validate(site, engine.SyncArtifacts); err != nil {
					return nil, fmt.Errorf("validate %s database for site %d: %w", registration.scope, site.ID, err)
				}
			}
		}
		if staging, production := site.StagingDatabase, site.ProductionDatabase; staging != nil {
			if health, ok := site.Health["production"]; ok &&
				(sameDatabaseURL(staging.HomeURL, health.URL) || sameDatabaseURL(staging.SiteURL, health.URL)) {
				return nil, errors.New("staging database URLs overlap the registered production health URL")
			}
			if production != nil && (staging.PasswordFile == production.PasswordFile ||
				(staging.Socket == production.Socket && (strings.EqualFold(staging.Name, production.Name) || staging.User == production.User)) ||
				sameDatabaseURL(staging.HomeURL, production.HomeURL) || sameDatabaseURL(staging.SiteURL, production.SiteURL)) {
				return nil, errors.New("production and staging databases require distinct identities and credentials")
			}
		}
		if site.DatabaseRefreshCandidate != nil {
			if _, err := site.DatabaseRefreshCandidate.database(site, engine.SyncArtifacts); err != nil {
				return nil, fmt.Errorf("validate database refresh candidate for site %d: %w", site.ID, err)
			}
		}
		if site.DatabaseCutover != nil {
			if _, err := site.DatabaseCutover.database(site, engine.SyncArtifacts); err != nil {
				return nil, fmt.Errorf("validate database cutover for site %d: %w", site.ID, err)
			}
		}
		if err := validateComponentArchives(site); err != nil {
			return nil, fmt.Errorf("validate component packages for site %d: %w", site.ID, err)
		}
		if site.Core != nil {
			if err := validateCorePackage(*site.Core); err != nil {
				return nil, fmt.Errorf("validate core package for site %d: %w", site.ID, err)
			}
			if overlap(site.Core.Path, site.Host) || (site.Source != "" && overlap(site.Core.Path, site.Source)) ||
				(engine.SyncArtifacts != "" && overlap(site.Core.Path, engine.SyncArtifacts)) {
				return nil, errors.New("core package overlaps a site workspace or artifact directory")
			}
		}
		if engine.SyncArtifacts != "" && (overlap(engine.SyncArtifacts, site.Host) ||
			(site.Source != "" && overlap(engine.SyncArtifacts, site.Source))) {
			return nil, errors.New("sync artifacts overlap a registered workspace")
		}
		if site.ID <= 0 || !filepath.IsAbs(site.Application) || filepath.Clean(site.Application) != site.Application {
			return nil, errors.New("invalid broker site registration")
		}
		if _, exists := registered[site.ID]; exists {
			return nil, errors.New("duplicate broker site registration")
		}
		if err := safeWorkspace(site.Host); err != nil {
			return nil, fmt.Errorf("validate broker site %d: %w", site.ID, err)
		}
		if site.Source != "" {
			if err := safeDirectory(site.Source); err != nil || overlap(site.Source, site.Host) {
				return nil, fmt.Errorf("validate production snapshot registration for site %d", site.ID)
			}
		}
		for _, previous := range registered {
			if refreshSchemaOverlapsSite(site, previous) || refreshSchemaOverlapsSite(previous, site) {
				return nil, errors.New("refresh schema overlaps another site's registered database")
			}
			if site.StagingDatabase != nil && previous.StagingDatabase != nil &&
				site.StagingDatabase.Socket == previous.StagingDatabase.Socket &&
				strings.EqualFold(site.StagingDatabase.Name, previous.StagingDatabase.Name) {
				return nil, errors.New("staging database is already registered for another site")
			}
			if overlap(site.Host, previous.Host) || overlap(site.Application, previous.Application) ||
				(site.Source != "" && overlap(site.Source, previous.Host)) ||
				(previous.Source != "" && overlap(previous.Source, site.Host)) {
				return nil, errors.New("overlapping broker site registrations")
			}
		}
		if site.Remote != nil {
			probe, err := makeRemoteProbe(*site.Remote)
			if err != nil {
				return nil, fmt.Errorf("validate Git endpoint for site %d: %w", site.ID, err)
			}
			probes[site.ID] = probe
		}
		if len(site.Health) > 0 {
			health[site.ID] = make(map[string]*healthProbe, len(site.Health))
			for scope, endpoint := range site.Health {
				probe, err := newHealthProbe(scope, endpoint)
				if err != nil {
					return nil, fmt.Errorf("validate health endpoint for site %d: %w", site.ID, err)
				}
				health[site.ID][scope] = probe
			}
		}
		registered[site.ID] = site
	}

	slots := make(chan struct{}, 2)
	mux := http.NewServeMux()
	handle := func(route string, run func(http.ResponseWriter, *http.Request, []byte)) {
		mux.HandleFunc("POST "+route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
			if err != nil {
				http.Error(w, "Invalid checkout request", http.StatusBadRequest)
				return
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				http.Error(w, "Broker is busy", http.StatusServiceUnavailable)
				return
			}
			run(w, r, data)
		})
	}
	siteFor := func(w http.ResponseWriter, input request) (Site, bool) {
		site, ok := registered[input.SiteID]
		if !ok || site.Application != input.Path {
			http.Error(w, "Checkout is outside the broker allowlist", http.StatusForbidden)
			return Site{}, false
		}
		return site, true
	}
	handle(gitRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid checkout request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		state, err := engine.Preflight(r.Context(), site.Host)
		if err != nil {
			log.Printf("broker Git preflight for site %d: %v", site.ID, err)
			if errors.Is(err, ErrGitImageMissing) {
				http.Error(w, err.Error(), http.StatusFailedDependency)
				return
			}
			http.Error(w, "Isolated Git preflight failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, state)
	})
	handle(refsRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input refRequest
		if err := decode(bytes.NewReader(data), &input); err != nil ||
			!gitRemoteName.MatchString(input.Remote) || !validBranches(input.Production, input.Staging) ||
			(input.LocalHead != "" && !validObjectID(input.LocalHead)) || !validUpdatesBranch(input.Updates) {
			http.Error(w, "Invalid Git reference request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		var localUpdates string
		if input.Updates != "" {
			var err error
			localUpdates, err = engine.updatesBranch(r.Context(), site.Host, input.Updates)
			if err != nil {
				localUpdates = "unknown"
				log.Printf("broker Git updates branch check for site %d: %v", site.ID, err)
			}
		}
		probe := probes[site.ID]
		if probe == nil {
			writeBrokerJSON(w, RefCheck{LocalUpdates: localUpdates})
			return
		}
		state, err := probe.check(r.Context(), engine, site.Host, input)
		if err != nil {
			log.Printf("broker Git reference check for site %d: %v", site.ID, err)
			if input.Updates != "" {
				writeBrokerJSON(w, RefCheck{Configured: true, Failed: true, LocalUpdates: localUpdates})
			} else {
				http.Error(w, "Remote Git verification failed", http.StatusBadGateway)
			}
			return
		}
		state.LocalUpdates = localUpdates
		writeBrokerJSON(w, state)
	})
	handle(comparisonRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid comparison request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		result, err := compareSnapshot(r.Context(), site)
		if err != nil {
			log.Printf("broker production comparison for site %d: %v", site.ID, err)
			http.Error(w, "Production comparison failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	var databaseCopies sync.Map
	lockDatabaseCandidate := func(w http.ResponseWriter, site Site) (func(), bool) {
		if site.DatabaseRefreshCandidate == nil {
			return func() {}, true
		}
		key := site.StagingDatabase.Socket + ":" + strings.ToLower(site.DatabaseRefreshCandidate.Name)
		if _, busy := databaseCopies.LoadOrStore(key, struct{}{}); busy {
			http.Error(w, "Database candidate operation is already running", http.StatusConflict)
			return nil, false
		}
		return func() { databaseCopies.Delete(key) }, true
	}
	handle(databaseRefreshCopyRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input databaseCopyRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || (input.Key != "" && !syncKey.MatchString(input.Key)) {
			http.Error(w, "Invalid database refresh copy request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		unlock, idle := lockDatabaseCandidate(w, site)
		if !idle {
			return
		}
		defer unlock()
		var receiptPath string
		if input.Key != "" && site.DatabaseRefreshCandidate != nil {
			if engine.SyncArtifacts == "" {
				writeBrokerJSON(w, databaseExportCheck{State: "receipts_not_configured"})
				return
			}
			var err error
			receiptPath, err = engine.databaseReceiptPath(site, input.Key)
			if err != nil {
				http.Error(w, "Database copy receipts are unavailable", http.StatusBadGateway)
				return
			}
			if saved, err := readDatabaseReceipt(receiptPath); err == nil {
				writeBrokerJSON(w, saved)
				return
			} else if !errors.Is(err, os.ErrNotExist) {
				http.Error(w, "Database copy receipt could not be read", http.StatusBadGateway)
				return
			}
		}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(databaseTransferTimeout(site) + stagingCheckoutTimeout + 85*time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			http.Error(w, "Database transfer deadline could not be set", http.StatusInternalServerError)
			return
		}
		result, err := engine.copyDatabaseCandidate(r.Context(), site)
		if err != nil {
			log.Printf("broker database refresh copy for site %d: %v", site.ID, err)
			http.Error(w, "Database refresh copy failed", http.StatusBadGateway)
			return
		}
		if receiptPath != "" && result.State == "candidate_prepared" {
			if err := saveDatabaseReceipt(receiptPath, result); err != nil {
				log.Printf("broker database refresh receipt for site %d: %v", site.ID, err)
				http.Error(w, "Database copy receipt could not be saved", http.StatusBadGateway)
				return
			}
		}
		writeBrokerJSON(w, result)
	})
	for _, route := range []string{databaseCutoverReadinessRoute, databaseCutoverPlanRoute, databaseCutoverRoute, databaseCutoverReceiptRoute} {
		handle(route, func(w http.ResponseWriter, r *http.Request, data []byte) {
			var input databaseCopyRequest
			readiness := route == databaseCutoverReadinessRoute
			if err := decode(bytes.NewReader(data), &input); err != nil ||
				(readiness && input.Key != "") || (!readiness && !syncKey.MatchString(input.Key)) {
				http.Error(w, "Invalid database cutover plan request", http.StatusBadRequest)
				return
			}
			site, ok := siteFor(w, input.request)
			if !ok {
				return
			}
			activate := route == databaseCutoverRoute
			receiptOnly := route == databaseCutoverReceiptRoute
			var receiptPath string
			if activate || receiptOnly {
				unlock, idle := lockDatabaseCandidate(w, site)
				if !idle {
					return
				}
				defer unlock()
			}
			if (activate || receiptOnly) && site.DatabaseCutover != nil {
				var err error
				receiptPath, err = engine.cutoverReceiptPath(site, input.Key)
				if err != nil {
					http.Error(w, "Database cutover receipts are unavailable", http.StatusBadGateway)
					return
				}
				saved, err := readCutoverReceipt(receiptPath)
				if err == nil {
					writeBrokerJSON(w, saved)
					return
				}
				if !errors.Is(err, os.ErrNotExist) {
					http.Error(w, "Database cutover receipt could not be read", http.StatusBadGateway)
					return
				}
			}
			if receiptOnly {
				http.NotFound(w, r)
				return
			}
			plan, err := engine.databaseCutover(r.Context(), site, input.Key, activate)
			if err != nil {
				log.Printf("broker database cutover plan for site %d: %v", site.ID, err)
				http.Error(w, "Database cutover plan failed", http.StatusBadGateway)
				return
			}
			if activate && plan.State == "cutover_applied" {
				if err := saveDatabaseReceipt(receiptPath, plan); err != nil {
					log.Printf("broker database cutover receipt for site %d: %v", site.ID, err)
					http.Error(w, "Database cutover receipt could not be saved", http.StatusBadGateway)
					return
				}
			}
			writeBrokerJSON(w, plan)
		})
	}
	handle(databaseRefreshVerifyRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input databaseCopyRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !syncKey.MatchString(input.Key) {
			http.Error(w, "Invalid database refresh verification request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		result, err := engine.verifyDatabaseCandidate(r.Context(), site, input.Key)
		if err != nil {
			log.Printf("broker database refresh verification for site %d: %v", site.ID, err)
			http.Error(w, "Database candidate could not be verified", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(databaseRefreshReceiptRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input databaseCopyRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !syncKey.MatchString(input.Key) {
			http.Error(w, "Invalid database refresh receipt request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		unlock, idle := lockDatabaseCandidate(w, site)
		if !idle {
			return
		}
		defer unlock()
		path, err := engine.databaseReceiptPath(site, input.Key)
		if err != nil {
			http.Error(w, "Database copy receipts are unavailable", http.StatusBadGateway)
			return
		}
		saved, err := readDatabaseReceipt(path)
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Database copy receipt could not be read", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, saved)
	})
	handle(databaseExportCheckRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid database export check request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(databaseTransferTimeout(site) + stagingCheckoutTimeout + 85*time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			http.Error(w, "Database transfer deadline could not be set", http.StatusInternalServerError)
			return
		}
		result, err := engine.checkDatabaseExport(r.Context(), site)
		if err != nil {
			log.Printf("broker database export check for site %d: %v", site.ID, err)
			http.Error(w, "Database export check failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(databaseRefreshPlanRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid database refresh plan request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		plan, err := engine.planDatabaseRefresh(r.Context(), site)
		if err != nil {
			log.Printf("broker database refresh plan for site %d: %v", site.ID, err)
			http.Error(w, "Database refresh plan failed", http.StatusBadGateway)
			return
		}
		if r.Header.Get(databaseRefreshPlanDetailHeader) != "1" {
			plan.Detail = ""
		}
		writeBrokerJSON(w, plan)
	})
	for _, route := range []string{stagingDatabaseRoute, productionDatabaseRoute} {
		handle(route, func(w http.ResponseWriter, r *http.Request, data []byte) {
			var input request
			if err := decode(bytes.NewReader(data), &input); err != nil {
				http.Error(w, "Invalid database identity request", http.StatusBadRequest)
				return
			}
			site, ok := siteFor(w, input)
			if !ok {
				return
			}
			database := site.StagingDatabase
			if route == productionDatabaseRoute {
				database = site.ProductionDatabase
			}
			state, err := engine.checkDatabaseIdentity(r.Context(), site.WPCLIImage, database)
			if errors.Is(err, ErrDatabaseSocketUnavailable) {
				http.Error(w, "Database socket is unavailable", http.StatusFailedDependency)
				return
			}
			if errors.Is(err, ErrDatabaseAccessDenied) {
				http.Error(w, "Database read access was denied", http.StatusUnprocessableEntity)
				return
			}
			if err != nil {
				log.Printf("broker %s for site %d: %v", route, site.ID, err)
				http.Error(w, "Database identity check failed", http.StatusBadGateway)
				return
			}
			writeBrokerJSON(w, map[string]string{"state": state})
		})
	}
	handle(wpCLIReadinessRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid WP-CLI readiness request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		result, err := engine.checkWPCLI(r.Context(), site.WPCLIImage)
		if err != nil {
			log.Printf("broker WP-CLI readiness for site %d: %v", site.ID, err)
			http.Error(w, "WP-CLI readiness check failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(scannerReadinessRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid scanner readiness request", http.StatusBadRequest)
			return
		}
		if _, ok := siteFor(w, input); !ok {
			return
		}
		ready, err := engine.imageReady(r.Context(), ScannerImage)
		if err != nil {
			http.Error(w, "Scanner image storage could not be checked", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, map[string]bool{"ready": ready})
	})
	handle(scannerRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input scannerChainRequest
		if err := decode(bytes.NewReader(data), &input); err != nil ||
			(input.Key != "" && (!syncKey.MatchString(input.Key) || !validObjectID(input.Base) ||
				(input.Commit != "" && !validObjectID(input.Commit)))) ||
			(input.Key == "" && (input.Base != "" || input.Commit != "" || len(input.Layers) > 0)) ||
			!validComponentLayers("scan", input.Layers) {
			http.Error(w, "Invalid scanner request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(scanTimeout + stagingCheckoutTimeout + 15*time.Second)); err != nil {
			http.Error(w, "Unable to set scanner execution deadline", http.StatusInternalServerError)
			return
		}
		result, err := engine.scanRequest(r.Context(), site, input)
		if err != nil {
			log.Printf("broker malware scan for site %d: %v", site.ID, err)
			if errors.Is(err, ErrScannerImageMissing) {
				http.Error(w, err.Error(), http.StatusFailedDependency)
				return
			}
			http.Error(w, "Malware scanner execution failed", http.StatusBadGateway)
			return
		}
		result.ScanID = ""
		writeBrokerJSON(w, result)
	})
	handle(syncReadyRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid production sync readiness request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		ready := SyncReadiness{Ready: site.Source != "" && site.Remote != nil &&
			engine.SyncArtifacts != "" && safeArtifactRoot(engine.SyncArtifacts) == nil && safeDirectory(site.Source) == nil}
		if r.Header.Get(syncDatabaseReadinessHeader) == "1" {
			databaseCutoverReady := site.DatabaseCutover != nil && engine.SyncArtifacts != ""
			ready.DatabaseCutoverReady = &databaseCutoverReady
		}
		if ready.Ready {
			ready.ReviewPrefix = probes[site.ID].reviewPrefix
		}
		if ready.Ready && r.Header.Get(syncGitReadinessHeader) == "1" {
			gitReady, err := engine.imageReady(r.Context(), GitImage)
			if err != nil {
				http.Error(w, "Git image storage could not be checked", http.StatusBadGateway)
				return
			}
			ready.GitImageReady = &gitReady
		}
		writeBrokerJSON(w, ready)
	})
	handle(syncPreviewRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input syncPreviewRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !validObjectID(input.Base) || (input.Key != "" && !syncKey.MatchString(input.Key)) {
			http.Error(w, "Invalid production sync preview request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		result, err := engine.previewSync(r.Context(), site, input.Base, input.Key)
		if err != nil {
			log.Printf("broker production sync preview for site %d: %v", site.ID, err)
			http.Error(w, "Production sync preview failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(stagingPreparationRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input stagingPreparationRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !validObjectID(input.Base) ||
			!validObjectID(input.ProductionBase) || !syncKey.MatchString(input.ProductionKey) {
			http.Error(w, "Invalid staging preparation request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		result, err := engine.prepareStaging(r.Context(), site, input)
		if err != nil {
			log.Printf("broker staging preparation for site %d: %v", site.ID, err)
			http.Error(w, "Staging preparation failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(stagingBundleRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input stagingBundleRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !syncKey.MatchString(input.Key) ||
			!validObjectID(input.Base) || !validObjectID(input.Commit) {
			http.Error(w, "Invalid staging bundle request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		bundle, size, err := engine.openStagingBundle(site.ID, input)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer bundle.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		if _, err := io.CopyN(w, bundle, size); err != nil {
			log.Printf("stream staging bundle for site %d: %v", site.ID, err)
		}
	})
	handle(packageInventoryRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid package inventory request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		inventory := PackageInventory{
			CoreVersion: registeredCoreRelease(site).Version,
			Plugins:     componentReleases(site, "plugin"),
			Themes:      componentReleases(site, "theme"),
		}
		writeBrokerJSON(w, inventory)
	})
	handle(corePackageRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input request
		if err := decode(bytes.NewReader(data), &input); err != nil {
			http.Error(w, "Invalid core package request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input)
		if !ok {
			return
		}
		writeBrokerJSON(w, registeredCoreRelease(site))
	})
	handle(corePreparationRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input corePreparationRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !syncKey.MatchString(input.Key) ||
			!validObjectID(input.Base) || (input.Commit != "" && !validObjectID(input.Commit)) {
			http.Error(w, "Invalid core package preparation request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		if site.Core == nil {
			http.Error(w, "Core package is not registered", http.StatusConflict)
			return
		}
		if input.Release != nil && (input.Release.Version != site.Core.Version || !strings.EqualFold(input.Release.SHA256, site.Core.SHA256)) {
			http.Error(w, "Registered core package changed", http.StatusConflict)
			return
		}
		result, err := engine.prepareCore(r.Context(), site, input.scannerRequest)
		if err != nil {
			log.Printf("broker core preparation for site %d: %v", site.ID, err)
			if writePackagePreparationIssue(w, err) {
				return
			}
			http.Error(w, "Core package preparation failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(componentPackageRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input componentPackageRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !componentKind(input.Kind) {
			http.Error(w, "Invalid component package request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		writeBrokerJSON(w, componentReleases(site, input.Kind))
	})
	handle(componentPreparationRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input componentPreparationRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !componentKind(input.Kind) ||
			!syncKey.MatchString(input.Key) || !validObjectID(input.Base) ||
			(input.Commit != "" && !validObjectID(input.Commit)) || !validComponentLayers(input.Kind, input.Layers) {
			http.Error(w, "Invalid component preparation request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		if !matchesComponentReleases(componentReleases(site, input.Kind), input.Releases) {
			http.Error(w, "Registered component packages changed or are missing", http.StatusConflict)
			return
		}
		result, err := engine.prepareComponents(r.Context(), site, input)
		if err != nil {
			log.Printf("broker component preparation for site %d: %v", site.ID, err)
			if writePackagePreparationIssue(w, err) {
				return
			}
			http.Error(w, "Component preparation failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(assembleUpdatesRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input scannerChainRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !syncKey.MatchString(input.Key) ||
			!validObjectID(input.Base) || (input.Commit != "" && !validObjectID(input.Commit)) ||
			len(input.Layers) == 0 || !validComponentLayers("scan", input.Layers) {
			http.Error(w, "Invalid update assembly request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		result, err := engine.assembleUpdates(r.Context(), site, input)
		if err != nil {
			log.Printf("broker update assembly for site %d: %v", site.ID, err)
			http.Error(w, "Update assembly failed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(publishReviewRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input reviewRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !validObjectID(input.Base) ||
			!validObjectID(input.Commit) || !syncKey.MatchString(input.Key) ||
			!validUpdatesBranch(input.Branch) || input.Branch == "" ||
			!validBranches(input.Production, input.Staging) || !gitRemoteName.MatchString(input.Remote) {
			http.Error(w, "Invalid review publishing request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		probe := probes[site.ID]
		if probe == nil || probe.reviewPrefix == "" {
			http.Error(w, "Review publishing is disabled", http.StatusConflict)
			return
		}
		result, err := engine.publishReview(r.Context(), site, probe, input)
		if err != nil {
			log.Printf("broker review publishing for site %d: %v", site.ID, err)
			http.Error(w, "Review publication could not be confirmed", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	handle(reviewArtifactRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input stagingBundleRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !syncKey.MatchString(input.Key) ||
			!validObjectID(input.Base) || (input.Commit != "" && !validObjectID(input.Commit)) {
			http.Error(w, "Invalid review artifact request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		if err := safeArtifactRoot(engine.SyncArtifacts); err != nil {
			http.NotFound(w, r)
			return
		}
		saved, err := readNamedSyncArtifact(engine.SyncArtifacts, input.Key, site.ID, input.Base, assembledBundleName)
		if err != nil || saved.Commit != input.Commit {
			http.NotFound(w, r)
			return
		}
		writeBrokerJSON(w, struct{}{})
	})
	handle(reviewStatusRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input reviewRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !validObjectID(input.Commit) ||
			(input.Rollback && input.Base == "") ||
			(input.Base != "" && (!validObjectID(input.Base) || len(input.Base) != len(input.Commit))) ||
			input.Branch == "" || !validUpdatesBranch(input.Branch) ||
			!validBranches(input.Production, input.Staging) || !gitRemoteName.MatchString(input.Remote) {
			http.Error(w, "Invalid review status request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		probe := probes[site.ID]
		prefix := input.Branch[:strings.LastIndexByte(input.Branch, '/')]
		if probe == nil || prefix != probe.reviewPrefix ||
			refsCollide(input.Branch, input.Production) || refsCollide(input.Branch, input.Staging) {
			http.Error(w, "Review branch is outside the configured publishing scope", http.StatusConflict)
			return
		}
		refs, err := probe.check(r.Context(), engine, site.Host, refRequest{
			request: input.request, Remote: input.Remote, Production: input.Production, Staging: input.Staging, Updates: input.Branch,
		})
		if err != nil {
			http.Error(w, "Review branch verification failed", http.StatusBadGateway)
			return
		}
		result := ReviewBranchStatus{
			Confirmed: refs.updatesHead == input.Commit, StagingHead: refs.Staging, ProductionHead: refs.Production,
			Repository: probe.repo.String(),
		}
		if input.Base != "" {
			git := func(args ...string) ([]byte, error) { return engine.runGit(r.Context(), site.Host, args...) }
			if input.Rollback {
				result.ProductionIssue = verifyReviewRollback(git, input.Base, input.Commit, refs.Production)
			} else {
				result.ProductionIssue = verifyReviewProduction(git, input.Base, input.Commit, refs.Production)
			}
			result.ProductionVerified = result.ProductionIssue == ""
		}
		writeBrokerJSON(w, result)
	})
	handle(healthRoute, func(w http.ResponseWriter, r *http.Request, data []byte) {
		var input healthRequest
		if err := decode(bytes.NewReader(data), &input); err != nil || !validHealthScope(input.Scope) {
			http.Error(w, "Invalid health check request", http.StatusBadRequest)
			return
		}
		site, ok := siteFor(w, input.request)
		if !ok {
			return
		}
		probe := health[site.ID][input.Scope]
		if input.RegistrationOnly {
			var result HealthResult
			if probe != nil && probe.matches(input.URL) {
				result = HealthResult{Configured: true, ReportsRevision: probe.reportRevision}
			}
			writeBrokerJSON(w, result)
			return
		}
		if probe == nil {
			writeBrokerJSON(w, HealthResult{})
			return
		}
		result, err := probe.check(r.Context(), input.URL)
		if errors.Is(err, ErrHealthURLMismatch) {
			http.Error(w, "Health check did not match the registered endpoint", http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, "Could not run the registered health check", http.StatusBadGateway)
			return
		}
		writeBrokerJSON(w, result)
	})
	return mux, nil
}

func writePackagePreparationIssue(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, managedfiles.ErrUpdateArchiveMissing):
		http.Error(w, "A registered update archive is missing from the broker host", http.StatusGone)
	case errors.Is(err, managedfiles.ErrUpdateArchiveChecksum):
		http.Error(w, "The update archive does not match its pinned checksum", http.StatusUnprocessableEntity)
	case errors.Is(err, managedfiles.ErrUpdateTargetMissing):
		http.Error(w, "The registered component entry is missing from the prepared checkout", http.StatusFailedDependency)
	case errors.Is(err, managedfiles.ErrUpdateArchiveRelease):
		http.Error(w, "The update archive version or entry does not match the pinned release", http.StatusPreconditionFailed)
	default:
		return false
	}
	return true
}

func writeBrokerJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("write broker Git response: %v", err)
	}
}

func overlap(a, b string) bool {
	if a == b {
		return true
	}
	rel, err := filepath.Rel(a, b)
	if err == nil && filepath.IsLocal(rel) {
		return true
	}
	rel, err = filepath.Rel(b, a)
	return err == nil && filepath.IsLocal(rel)
}

func decode(r io.Reader, target any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected additional JSON input")
	}
	return nil
}

// Client requests isolated operations through the broker's Unix socket.
type Client struct {
	scanner *http.Client
	http    *http.Client
	token   string
}

// NewClient configures a broker transport with no TCP or proxy fallback.
func NewClient(socket, token string) *Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:          2,
		IdleConnTimeout:       15 * time.Second,
		ResponseHeaderTimeout: 105 * time.Second,
	}
	scannerTransport := transport.Clone()
	scannerTransport.ResponseHeaderTimeout = scanTimeout + stagingCheckoutTimeout + 15*time.Second
	scanner := &http.Client{
		Transport:     scannerTransport,
		Timeout:       scanTimeout + stagingCheckoutTimeout + 20*time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Client{scanner: scanner, http: &http.Client{
		Transport: transport,
		Timeout:   110 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, token: token}
}

// Preflight requests the broker's fixed operation for a registered site and path.
func (c *Client) Preflight(ctx context.Context, siteID int64, path string) (Checkout, error) {
	var state Checkout
	err := c.call(ctx, gitRoute, request{SiteID: siteID, Path: path}, &state)
	if err == responseStatusError(http.StatusFailedDependency) {
		return state, ErrGitImageMissing
	}
	return state, err
}

// RemoteRefs verifies both branch heads against the broker's registered HTTPS repository.
func (c *Client) RemoteRefs(ctx context.Context, siteID int64, path, remote, production, staging, localHead, updates string) (RefCheck, error) {
	var state RefCheck
	err := c.call(ctx, refsRoute, refRequest{request: request{SiteID: siteID, Path: path}, Remote: remote, Production: production, Staging: staging, LocalHead: localHead, Updates: updates}, &state)
	return state, err
}

type responseStatusError int

func (e responseStatusError) Error() string {
	return fmt.Sprintf("broker returned HTTP %d", e)
}

func (c *Client) call(ctx context.Context, route string, input, output any) error {
	response, err := c.request(ctx, route, input)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if route == scannerRoute && response.StatusCode == http.StatusFailedDependency {
			return ErrScannerImageMissing
		}
		return responseStatusError(response.StatusCode)
	}
	var limit int64 = 96 * 1024
	if route == comparisonRoute {
		limit += maxComparisonReport
	}
	body := &io.LimitedReader{R: response.Body, N: limit + 1}
	if err := decode(body, output); err != nil {
		return fmt.Errorf("decode broker response: %w", err)
	}
	if body.N == 0 {
		return errors.New("broker response exceeded its size limit")
	}
	return nil
}

// ScanFiles requests the isolated, filesystem-only malware scanner for a registered site.
func (c *Client) ScanFiles(ctx context.Context, siteID int64, path string) (malwarescanner.Result, error) {
	var result malwarescanner.Result
	err := c.call(ctx, scannerRoute, request{SiteID: siteID, Path: path}, &result)
	return result, err
}

func (c *Client) request(ctx context.Context, route string, input any) (*http.Response, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://broker"+route, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	if route == syncReadyRoute {
		req.Header.Set(syncGitReadinessHeader, "1")
		req.Header.Set(syncDatabaseReadinessHeader, "1")
	}
	if route == databaseRefreshPlanRoute {
		req.Header.Set(databaseRefreshPlanDetailHeader, "1")
	}
	client := c.http
	if route == scannerRoute || route == databaseRefreshCopyRoute || route == databaseExportCheckRoute {
		client = c.scanner
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request broker operation: %w", err)
	}
	return response, nil
}

// ScanPreparedStaging scans a disposable checkout reconstructed from a saved staging receipt.
func (c *Client) ScanPreparedStaging(ctx context.Context, siteID int64, path, base, commit, key string, layers []UpdateLayer) (malwarescanner.Result, error) {
	var result malwarescanner.Result
	err := c.call(ctx, scannerRoute, scannerChainRequest{scannerRequest: scannerRequest{request: request{SiteID: siteID, Path: path}, Base: base, Commit: commit, Key: key}, Layers: layers}, &result)
	return result, err
}
