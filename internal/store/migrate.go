// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
)

//go:embed migrations/001_accounts.sql
var accountsSchema string

//go:embed migrations/002_secrets.sql
var secretsSchema string

//go:embed migrations/003_auth.sql
var authSchema string

//go:embed migrations/004_inventory.sql
var inventorySchema string

//go:embed migrations/005_workflow.sql
var workflowSchema string

//go:embed migrations/006_site_configuration.sql
var configurationSchema string

//go:embed migrations/007_schedules.sql
var schedulesSchema string

//go:embed migrations/008_lifecycle.sql
var lifecycleSchema string

//go:embed migrations/009_client_details.sql
var clientDetailsSchema string

//go:embed migrations/010_account_profiles.sql
var accountProfilesSchema string

//go:embed migrations/011_blackouts.sql
var blackoutsSchema string

//go:embed migrations/012_resource_limits.sql
var resourceLimitsSchema string

//go:embed migrations/013_staging_inspections.sql
var stagingInspectionsSchema string

//go:embed migrations/014_remote_git_inspection.sql
var remoteGitInspectionSchema string

//go:embed migrations/015_staging_git_relation.sql
var stagingGitRelationSchema string

//go:embed migrations/016_updates_branch_inspection.sql
var updatesBranchInspectionSchema string

//go:embed migrations/017_maintenance_preflight.sql
var maintenancePreflightSchema string

//go:embed migrations/018_production_comparison.sql
var productionComparisonSchema string

//go:embed migrations/019_production_comparison_paths.sql
var productionComparisonPathsSchema string

//go:embed migrations/020_production_comparison_report.sql
var productionComparisonReportSchema string

//go:embed migrations/021_compared_core_versions.sql
var comparedCoreVersionsSchema string

//go:embed migrations/022_visual_checks.sql
var visualChecksSchema string

//go:embed migrations/023_visual_check_summary.sql
var visualCheckSummarySchema string

//go:embed migrations/024_malware_checks.sql
var malwareChecksSchema string

//go:embed migrations/025_sync_preparations.sql
var syncPreparationsSchema string

//go:embed migrations/026_staging_preparation.sql
var stagingPreparationSchema string

//go:embed migrations/027_core_preparations.sql
var corePreparationsSchema string

//go:embed migrations/028_component_preparations.sql
var componentPreparationSchema string

//go:embed migrations/029_assembled_updates.sql
var assembledUpdatesSchema string

//go:embed migrations/030_review_publications.sql
var reviewPublicationsSchema string

//go:embed migrations/031_health_checks.sql
var healthChecksSchema string

//go:embed migrations/032_review_staging_observations.sql
var reviewStagingObservationsSchema string

//go:embed migrations/033_review_deployment_observations.sql
var reviewDeploymentObservationsSchema string

//go:embed migrations/034_review_staging_approvals.sql
var reviewStagingApprovalsSchema string

//go:embed migrations/035_review_production_handoffs.sql
var reviewProductionHandoffsSchema string

//go:embed migrations/036_review_production_verifications.sql
var reviewProductionVerificationsSchema string

//go:embed migrations/037_completion_reports.sql
var completionReportsSchema string

//go:embed migrations/038_completion_report_security.sql
var completionReportSecuritySchema string

//go:embed migrations/039_audit_reports.sql
var auditReportsSchema string

//go:embed migrations/040_report_retention_policies.sql
var reportRetentionPoliciesSchema string

//go:embed migrations/041_report_retention_cursor.sql
var reportRetentionCursorSchema string

//go:embed migrations/042_review_visual_checks.sql
var reviewVisualChecksSchema string

//go:embed migrations/043_completion_report_visual.sql
var completionReportVisualSchema string

//go:embed migrations/044_health_check_revisions.sql
var healthCheckRevisionsSchema string

//go:embed migrations/045_audit_report_production_core.sql
var auditReportProductionCoreSchema string

//go:embed migrations/046_audit_action_index.sql
var auditActionIndexSchema string

//go:embed migrations/047_audit_retention_cursor.sql
var auditRetentionCursorSchema string

//go:embed migrations/048_review_handoff_github_repository.sql
var reviewHandoffGitHubRepositorySchema string

//go:embed migrations/049_review_handoff_request_repository.sql
var reviewHandoffRequestRepositorySchema string

//go:embed migrations/050_review_handoff_request_number.sql
var reviewHandoffRequestNumberSchema string

//go:embed migrations/051_queued_completion_reports.sql
var queuedCompletionReportsSchema string

//go:embed migrations/052_completion_report_production_health.sql
var completionReportProductionHealthSchema string

