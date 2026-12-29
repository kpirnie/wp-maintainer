// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/resources"
	"github.com/kpirnie/wp-maintainer/internal/schedule"
	"github.com/kpirnie/wp-maintainer/internal/secrets"
	"github.com/kpirnie/wp-maintainer/internal/server"
	"github.com/kpirnie/wp-maintainer/internal/store"
	"github.com/kpirnie/wp-maintainer/internal/visualregressor"
	"github.com/kpirnie/wp-maintainer/internal/wordpress"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

func serve(addr, origin, cert, certKey, dataDir, encryptionKey, sitesRoot, brokerSocket, brokerToken, trustedProxy, workDir string) error {
	proxyIP := net.ParseIP(trustedProxy)
	if trustedProxy != "" && (proxyIP == nil || !strings.HasPrefix(origin, "https://") || cert != "" || certKey != "") {
		return fmt.Errorf("reverse proxy mode requires a trusted proxy IP and HTTPS origin without TLS certificate flags")
	}
	localHTTP := strings.HasPrefix(origin, "http://")
	if localHTTP {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("plain HTTP requires a loopback listen address such as 127.0.0.1:8443")
		}
		if cert != "" || certKey != "" {
			return fmt.Errorf("omit TLS certificate flags when using local HTTP")
		}
	} else if proxyIP == nil && (cert == "" || certKey == "") {
		return fmt.Errorf("serve requires a TLS certificate and private key")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	db, err := store.Open(startup, dataDir)
	cancel()
	if err != nil {
		return err
	}
	defer db.Close()

	vault, err := secrets.OpenManaged(db, dataDir, encryptionKey)
	if err != nil {
		return err
	}
	var execution *broker.Client
	if brokerSocket != "" || brokerToken != "" {
		if !filepath.IsAbs(brokerSocket) || filepath.Clean(brokerSocket) != brokerSocket || brokerToken == "" {
			return fmt.Errorf("configure both a canonical absolute broker socket and a token file")
		}
		token, err := broker.ReadToken(brokerToken)
		if err != nil {
			return fmt.Errorf("read broker token: %w", err)
		}
		execution = broker.NewClient(brokerSocket, token)
	}
	if workDir == "" {
		workDir = dataDir
	}
	monitor := resources.NewMonitor(workDir)
	go monitor.Run(ctx)
	capacity := server.Capacity{Service: resources.NewService(db), Monitor: monitor}
	autoNoChangeAudits := os.Getenv("WPM_AUTOMATIC_NO_CHANGE_AUDITS") == "1"
	inspections := workflow.New(db, autoNoChangeAudits)
	var dispatcher *workflow.Dispatcher
	stages := make(map[string]workflow.StageExecutor)
	if execution != nil {
		inspection := wordpress.InspectionExecutor(inspections, execution, sitesRoot, os.Getenv("WPM_WORDPRESS_ORG_CORE_OFFERS") == "1", os.Getenv("WPM_WORDPRESS_ORG_COMPONENT_OFFERS") == "1")
		stages[workflow.StagingInspection] = inspection
		stages[workflow.MaintenancePreflight] = inspection
		stages[workflow.PrepareProductionSync] = wordpress.ProductionPreparationExecutor(inspections, execution)
		stages[workflow.CheckDatabaseExport] = wordpress.DatabaseExportCheckExecutor(inspections, execution)
		stages[workflow.RefreshDatabase] = wordpress.DatabaseRefreshExecutor(inspections, execution)
		stages[workflow.CutoverDatabase] = wordpress.DatabaseCutoverExecutor(inspections, execution)
		stages[workflow.PrepareStagingSync] = wordpress.StagingPreparationExecutor(inspections, execution)
		stages[workflow.UpdateCore] = wordpress.CorePreparationExecutor(inspections, execution)
		stages[workflow.UpdateThemes] = wordpress.ComponentPreparationExecutor(inspections, execution, "theme")
		stages[workflow.UpdatePlugins] = wordpress.ComponentPreparationExecutor(inspections, execution, "plugin")
		stages[workflow.AssembleUpdates] = wordpress.AssemblyExecutor(inspections, execution)
		stages[workflow.PublishReview] = wordpress.ReviewPublicationExecutor(inspections, execution)
		scan := wordpress.MalwareExecutor(inspections, execution)
		stages[workflow.MalwareInspection] = scan
		stages[workflow.StagingHealth] = wordpress.HealthExecutor(inspections, execution, "local")
		stages[workflow.PublicStagingHealth] = wordpress.HealthExecutor(inspections, execution, "public")
		stages[workflow.ProductionHealth] = wordpress.HealthExecutor(inspections, execution, "production")
		stages[workflow.PreUpdateScan] = scan
		stages[workflow.PostUpdateScan] = scan
	}
	visual, err := visualregressor.FromTokenFile(os.Getenv("WPM_VISUAL_REGRESSOR_ORIGIN"), os.Getenv("WPM_VISUAL_REGRESSOR_TOKEN_FILE"))
	if err != nil {
		return fmt.Errorf("configure Visual Regressor: %w", err)
	}
	if visual != nil {
		stages[workflow.VerifyUpdates] = visual.Executor(inspections, execution)
	}
	if len(stages) > 0 {
		dispatcher, err = workflow.NewDispatcher(inspections, capacity.Service, monitor, stages)
		if err != nil {
			return err
		}
	}
	calendars := schedule.NewService(db)
	accounts := auth.New(db, vault)
	requireReviewVisual := os.Getenv("WPM_REQUIRE_REVIEW_VISUAL") == "1"
	requireLocalApproval := os.Getenv("WPM_REQUIRE_LOCAL_STAGING_APPROVAL") == "1"
	autoCompletionReports := os.Getenv("WPM_AUTOMATIC_COMPLETION_REPORTS") == "1"
	scheduledReview := os.Getenv("WPM_SCHEDULED_REVIEW") == "1"
	scheduledDatabaseRefresh := os.Getenv("WPM_SCHEDULED_DATABASE_REFRESH") == "1"
	handler, err := server.New(accounts, inventory.New(db), calendars, execution, origin, sitesRoot, proxyIP, capacity, inspections, visual, requireReviewVisual, autoCompletionReports, scheduledReview, requireLocalApproval)
	if err != nil {
		return err
	}

	if autoCompletionReports || autoNoChangeAudits {
		reportWorkerStopped := make(chan struct{})
		go func() {
			defer close(reportWorkerStopped)
			inspections.RunReports(ctx, autoCompletionReports)
		}()
		defer func() {
			stop()
			<-reportWorkerStopped
		}()
	}

	if os.Getenv("WPM_AUTOMATIC_AUDIT_RETENTION") == "1" {
		days := 90
		if raw := os.Getenv("WPM_AUDIT_RETENTION_DAYS"); raw != "" {
			days, err = strconv.Atoi(raw)
			if err != nil || days < 1 || days > 3650 {
				return fmt.Errorf("WPM_AUDIT_RETENTION_DAYS must be between 1 and 3650")
			}
		}
		auditRetentionStopped := make(chan struct{})
		go func() {
			defer close(auditRetentionStopped)
			accounts.RunAuditRetention(ctx, days)
		}()
		defer func() {
			stop()
			<-auditRetentionStopped
		}()
	}

	if os.Getenv("WPM_AUTOMATIC_REPORT_RETENTION") == "1" {
		retentionStopped := make(chan struct{})
		go func() {
			defer close(retentionStopped)
			inspections.RunReportRetention(ctx)
		}()
		defer func() {
			stop()
			<-retentionStopped
		}()
	}

	if execution != nil && (scheduledReview || os.Getenv("WPM_SCHEDULED_PREFLIGHT") == "1") {
		var planner workflow.ScheduledPlanner
		if scheduledReview {
			planner = func(ctx context.Context, candidate schedule.Candidate) ([]workflow.Step, error) {
				return wordpress.PreparationPlan(ctx, execution, candidate.SiteID, candidate.Workspace, candidate.UpdatesPrefix, "prepare-review", wordpress.PreparationOptions{
					LocalURL: candidate.LocalURL, PublicStagingURL: candidate.PublicStagingURL,
					RequireLocalApproval: requireLocalApproval, ScheduleDatabaseRefresh: scheduledDatabaseRefresh,
					RequireReviewVisual: requireReviewVisual, VisualConfigured: visual != nil,
				})
			}
		}
		schedulerStopped := make(chan struct{})
		go func() {
			defer close(schedulerStopped)
			inspections.RunScheduledMaintenance(ctx, calendars, planner, scheduledReview && requireReviewVisual)
		}()
		defer func() {
			stop()
			<-schedulerStopped
		}()
	}

	var workerErrors chan error
	if dispatcher != nil {
		workerErrors = make(chan error, 1)
		workerStopped := make(chan struct{})
		go func() {
			defer close(workerStopped)
			workerErrors <- dispatcher.Run(ctx, dataDir)
		}()
		defer func() {
			stop()
			<-workerStopped
		}()
	}
	web := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 * 1024,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}
	done := make(chan error, 1)
	go func() {
		if localHTTP || proxyIP != nil {
			done <- web.ListenAndServe()
			return
		}
		done <- web.ListenAndServeTLS(cert, certKey)
	}()

	select {
	case err := <-workerErrors:
		if err == nil && ctx.Err() != nil {
			err = http.ErrServerClosed
		}
		web.Close()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("maintenance dispatcher: %w", err)
	case err := <-done:
		return fmt.Errorf("serve web interface: %w", err)
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := web.Shutdown(shutdown); err != nil {
			web.Close()
			return fmt.Errorf("shut down web interface: %w", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve web interface: %w", err)
		}
		return nil
	}
}
