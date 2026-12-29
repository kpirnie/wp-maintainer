// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
)

const databaseRefreshPlanRoute = "/v1/wordpress/database-refresh-plan"
const databaseRefreshPlanDetailHeader = "X-WP-Maintainer-Database-Plan-Detail"

// DatabaseRefreshCandidate registers a separate, initially empty staging schema.
type DatabaseRefreshCandidate struct {
	Name         string `json:"name"`
	User         string `json:"user"`
	PasswordFile string `json:"password_file"`
}

func (c DatabaseRefreshCandidate) database(site Site, artifacts string) (WordPressDatabase, error) {
	staging, source := site.StagingDatabase, site.ProductionDatabase
	if staging == nil || source == nil {
		return WordPressDatabase{}, errors.New("a refresh candidate requires staging and production registrations")
	}
	if strings.EqualFold(c.Name, staging.Name) || c.User == staging.User ||
		c.PasswordFile == staging.PasswordFile || c.PasswordFile == source.PasswordFile {
		return WordPressDatabase{}, errors.New("refresh candidate requires a distinct staging schema, user, and password file")
	}
	database := *staging
	database.Name, database.User, database.PasswordFile = c.Name, c.User, c.PasswordFile
	return database, database.validate(site, artifacts)
}

func refreshSchemaOverlapsSite(candidateSite, other Site) bool {
	if candidateSite.DatabaseRefreshCandidate == nil {
		return false
	}
	socket := candidateSite.StagingDatabase.Socket
	names := []string{candidateSite.DatabaseRefreshCandidate.Name}
	if candidateSite.DatabaseCutover != nil {
		names = append(names, candidateSite.DatabaseCutover.PreviousSchema)
	}
	for _, name := range names {
		for _, database := range []*WordPressDatabase{other.StagingDatabase, other.ProductionDatabase} {
			if database != nil && database.Socket == socket && strings.EqualFold(database.Name, name) {
				return true
			}
		}
		if other.DatabaseRefreshCandidate != nil && other.StagingDatabase.Socket == socket &&
			(strings.EqualFold(other.DatabaseRefreshCandidate.Name, name) ||
				(other.DatabaseCutover != nil && strings.EqualFold(other.DatabaseCutover.PreviousSchema, name))) {
			return true
		}
	}
	return false
}

// DatabaseRefreshPlan describes whether a source and target are compatible for refresh.
type DatabaseRefreshPlan struct {
	Detail       string `json:"detail,omitempty"`
	State        string `json:"state"`
	SourceTables int    `json:"source_tables,omitempty"`
	TargetTables int    `json:"target_tables,omitempty"`
}

// DatabaseRefreshCompatibility reads the broker's compatibility result.
func (c *Client) DatabaseRefreshCompatibility(ctx context.Context, siteID int64, workspace string) (DatabaseRefreshPlan, error) {
	var result DatabaseRefreshPlan
	err := c.call(ctx, databaseRefreshPlanRoute, request{SiteID: siteID, Path: workspace}, &result)
	if err == responseStatusError(http.StatusNotFound) {
		return DatabaseRefreshPlan{}, nil
	}
	return result, err
}

func (e Engine) planDatabaseRefresh(ctx context.Context, site Site) (DatabaseRefreshPlan, error) {
	source, target := site.ProductionDatabase, site.StagingDatabase
	if source == nil || target == nil {
		return DatabaseRefreshPlan{State: "not_configured"}, nil
	}
	if source.TablePrefix != target.TablePrefix {
		return DatabaseRefreshPlan{State: "prefix_mismatch"}, nil
	}
	if err := source.checkPaths(); errors.Is(err, ErrDatabaseSocketUnavailable) {
		return DatabaseRefreshPlan{State: "source_socket_unavailable"}, nil
	} else if err != nil {
		return DatabaseRefreshPlan{}, err
	}
	if err := target.checkPaths(); err != nil {
		return DatabaseRefreshPlan{}, err
	}
	sourceSocket, err := os.Lstat(source.Socket)
	if errors.Is(err, os.ErrNotExist) {
		return DatabaseRefreshPlan{State: "source_socket_unavailable"}, nil
	}
	if err != nil {
		return DatabaseRefreshPlan{}, err
	}
	targetSocket, err := os.Lstat(target.Socket)
	if err != nil {
		return DatabaseRefreshPlan{}, err
	}
	if os.SameFile(sourceSocket, targetSocket) {
		return DatabaseRefreshPlan{State: "shared_server"}, nil
	}
	production, err := e.inspectRefreshSource(ctx, site)
	if err != nil || production.State != "source_verified" {
		return production, err
	}
	staging, err := e.inspectDatabase(ctx, site.WPCLIImage, target, "inventory")
	if err != nil {
		return DatabaseRefreshPlan{}, err
	}
	if !sameDatabaseURL(staging.Home, target.HomeURL) || !sameDatabaseURL(staging.SiteURL, target.SiteURL) {
		return DatabaseRefreshPlan{State: "target_identity_mismatch"}, nil
	}
	if staging.Multisite {
		return DatabaseRefreshPlan{State: "target_layout_unsupported", Detail: "target_multisite"}, nil
	}
	if staging.Unsupported || staging.Tables == 0 {
		return DatabaseRefreshPlan{State: "target_layout_unsupported"}, nil
	}
	if site.DatabaseRefreshCandidate != nil {
		candidate, err := site.DatabaseRefreshCandidate.database(site, e.SyncArtifacts)
		if err != nil {
			return DatabaseRefreshPlan{}, err
		}
		layout, err := e.inspectDatabase(ctx, site.WPCLIImage, &candidate, "candidate")
		if err != nil {
			return DatabaseRefreshPlan{}, err
		}
		if layout.Tables != 0 || layout.Unsupported {
			return DatabaseRefreshPlan{State: "target_layout_unsupported"}, nil
		}
	}
	return DatabaseRefreshPlan{State: "compatible", SourceTables: production.SourceTables, TargetTables: staging.Tables}, nil
}

func (e Engine) inspectRefreshSource(ctx context.Context, site Site) (DatabaseRefreshPlan, error) {
	source := site.ProductionDatabase
	if source == nil {
		return DatabaseRefreshPlan{State: "not_configured"}, nil
	}
	production, err := e.inspectDatabase(ctx, site.WPCLIImage, source, "inventory")
	if errors.Is(err, errDatabaseAccessDenied) {
		return DatabaseRefreshPlan{State: "source_access_denied"}, nil
	}
	if errors.Is(err, ErrDatabaseSocketUnavailable) {
		return DatabaseRefreshPlan{State: "source_socket_unavailable"}, nil
	}
	if err != nil {
		return DatabaseRefreshPlan{}, err
	}
	if !sameDatabaseURL(production.Home, source.HomeURL) || !sameDatabaseURL(production.SiteURL, source.SiteURL) {
		return DatabaseRefreshPlan{State: "source_identity_mismatch"}, nil
	}
	if production.Multisite {
		return DatabaseRefreshPlan{State: "source_layout_unsupported", Detail: "source_multisite"}, nil
	}
	if production.Unsupported || production.Tables == 0 {
		return DatabaseRefreshPlan{State: "source_layout_unsupported"}, nil
	}
	return DatabaseRefreshPlan{State: "source_verified", SourceTables: production.Tables}, nil
}