//go:embed migrations/053_completion_report_preflight_core.sql
var completionReportPreflightCoreSchema string

//go:embed migrations/054_completion_report_component_paths.sql
var completionReportComponentPathsSchema string

//go:embed migrations/055_completion_report_core_paths.sql
var completionReportCorePathsSchema string

//go:embed migrations/056_audit_report_no_changes.sql
var auditReportNoChangesSchema string

//go:embed migrations/057_audit_report_run_status.sql
var auditReportRunStatusSchema string

//go:embed migrations/058_staging_approval_http_status.sql
var stagingApprovalHTTPStatusSchema string

//go:embed migrations/059_completion_report_staging_health.sql
var completionReportStagingHealthSchema string

//go:embed migrations/060_audit_report_no_change_scan.sql
var auditReportNoChangeScanSchema string

//go:embed migrations/061_report_site_date_indexes.sql
var reportSiteDateIndexesSchema string

//go:embed migrations/062_report_scheduled_dates.sql
var reportScheduledDatesSchema string

//go:embed migrations/063_report_schedule_indexes.sql
var reportScheduleIndexesSchema string

//go:embed migrations/064_production_request_template.sql
var productionRequestTemplateSchema string

//go:embed migrations/065_client_production_request_templates.sql
var clientProductionRequestTemplatesSchema string

//go:embed migrations/066_run_event_request_number.sql
var runEventRequestNumberSchema string

//go:embed migrations/067_scheduled_planning_issues.sql
var scheduledPlanningIssuesSchema string

//go:embed migrations/068_run_event_local_approval_status.sql
var runEventLocalApprovalStatusSchema string

//go:embed migrations/069_runs_site_history_index.sql
var runsSiteHistoryIndexSchema string

//go:embed migrations/070_audit_component_inventory.sql
var auditComponentInventorySchema string

//go:embed migrations/071_audit_registered_core.sql
var auditRegisteredCoreSchema string

//go:embed migrations/072_scheduled_planning_reason.sql
var scheduledPlanningReasonSchema string

//go:embed migrations/073_scheduled_local_health_reason.sql
var scheduledLocalHealthReasonSchema string

//go:embed migrations/074_health_check_url_mismatch.sql
var healthCheckURLMismatchSchema string

//go:embed migrations/075_component_change_counts.sql
var componentChangeCountsSchema string

//go:embed migrations/076_previous_core_version.sql
var previousCoreVersionSchema string

//go:embed migrations/077_previous_component_versions.sql
var previousComponentVersionsSchema string

//go:embed migrations/078_no_change_audit_packages.sql
var noChangeAuditPackagesSchema string

//go:embed migrations/079_queued_no_change_audits.sql
var queuedNoChangeAuditsSchema string

//go:embed migrations/080_assembled_verified_head.sql
var assembledVerifiedHeadSchema string

//go:embed migrations/081_blocked_production_observation.sql
var blockedProductionObservationSchema string

//go:embed migrations/082_scheduled_scanner_reason.sql
var scheduledScannerReasonSchema string

//go:embed migrations/083_scheduled_visual_provider_reason.sql
var scheduledVisualProviderReasonSchema string

//go:embed migrations/084_scheduled_visual_staging_reason.sql
var scheduledVisualStagingReasonSchema string

//go:embed migrations/085_scheduled_git_image_reason.sql
var scheduledGitImageReasonSchema string

//go:embed migrations/086_git_image_missing_inspection.sql
var gitImageMissingInspectionSchema string

//go:embed migrations/087_unmatched_package_inventory.sql
var unmatchedPackageInventorySchema string

//go:embed migrations/088_unavailable_package_checks.sql
var unavailablePackageChecksSchema string

//go:embed migrations/089_wp_cli_readiness.sql
var wpCLIReadinessSchema string

//go:embed migrations/090_public_core_offer.sql
var publicCoreOfferSchema string

//go:embed migrations/091_audit_public_core_offer.sql
var auditPublicCoreOfferSchema string

//go:embed migrations/092_public_component_offer_states.sql
var publicComponentOfferStatesSchema string

//go:embed migrations/093_staging_database_state.sql
var stagingDatabaseStateSchema string

//go:embed migrations/094_production_database_state.sql
var productionDatabaseStateSchema string

//go:embed migrations/095_database_refresh_plan_state.sql
var databaseRefreshPlanStateSchema string

//go:embed migrations/096_database_refresh_requests.sql
var databaseRefreshRequestsSchema string

//go:embed migrations/097_report_database_refresh_state.sql
var reportDatabaseRefreshStateSchema string

