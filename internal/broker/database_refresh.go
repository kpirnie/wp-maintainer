// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"os"
)

const databaseRefreshPlanRoute = "/v1/wordpress/database-refresh-plan"

type databaseRefreshPlan struct {
	State        string `json:"state"`
	SourceTables int    `json:"source_tables,omitempty"`
	TargetTables int    `json:"target_tables,omitempty"`
}

// DatabaseRefreshPlanState reads the broker's compatibility result.
func (c *Client) DatabaseRefreshPlanState(ctx context.Context, siteID int64, workspace string) (string, error) {
	return c.databaseState(ctx, databaseRefreshPlanRoute, siteID, workspace)
}

func (e Engine) planDatabaseRefresh(ctx context.Context, site Site) (databaseRefreshPlan, error) {
	source, target := site.ProductionDatabase, site.StagingDatabase
	if source == nil || target == nil {
		return databaseRefreshPlan{State: "not_configured"}, nil
	}
	if source.TablePrefix != target.TablePrefix {
		return databaseRefreshPlan{State: "prefix_mismatch"}, nil
	}
	for _, registration := range []*WordPressDatabase{source, target} {
		if err := registration.checkPaths(); err != nil {
			return databaseRefreshPlan{}, err
		}
	}
	sourceSocket, err := os.Lstat(source.Socket)
	if err != nil {
		return databaseRefreshPlan{}, err
	}
	targetSocket, err := os.Lstat(target.Socket)
	if err != nil {
		return databaseRefreshPlan{}, err
	}
	if os.SameFile(sourceSocket, targetSocket) {
		return databaseRefreshPlan{State: "shared_server"}, nil
	}
	production, err := e.inspectDatabase(ctx, site.WPCLIImage, source, true)
	if err != nil {
		return databaseRefreshPlan{}, err
	}
	if !sameDatabaseURL(production.Home, source.HomeURL) || !sameDatabaseURL(production.SiteURL, source.SiteURL) {
		return databaseRefreshPlan{State: "source_identity_mismatch"}, nil
	}
	if production.Unsupported || production.Tables == 0 {
		return databaseRefreshPlan{State: "source_layout_unsupported"}, nil
	}
	staging, err := e.inspectDatabase(ctx, site.WPCLIImage, target, true)
	if err != nil {
		return databaseRefreshPlan{}, err
	}
	if !sameDatabaseURL(staging.Home, target.HomeURL) || !sameDatabaseURL(staging.SiteURL, target.SiteURL) {
		return databaseRefreshPlan{State: "target_identity_mismatch"}, nil
	}
	if staging.Unsupported || staging.Tables == 0 {
		return databaseRefreshPlan{State: "target_layout_unsupported"}, nil
	}
	return databaseRefreshPlan{State: "compatible", SourceTables: production.Tables, TargetTables: staging.Tables}, nil
}