//go:embed migrations/098_database_refresh_plan_detail.sql
var databaseRefreshPlanDetailSchema string

//go:embed migrations/099_production_database_socket.sql
var productionDatabaseSocketSchema string

//go:embed migrations/100_database_export_bytes.sql
var databaseExportBytesSchema string

//go:embed migrations/101_production_database_access.sql
var productionDatabaseAccessSchema string

//go:embed migrations/102_production_code_rollback.sql
var productionCodeRollbackSchema string

var migrations = [...]string{accountsSchema, secretsSchema, authSchema, inventorySchema, workflowSchema, configurationSchema, schedulesSchema, lifecycleSchema, clientDetailsSchema, accountProfilesSchema, blackoutsSchema, resourceLimitsSchema, stagingInspectionsSchema, remoteGitInspectionSchema, stagingGitRelationSchema, updatesBranchInspectionSchema, maintenancePreflightSchema, productionComparisonSchema, productionComparisonPathsSchema, productionComparisonReportSchema, comparedCoreVersionsSchema, visualChecksSchema, visualCheckSummarySchema, malwareChecksSchema, syncPreparationsSchema, stagingPreparationSchema, corePreparationsSchema, componentPreparationSchema, assembledUpdatesSchema, reviewPublicationsSchema, healthChecksSchema, reviewStagingObservationsSchema, reviewDeploymentObservationsSchema, reviewStagingApprovalsSchema, reviewProductionHandoffsSchema, reviewProductionVerificationsSchema, completionReportsSchema, completionReportSecuritySchema, auditReportsSchema, reportRetentionPoliciesSchema, reportRetentionCursorSchema, reviewVisualChecksSchema, completionReportVisualSchema, healthCheckRevisionsSchema, auditReportProductionCoreSchema, auditActionIndexSchema, auditRetentionCursorSchema, reviewHandoffGitHubRepositorySchema, reviewHandoffRequestRepositorySchema, reviewHandoffRequestNumberSchema, queuedCompletionReportsSchema, completionReportProductionHealthSchema, completionReportPreflightCoreSchema, completionReportComponentPathsSchema, completionReportCorePathsSchema, auditReportNoChangesSchema, auditReportRunStatusSchema, stagingApprovalHTTPStatusSchema, completionReportStagingHealthSchema, auditReportNoChangeScanSchema, reportSiteDateIndexesSchema, reportScheduledDatesSchema, reportScheduleIndexesSchema, productionRequestTemplateSchema, clientProductionRequestTemplatesSchema, runEventRequestNumberSchema, scheduledPlanningIssuesSchema, runEventLocalApprovalStatusSchema, runsSiteHistoryIndexSchema, auditComponentInventorySchema, auditRegisteredCoreSchema, scheduledPlanningReasonSchema, scheduledLocalHealthReasonSchema, healthCheckURLMismatchSchema, componentChangeCountsSchema, previousCoreVersionSchema, previousComponentVersionsSchema, noChangeAuditPackagesSchema, queuedNoChangeAuditsSchema, assembledVerifiedHeadSchema, blockedProductionObservationSchema, scheduledScannerReasonSchema, scheduledVisualProviderReasonSchema, scheduledVisualStagingReasonSchema, scheduledGitImageReasonSchema, gitImageMissingInspectionSchema, unmatchedPackageInventorySchema, unavailablePackageChecksSchema, wpCLIReadinessSchema, publicCoreOfferSchema, auditPublicCoreOfferSchema, publicComponentOfferStatesSchema, stagingDatabaseStateSchema, productionDatabaseStateSchema, databaseRefreshPlanStateSchema, databaseRefreshRequestsSchema, reportDatabaseRefreshStateSchema, databaseRefreshPlanDetailSchema, productionDatabaseSocketSchema, databaseExportBytesSchema, productionDatabaseAccessSchema, productionCodeRollbackSchema}

func migrate(ctx context.Context, db *sql.DB) error {
	// An immediate transaction serializes version discovery and schema changes.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version < 0 || version > len(migrations) {
		return fmt.Errorf("unsupported database schema version %d", version)
	}

	for index := version; index < len(migrations); index++ {
		if _, err := tx.ExecContext(ctx, migrations[index]); err != nil {
			return fmt.Errorf("apply schema migration %d: %w", index+1, err)
		}
	}
	if version < len(migrations) {
		// PRAGMA cannot bind parameters. The version comes exclusively from the migration list.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(migrations))); err != nil {
			return fmt.Errorf("record schema version: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration: %w", err)
	}
	return nil
}
