// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/malwarescanner"
	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

// StagingInspection is the isolated, read-only staging verification stage.
const StagingInspection = "inspect_staging"

// Inspection contains a site's collected WordPress and Git observations.
type Inspection struct {
	ComparedStagingCore, ComparedProductionCore            string
	FileReport                                             json.RawMessage
	HasFileReport                                          bool
	FilePaths                                              []managedfiles.ChangePath
	ComparisonState                                        string
	FilesAdded, FilesModified, FilesRemoved, FilesReplaced int
	OperationPending, GitImageMissing                      bool
	UpdatesBranch, LocalUpdates, RemoteUpdates             string
	StagingRelation                                        string
	RemoteState                                            string
	ProductionRef, StagingRef, ProductionHead, StagingHead string
	CoreVersion, RegisteredCoreVersion                     string
	PublicCoreOfferState, PublicCoreOfferVersion           string
	PublicPluginOfferState, PublicThemeOfferState          PublicComponentOfferState
	WPCLIState, WPCLIVersion                               string
	Plugins, Themes                                        int
	PluginVersions, ThemeVersions                          []InstalledVersion
	UnmatchedPackages                                      []AuditPackage
	UnavailablePackageChecks                               []string
	StagingDatabaseState, ProductionDatabaseState          string
	ProductionDatabaseSocketUnavailable                    bool
	ProductionDatabaseAccessDenied                         bool
	DatabaseRefreshPlanState, DatabaseRefreshPlanDetail    string
	Head, Branch, Upstream                                 string
	Dirty, Detached, Unborn                                bool
	Ahead, Behind                                          int
	HasCounts                                              bool
	Failure                                                string
}

// OmittedFilePaths counts managed changes outside the saved path preview.
func (i Inspection) OmittedFilePaths() int {
	return i.FilesAdded + i.FilesModified + i.FilesRemoved + i.FilesReplaced - len(i.FilePaths)
}

// CheckoutIssues reports the staging checkout conditions that require attention.
func (i Inspection) CheckoutIssues() []string {
	var issues []string
	if i.OperationPending {
		issues = append(issues, "The checkout has an unfinished Git operation.")
	}
	if i.Dirty {
		issues = append(issues, "The working tree has pending changes.")
	}
	switch {
	case i.Unborn:
		issues = append(issues, "The checkout has no commits.")
	case i.Detached:
		issues = append(issues, "The checkout has a detached HEAD.")
	case i.StagingRef != "" && i.Branch != i.StagingRef:
		issues = append(issues, fmt.Sprintf("Switch the staging checkout to %s before maintenance.", i.StagingRef))
	}
	switch {
	case i.StagingHead == "" && i.RemoteState == "missing":
		issues = append(issues, "The public staging branch is missing from the remote.")
	case i.StagingHead == "":
		issues = append(issues, "The public staging commit could not be verified.")
	case !i.Unborn && i.Head != i.StagingHead:
		switch i.StagingRelation {
		case "ahead":
			issues = append(issues, "The local checkout is ahead of public staging.")
		case "behind":
			issues = append(issues, "The local checkout is behind public staging.")
		case "both":
			issues = append(issues, "The local checkout and public staging each have commits absent from the other.")
		default:
			issues = append(issues, "The local commit differs from public staging. The commit relationship is unknown.")
		}
	}
	if i.StagingHead != "" && i.RemoteState == "missing" {
		issues = append(issues, "The production branch is missing from the remote.")
	}
	return issues
}

// BlocksMaintenance reports whether the saved staging checks allow maintenance to proceed.
func (i Inspection) BlocksMaintenance() bool {
	return len(i.MaintenanceBlockers()) != 0
}

// MaintenanceBlockers explains the conditions that prevent maintenance from proceeding.
func (i Inspection) MaintenanceBlockers() []string {
	var blockers []string
	switch i.Failure {
	case "wordpress":
		blockers = append(blockers, "The staging WordPress inventory could not be read.")
	case "git":
		if i.GitImageMissing {
			blockers = append(blockers, "The pinned Git image is missing from the broker's local Podman storage.")
		} else {
			blockers = append(blockers, "The local Git checkout could not be inspected.")
		}
	case "":
		blockers = append(blockers, i.CheckoutIssues()...)
		if i.RemoteState != "verified" && len(blockers) == 0 {
			blockers = append(blockers, "The required remote branch heads could not be verified.")
		}
		if i.Head == "" && !i.Unborn {
			blockers = append(blockers, "The local commit could not be verified.")
		}
		switch i.LocalUpdates {
		case "exists":
			blockers = append(blockers, "The dated updates branch name is in use locally.")
		case "clear":
		default:
			blockers = append(blockers, "Local availability of the dated updates branch could not be verified.")
		}
		switch i.RemoteUpdates {
		case "exists":
			blockers = append(blockers, "The dated updates branch name is in use on the remote.")
		case "clear":
		default:
			blockers = append(blockers, "Remote availability of the dated updates branch could not be verified.")
		}
	default:
		blockers = append(blockers, "A required staging check failed.")
	}
	if i.ComparisonState == "failed" {
		blockers = append(blockers, "The production snapshot comparison could not complete.")
	}
	return blockers
}

// InspectionRun is the last queued staging inspection visible to a site manager.
type InspectionRun struct {
	DatabaseExport                   bool
	ReviewApproval                   bool
	LocalStagingApproval             bool
	ReviewReconciliation             bool
	PublishedBranch                  string
	PublishedCommit                  string
	ProductionTarget                 string
	ProductionTargetHead             string
	ProductionRequestRepository      string
	ProductionRequestNumber          int64
	ProductionRequestTitle           string
	ProductionRequestDescription     string
	ProductionReleasedCommit         string
	ProductionRollbackApproved       bool
	ProductionRollbackCommit         string
	ProductionVerifiedAt             time.Time
	ProductionHTTPStatus             int
	BlockedProductionCheck           *ProductionObservation
	CompletionReportQueued           bool
	AuditReportQueued                bool
	CanGenerateAudit                 bool
	HasAuditReport                   bool
	HasCompletionReport              bool
	StagingCheckedAt                 time.Time
	StagingCheckedHead               string
	DeploymentCheckedAt              time.Time
	StagingApprovedAt                time.Time
	StagingApprovalHTTPStatus        int
	ReviewVisualRequired             bool
	ReviewVisualRun                  int64
	ReviewVisualState                string
	ReviewVisualPassed               bool
	ReviewVisualSource               int64
	DeploymentHTTPStatus             int
	DeploymentRevision               string
	AssembledPaths                   *int
	AssembledVerifiedHead            string
	ThemesChanged, PluginsChanged    *int
	ThemeChanges, PluginChanges      []ReportVersion
	CorePrepared                     bool
	CoreVersion, PreviousCoreVersion string
	CoreChanged                      int
	StagingPrepared                  bool
	StagingConflict                  bool
	StagingChanged                   int
	SyncPreparation                  bool
	SyncChanged                      int
	SyncPrepared                     bool
	Malware                          bool
	MalwareChecks                    []InspectionMalwareCheck
	HealthEnvironment                string
	HealthResult                     HealthCheck
	Visual                           bool
	VisualSummary                    *VisualSummary
	HasVisualReport                  bool
	VisualBookingUncertain           bool
	VisualPollingResumable           bool
	Preflight                        bool
	ID                               int64
	State                            string
	PauseReason                      string
	CurrentStage, StageFailure       string
	Blackout                         bool
	QueuedAt                         time.Time
	ScheduledDate                    string
	Result                           *Inspection
}

// InspectionMalwareCheck pairs a saved scan result with its workflow stage.
type InspectionMalwareCheck struct {
	Label   string
	Summary malwarescanner.Result
}

// HasAssembledBundle reports whether the final bundle contains file changes.
func (r InspectionRun) HasAssembledBundle() bool {
	return r.AssembledPaths != nil && *r.AssembledPaths > 0
}

// ProductionPullRequestURL links to the recorded request or the provider's manual request form.
func (r InspectionRun) ProductionPullRequestURL() string {
	if r.ProductionTarget == "" || r.PublishedBranch == "" {
		return ""
	}
	repository := r.ProductionRequestRepository
	githubPath, github := strings.CutPrefix(repository, "https://github.com")
	gitlabPath, gitlab := strings.CutPrefix(repository, "https://gitlab.com")
	bitbucketPath, bitbucket := strings.CutPrefix(repository, "https://bitbucket.org")
	switch {
	case github && twoPartRepositoryPattern.MatchString(githubPath):
		if r.ProductionRequestNumber > 0 {
			return repository + "/pull/" + strconv.FormatInt(r.ProductionRequestNumber, 10)
		}
		return repository + "/compare/" + url.PathEscape(r.ProductionTarget) + "..." +
			url.PathEscape(r.PublishedBranch) + "?expand=1"
	case gitlab && gitlabRepositoryPattern.MatchString(gitlabPath):
		if r.ProductionRequestNumber > 0 {
			return repository + "/-/merge_requests/" + strconv.FormatInt(r.ProductionRequestNumber, 10)
		}
		query := url.Values{
			"change_branches":              {"true"},
			"merge_request[source_branch]": {r.PublishedBranch},
			"merge_request[target_branch]": {r.ProductionTarget},
		}
		return repository + "/-/merge_requests/new?" + query.Encode()
	case bitbucket && twoPartRepositoryPattern.MatchString(bitbucketPath):
		if r.ProductionRequestNumber > 0 {
			return repository + "/pull-requests/" + strconv.FormatInt(r.ProductionRequestNumber, 10)
		}
		query := url.Values{"source": {r.PublishedBranch}, "dest": {r.ProductionTarget}, "t": {"1"}}
		return repository + "/pull-requests/new?" + query.Encode()
	default:
		return ""
	}
}

// StagingMatchesReview reports whether both saved public staging observations match the review.
func (r InspectionRun) StagingMatchesReview() bool {
	return r.PublishedCommit != "" && r.StagingApprovedAt.IsZero() &&
		r.StagingCheckedHead == r.PublishedCommit && r.DeploymentRevision == r.PublishedCommit
}

// CanApproveStaging reports whether staging has satisfied its configured visual gate.
func (r InspectionRun) CanApproveStaging() bool {
	return r.StagingMatchesReview() && (r.ReviewVisualPassed || (!r.ReviewVisualRequired && r.ReviewVisualRun == 0))
}

var inspectionStageLabels = map[string]string{
	StagingInspection:     "Inspect staging",
	MaintenancePreflight:  "Maintenance preflight",
	PrepareProductionSync: "Prepare production sync bundle",
	CheckDatabaseExport:   "Check production database export",
	RefreshDatabase:       "Prepare staging database candidate",
	CutoverDatabase:       "Activate staging database candidate",
	PrepareStagingSync:    "Prepare staging bundle",
	PreUpdateScan:         "Scan before updates",
	UpdateCore:            "Prepare WordPress core update",
	UpdateThemes:          "Prepare theme updates",
	UpdatePlugins:         "Prepare plugin updates",
	PostUpdateScan:        "Scan after updates",
	AssembleUpdates:       "Assemble review bundle",
	PublishReview:         "Publish review branch",
	VerifyUpdates:         "Visual check",
	MalwareInspection:     "Filesystem malware scan",
	StagingHealth:         "Check local staging availability",
	PublicStagingHealth:   "Check public staging availability",
	ProductionHealth:      "Check production availability",
}

// StageLabel returns the display label for the run's current inspection stage.
func (r InspectionRun) StageLabel() string {
	return inspectionStageLabels[r.CurrentStage]
}

// SaveInspection records the observations produced by a running staging inspection.
func (q *Queue) SaveInspection(ctx context.Context, attemptID int64, value Inspection) error {
	if value.RemoteState == "" {
		value.RemoteState = "not_checked"
	}
	paths, err := json.Marshal(value.FilePaths)
	if err != nil {
		return err
	}
	plugins, err := encodeInstalledVersions(value.PluginVersions)
	if err != nil {
		return err
	}
	themes, err := encodeInstalledVersions(value.ThemeVersions)
	if err != nil {
		return err
	}
	unmatched, err := json.Marshal(value.UnmatchedPackages)
	if err != nil {
		return err
	}
	unavailable, err := json.Marshal(value.UnavailablePackageChecks)
	if err != nil {
		return err
	}
	res, err := q.db.ExecContext(ctx, `
		INSERT INTO staging_inspections (
			attempt_id, core_version, plugin_count, theme_count, git_head, git_branch,
			git_dirty, git_detached, git_unborn, git_upstream, git_ahead, git_behind, git_has_counts, failure,
			remote_state, production_ref, staging_ref, production_head, staging_head, staging_relation,
			updates_branch, local_updates, remote_updates, preflight_blocked, git_operation_pending,
			comparison_state, files_added, files_modified, files_removed, files_replaced, file_paths, file_report,
			compared_staging_core, compared_production_core, plugin_versions, theme_versions, registered_core_version, git_image_missing, unmatched_packages, unavailable_package_checks, wp_cli_state, wp_cli_version, public_core_offer_state, public_core_offer_version, public_plugin_offer_state, public_theme_offer_state, staging_database_state, production_database_state, database_refresh_plan_state, database_refresh_plan_detail, production_database_socket_unavailable, production_database_access_denied
		)
		SELECT a.id, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name IN (?, ?)`,
		value.CoreVersion, value.Plugins, value.Themes, value.Head, value.Branch, value.Dirty, value.Detached,
		value.Unborn, value.Upstream, value.Ahead, value.Behind, value.HasCounts, value.Failure, value.RemoteState, value.ProductionRef, value.StagingRef, value.ProductionHead, value.StagingHead, value.StagingRelation, value.UpdatesBranch, value.LocalUpdates, value.RemoteUpdates, value.BlocksMaintenance(), value.OperationPending,
		value.ComparisonState, value.FilesAdded, value.FilesModified, value.FilesRemoved, value.FilesReplaced, string(paths), []byte(value.FileReport),
		value.ComparedStagingCore, value.ComparedProductionCore, plugins, themes, value.RegisteredCoreVersion, value.GitImageMissing, string(unmatched), string(unavailable), value.WPCLIState, value.WPCLIVersion, value.PublicCoreOfferState, value.PublicCoreOfferVersion, value.PublicPluginOfferState, value.PublicThemeOfferState, value.StagingDatabaseState, value.ProductionDatabaseState, value.DatabaseRefreshPlanState, value.DatabaseRefreshPlanDetail, value.ProductionDatabaseSocketUnavailable, value.ProductionDatabaseAccessDenied, attemptID, StagingInspection, MaintenancePreflight)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrTransition
	}
	return nil
}

// LatestInspection returns the latest staging inspection and any durable observations.
func (q *Queue) LatestInspection(ctx context.Context, actorID, siteID int64) (*InspectionRun, error) {
	runs, err := q.inspectionRuns(ctx, actorID, siteID, 0, 1)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return &runs[0], nil
}

// RecentInspections returns recent checks plus a lookahead for history navigation.
func (q *Queue) RecentInspections(ctx context.Context, actorID, siteID int64) ([]InspectionRun, error) {
	return q.inspectionRuns(ctx, actorID, siteID, 0, 11)
}

// EarlierInspections returns checks preceding the given history cursor.
func (q *Queue) EarlierInspections(ctx context.Context, actorID, siteID, before int64) ([]InspectionRun, error) {
	return q.inspectionRuns(ctx, actorID, siteID, before, 10)
}

func (q *Queue) inspectionRuns(ctx context.Context, actorID, siteID, before int64, limit int) ([]InspectionRun, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT r.id, r.status, r.blackout_held_at IS NOT NULL, r.created_at, s.name = ?, s.name = ?, s.name = ?, COALESCE(v.summary, ''), next.run_id IS NOT NULL, p.changed_paths, COALESCE(st.conflict, 0), st.changed_paths, COALESCE(cp.package_version, ''), COALESCE(cp.previous_core_version, ''), cp.changed_paths, th.changed_paths, pl.changed_paths,
			(
				SELECT json_group_array(json_object('slug', json_extract(pkg.value, '$.slug'),
					'version', json_extract(pkg.value, '$.version'),
					'changed_paths', (SELECT value FROM json_each(th.component_changes) WHERE key = json_extract(pkg.value, '$.slug')),
					'previous_version', (SELECT value FROM json_each(th.previous_component_versions) WHERE key = json_extract(pkg.value, '$.slug'))))
				FROM json_each(th.releases) pkg),
			(
				SELECT json_group_array(json_object('slug', json_extract(pkg.value, '$.slug'),
					'version', json_extract(pkg.value, '$.version'),
					'changed_paths', (SELECT value FROM json_each(pl.component_changes) WHERE key = json_extract(pkg.value, '$.slug')),
					'previous_version', (SELECT value FROM json_each(pl.previous_component_versions) WHERE key = json_extract(pkg.value, '$.slug'))))
				FROM json_each(pl.releases) pkg), assembled.changed_paths, COALESCE(assembled.verified_head, ''), COALESCE(assembled.audit_pending, 0), COALESCE(r.status = 'paused' AND r.pause_reason = 'approval' AND current.name = 'assemble_updates' AND review.name IS NOT NULL, 0), COALESCE(r.status = 'paused' AND r.pause_reason = 'reconciliation' AND current.name = 'publish_review', 0), COALESCE(publication.branch, ''),
			COALESCE(publication.commit_hash, ''), publication.staging_checked_at, COALESCE(publication.staging_checked_head, ''),
			publication.deployment_checked_at, COALESCE(publication.deployment_http_status, 0), COALESCE(publication.deployment_revision, ''),
			staging_approval.approved_at, COALESCE(staging_approval.deployment_http_status, 0),
			r.review_visual_required, COALESCE(review_visual.check_run_id, 0), COALESCE(review_check.status, ''),
			COALESCE(review_check.status = 'completed' AND review_result.outcome = 'succeeded'
				AND json_extract(CASE WHEN json_valid(review_result.summary) THEN review_result.summary ELSE '{}' END, '$.verdict') = 'pass', 0),
			COALESCE(visual_source.review_run_id, 0),
			COALESCE(handoff.target_branch, ''), COALESCE(handoff.target_head, ''), COALESCE(handoff.request_repository, ''), COALESCE(handoff.request_number, 0),
			COALESCE(released.production_commit, ''), rb.run_id IS NOT NULL, COALESCE(rb.verified_commit, ''), released.verified_at, COALESCE(handoff.blocked_observation, 'null'), COALESCE(released.production_http_status, 0), COALESCE(released.report_pending, 0),
			COALESCE(r.status IN ('completed', 'failed') AND v.outcome IN ('succeeded', 'failed')
				AND v.project_id <> '' AND v.remote_run_id <> '', 0),
			COALESCE((SELECT m.summary FROM malware_checks m JOIN run_attempts ma ON ma.id = m.attempt_id
				WHERE ma.run_id = r.id AND ma.step = 0 AND s.name = ? ORDER BY ma.id DESC LIMIT 1), ''),
			COALESCE((SELECT m.summary FROM malware_checks m JOIN run_attempts ma ON ma.id = m.attempt_id
				JOIN run_steps ms ON ms.run_id = ma.run_id AND ms.position = ma.step
				WHERE ma.run_id = r.id AND ms.name = ? ORDER BY ma.id DESC LIMIT 1), ''),
			COALESCE((SELECT m.summary FROM malware_checks m JOIN run_attempts ma ON ma.id = m.attempt_id
				JOIN run_steps ms ON ms.run_id = ma.run_id AND ms.position = ma.step
				WHERE ma.run_id = r.id AND ms.name = ? ORDER BY ma.id DESC LIMIT 1), ''),
			s.name, COALESCE(r.scheduled_date, ''), COALESCE(h.state, ''), COALESCE(h.http_status, 0), COALESCE(h.deployment_revision, ''), COALESCE(h.url_mismatch, 0),
			COALESCE(r.pause_reason, ''), COALESCE(current.name, ''),
			COALESCE((SELECT e.event FROM run_events e
				WHERE e.run_id = r.id AND (e.event IN ('attempt.update_target_missing', 'attempt.update_archive_release', 'attempt.update_archive_missing', 'attempt.update_archive_checksum', 'attempt.update_packages_changed', 'attempt.core_package_missing', 'attempt.component_packages_missing') OR e.event GLOB 'attempt.database_cutover_*' OR e.event IN ('attempt.database_source_socket_unavailable', 'attempt.database_source_access_denied', 'attempt.database_source_export_not_started', 'attempt.database_source_export_timeout') OR e.event GLOB 'attempt.database_export_*')
					AND e.attempt_id = (SELECT max(a.id) FROM run_attempts a
						WHERE a.run_id = r.id AND a.step = r.current_step AND a.status = 'failed')
					AND r.status = 'failed'
				ORDER BY e.id DESC LIMIT 1), ''),
			COALESCE(r.status = 'paused' AND r.pause_reason = 'approval' AND current.name = 'staging_health' AND current.approval_required = 1, 0),
			COALESCE(r.status = 'paused' AND r.pause_reason = 'reconciliation' AND current.name = ?
				AND v.project_id <> '' AND v.remote_run_id = '' AND v.outcome = '', 0),
			COALESCE(r.status = 'paused' AND r.pause_reason = 'reconciliation' AND current.name = ?
				AND r.interrupted_status <> 'cancelling' AND v.remote_run_id <> '' AND v.outcome = '', 0),
			r.status IN ('paused', 'cancelled', 'failed', 'completed') AND s.name IN (?, ?) AND EXISTS (
				SELECT 1 FROM run_attempts a JOIN staging_inspections i ON i.attempt_id = a.id
				WHERE a.run_id = r.id AND a.step = 0 AND a.status IN ('succeeded', 'failed')
					AND a.ended_at IS NOT NULL AND i.core_version <> ''),
			EXISTS (SELECT 1 FROM audit_reports report WHERE report.run_id = r.id AND report.site_id = r.site_id),
			EXISTS (SELECT 1 FROM completion_reports report WHERE report.run_id = r.id AND report.site_id = r.site_id),
			(SELECT max(a.id) FROM run_attempts a
			 JOIN staging_inspections i ON i.attempt_id = a.id WHERE a.run_id = r.id)
		FROM runs r JOIN run_steps s ON s.run_id = r.id AND s.position = 0
		LEFT JOIN visual_checks v ON v.run_id = r.id
		LEFT JOIN run_steps local_health ON local_health.run_id = r.id AND local_health.name = 'staging_health'
		LEFT JOIN health_checks h ON h.attempt_id = (SELECT max(ha.id) FROM run_attempts ha
			WHERE ha.run_id = r.id AND ha.step = COALESCE(local_health.position, s.position))
		LEFT JOIN sync_preparations p ON p.run_id = r.id
		LEFT JOIN staging_preparations st ON st.run_id = r.id
		LEFT JOIN core_preparations cp ON cp.run_id = r.id
		LEFT JOIN component_preparations th ON th.run_id = r.id AND th.kind = 'theme'
		LEFT JOIN component_preparations pl ON pl.run_id = r.id AND pl.kind = 'plugin'
		LEFT JOIN assembled_updates assembled ON assembled.run_id = r.id
		LEFT JOIN run_steps current ON current.run_id = r.id AND current.position = r.current_step
		LEFT JOIN run_steps review ON review.run_id = r.id AND review.position = r.current_step + 1 AND review.name = 'publish_review'
		LEFT JOIN review_publications publication ON publication.run_id = r.id
		LEFT JOIN review_visual_checks review_visual ON review_visual.check_run_id = (
			SELECT max(linked.check_run_id) FROM review_visual_checks linked
			WHERE linked.review_run_id = r.id AND linked.reviewed_commit = publication.commit_hash)
		LEFT JOIN runs review_check ON review_check.id = review_visual.check_run_id
		LEFT JOIN visual_checks review_result ON review_result.run_id = review_check.id
		LEFT JOIN review_visual_checks visual_source ON visual_source.check_run_id = r.id
		LEFT JOIN review_staging_approvals staging_approval ON staging_approval.run_id = publication.run_id
			AND staging_approval.commit_hash = publication.commit_hash
		LEFT JOIN review_production_handoffs handoff ON handoff.run_id = staging_approval.run_id
		LEFT JOIN review_production_verifications released ON released.run_id = handoff.run_id
		LEFT JOIN production_code_rollbacks rb ON rb.run_id = released.run_id
		LEFT JOIN run_steps next ON next.run_id = r.id AND next.position = 1 AND next.name = 'prepare_production_sync'
		WHERE r.site_id = ? AND s.name IN (?, ?, ?, ?, ?, ?, ?, ?) AND (r.scheduled_date IS NULL OR s.name = ?)
		AND (? = 0 OR r.id < ?)
		AND NOT EXISTS (SELECT 1 FROM run_steps later WHERE later.run_id = r.id
			AND later.position > 0 AND NOT ((later.position = 1 AND later.name = 'prepare_production_sync')
			OR (later.position = 2 AND later.name = 'prepare_staging_sync')
			OR (later.position IN (1, 3) AND later.name = 'refresh_database')
			OR (later.position IN (2, 4) AND later.name = 'cutover_database')
			OR (later.position >= 3 AND later.name IN ('staging_health', 'pre_update_scan', 'update_core', 'update_themes', 'update_plugins', 'post_update_scan', 'assemble_updates', 'publish_review'))))
		ORDER BY r.id DESC LIMIT ?`, MaintenancePreflight, VerifyUpdates, MalwareInspection, MalwareInspection, PreUpdateScan, PostUpdateScan, VerifyUpdates, VerifyUpdates, StagingInspection, MaintenancePreflight,
		siteID, StagingInspection, MaintenancePreflight, VerifyUpdates, MalwareInspection, StagingHealth, PublicStagingHealth, ProductionHealth, CheckDatabaseExport, MaintenancePreflight, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []InspectionRun
	var attempts []sql.NullInt64
	for rows.Next() {
		var run InspectionRun
		var attempt sql.NullInt64
		var created int64
		var summary, malware, preUpdateMalware, postUpdateMalware, firstStage, themeChanges, pluginChanges, stageFailure, productionObservation string
		var syncChanged, stagingChanged, coreChanged, stagingCheckedAt, deploymentCheckedAt, stagingApprovedAt, productionVerifiedAt sql.NullInt64
		if err := rows.Scan(&run.ID, &run.State, &run.Blackout, &created, &run.Preflight, &run.Visual, &run.Malware, &summary, &run.SyncPreparation, &syncChanged, &run.StagingConflict, &stagingChanged, &run.CoreVersion, &run.PreviousCoreVersion, &coreChanged, &run.ThemesChanged, &run.PluginsChanged, &themeChanges, &pluginChanges, &run.AssembledPaths, &run.AssembledVerifiedHead, &run.AuditReportQueued, &run.ReviewApproval, &run.ReviewReconciliation, &run.PublishedBranch, &run.PublishedCommit, &stagingCheckedAt, &run.StagingCheckedHead, &deploymentCheckedAt, &run.DeploymentHTTPStatus, &run.DeploymentRevision, &stagingApprovedAt, &run.StagingApprovalHTTPStatus, &run.ReviewVisualRequired, &run.ReviewVisualRun, &run.ReviewVisualState, &run.ReviewVisualPassed, &run.ReviewVisualSource, &run.ProductionTarget, &run.ProductionTargetHead, &run.ProductionRequestRepository, &run.ProductionRequestNumber, &run.ProductionReleasedCommit, &run.ProductionRollbackApproved, &run.ProductionRollbackCommit, &productionVerifiedAt, &productionObservation, &run.ProductionHTTPStatus, &run.CompletionReportQueued, &run.HasVisualReport, &malware, &preUpdateMalware, &postUpdateMalware, &firstStage, &run.ScheduledDate, &run.HealthResult.State, &run.HealthResult.HTTPStatus, &run.HealthResult.Revision, &run.HealthResult.URLMismatch, &run.PauseReason, &run.CurrentStage, &stageFailure, &run.LocalStagingApproval, &run.VisualBookingUncertain, &run.VisualPollingResumable, &run.CanGenerateAudit, &run.HasAuditReport, &run.HasCompletionReport, &attempt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(themeChanges), &run.ThemeChanges); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(pluginChanges), &run.PluginChanges); err != nil {
			return nil, err
		}
		if stagingCheckedAt.Valid {
			run.StagingCheckedAt = time.Unix(stagingCheckedAt.Int64, 0).UTC()
		}
		if deploymentCheckedAt.Valid {
			run.DeploymentCheckedAt = time.Unix(deploymentCheckedAt.Int64, 0).UTC()
		}
		if stagingApprovedAt.Valid {
			run.StagingApprovedAt = time.Unix(stagingApprovedAt.Int64, 0).UTC()
		}
		if err := json.Unmarshal([]byte(productionObservation), &run.BlockedProductionCheck); err != nil {
			return nil, err
		}
		if productionVerifiedAt.Valid {
			run.ProductionVerifiedAt = time.Unix(productionVerifiedAt.Int64, 0).UTC()
		}
		run.StageFailure = runEventLabels[stageFailure]
		run.DatabaseExport = firstStage == CheckDatabaseExport
		run.QueuedAt = time.Unix(created, 0).UTC()
		switch firstStage {
		case StagingHealth:
			run.HealthEnvironment = "Local staging"
		case PublicStagingHealth:
			run.HealthEnvironment = "Public staging"
		case ProductionHealth:
			run.HealthEnvironment = "Production"
		}
		run.SyncPrepared, run.SyncChanged = syncChanged.Valid, int(syncChanged.Int64)
		run.StagingPrepared, run.StagingChanged = stagingChanged.Valid, int(stagingChanged.Int64)
		run.CorePrepared, run.CoreChanged = coreChanged.Valid, int(coreChanged.Int64)
		if summary != "" {
			run.VisualSummary = new(VisualSummary)
			if err := json.Unmarshal([]byte(summary), run.VisualSummary); err != nil {
				return nil, err
			}
		}
		for _, scan := range []struct{ label, payload string }{
			{"Malware scan", malware},
			{"Pre-update malware scan", preUpdateMalware},
			{"Post-update malware scan", postUpdateMalware},
		} {
			if scan.payload == "" {
				continue
			}
			check := InspectionMalwareCheck{Label: scan.label}
			if err := json.Unmarshal([]byte(scan.payload), &check.Summary); err != nil {
				return nil, err
			}
			run.MalwareChecks = append(run.MalwareChecks, check)
		}
		runs = append(runs, run)
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for index, attempt := range attempts {
		if attempt.Valid {
			runs[index].Result, err = readInspection(ctx, tx, attempt.Int64)
			if err != nil {
				return nil, err
			}
		}
	}
	return runs, tx.Commit()
}

func readInspection(ctx context.Context, tx *sql.Tx, attempt int64) (*Inspection, error) {
	var i Inspection
	var paths, registeredPlugins, registeredThemes, unmatched, unavailable string
	err := tx.QueryRowContext(ctx, `
		SELECT core_version,plugin_count,theme_count,git_head,git_branch,git_dirty,git_detached,
			git_unborn,git_upstream,git_ahead,git_behind,git_has_counts,failure,
			remote_state,production_ref,staging_ref,production_head,staging_head,staging_relation,
			updates_branch,local_updates,remote_updates,git_operation_pending,
			comparison_state,files_added,files_modified,files_removed,files_replaced,file_paths,file_report IS NOT NULL,
			compared_staging_core,compared_production_core,registered_core_version,git_image_missing,unmatched_packages,unavailable_package_checks,wp_cli_state,wp_cli_version,public_core_offer_state,public_core_offer_version,public_plugin_offer_state,public_theme_offer_state,staging_database_state,production_database_state,database_refresh_plan_state,database_refresh_plan_detail,production_database_socket_unavailable,production_database_access_denied,
			(SELECT json_group_array(json(value)) FROM json_each(plugin_versions)
				WHERE json_extract(value, '$.registered_version') <> '' OR json_extract(value, '$.public_offer_version') <> ''),
			(SELECT json_group_array(json(value)) FROM json_each(theme_versions)
				WHERE json_extract(value, '$.registered_version') <> '' OR json_extract(value, '$.public_offer_version') <> '')
		FROM staging_inspections WHERE attempt_id = ?`, attempt).
		Scan(&i.CoreVersion, &i.Plugins, &i.Themes, &i.Head, &i.Branch, &i.Dirty, &i.Detached,
			&i.Unborn, &i.Upstream, &i.Ahead, &i.Behind, &i.HasCounts, &i.Failure,
			&i.RemoteState, &i.ProductionRef, &i.StagingRef, &i.ProductionHead, &i.StagingHead, &i.StagingRelation, &i.UpdatesBranch, &i.LocalUpdates, &i.RemoteUpdates, &i.OperationPending,
			&i.ComparisonState, &i.FilesAdded, &i.FilesModified, &i.FilesRemoved, &i.FilesReplaced, &paths, &i.HasFileReport,
			&i.ComparedStagingCore, &i.ComparedProductionCore, &i.RegisteredCoreVersion, &i.GitImageMissing, &unmatched, &unavailable, &i.WPCLIState, &i.WPCLIVersion, &i.PublicCoreOfferState, &i.PublicCoreOfferVersion, &i.PublicPluginOfferState, &i.PublicThemeOfferState, &i.StagingDatabaseState, &i.ProductionDatabaseState, &i.DatabaseRefreshPlanState, &i.DatabaseRefreshPlanDetail, &i.ProductionDatabaseSocketUnavailable, &i.ProductionDatabaseAccessDenied, &registeredPlugins, &registeredThemes)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(paths), &i.FilePaths); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(registeredPlugins), &i.PluginVersions); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(registeredThemes), &i.ThemeVersions); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(unmatched), &i.UnmatchedPackages); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(unavailable), &i.UnavailablePackageChecks); err != nil {
		return nil, err
	}
	return &i, nil
}

// InspectionFileReport returns the saved path report for a site inspection the actor can manage.
func (q *Queue) InspectionFileReport(ctx context.Context, actorID, siteID, runID int64) ([]byte, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	var report []byte
	err = tx.QueryRowContext(ctx, `
		SELECT i.file_report FROM runs r
		JOIN run_steps s ON s.run_id = r.id AND s.position = 0
		JOIN run_attempts a ON a.run_id = r.id AND a.step = s.position
		JOIN staging_inspections i ON i.attempt_id = a.id
		WHERE r.id = ? AND r.site_id = ? AND s.name IN (?, ?) AND (r.scheduled_date IS NULL OR s.name = ?)
		AND NOT EXISTS (SELECT 1 FROM run_steps later WHERE later.run_id = r.id
			AND later.position > 0 AND NOT ((later.position = 1 AND later.name = 'prepare_production_sync')
			OR (later.position = 2 AND later.name = 'prepare_staging_sync')
			OR (later.position IN (1, 3) AND later.name = 'refresh_database')
			OR (later.position IN (2, 4) AND later.name = 'cutover_database')
			OR (later.position >= 3 AND later.name IN ('staging_health', 'pre_update_scan', 'update_core', 'update_themes', 'update_plugins', 'post_update_scan', 'assemble_updates', 'publish_review'))))
		ORDER BY a.id DESC LIMIT 1`, runID, siteID, StagingInspection, MaintenancePreflight).Scan(&report)
	if err != nil {
		return nil, err
	}
	return report, tx.Commit()
}

// InspectionGitSettings returns the immutable Git choices captured by a running inspection.
func (q *Queue) InspectionGitSettings(ctx context.Context, attemptID int64) (remote, production, staging, updates string, err error) {
	var prefix string
	var created int64
	var scheduled sql.NullString
	err = q.db.QueryRowContext(ctx, `
		SELECT c.git_remote,c.production_branch,c.staging_branch,c.updates_prefix,r.created_at,r.scheduled_date FROM run_attempts a
		JOIN runs r ON r.id = a.run_id
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		WHERE a.id = ? AND a.status = 'running' AND s.name IN (?, ?)`, attemptID, StagingInspection, MaintenancePreflight).
		Scan(&remote, &production, &staging, &prefix, &created, &scheduled)
	if err == nil {
		date := time.Unix(created, 0).UTC()
		if scheduled.Valid {
			date, err = time.Parse(time.DateOnly, scheduled.String)
		}
		updates = prefix + "/" + date.Format("01022006")
	}
	return
}

func (q *Queue) recoverInspections(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id, s.name, i.failure, i.remote_state, i.comparison_state, i.preflight_blocked FROM run_attempts a
		JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		LEFT JOIN staging_inspections i ON i.attempt_id = a.id
		WHERE a.status = 'unknown' AND s.name IN (?, ?) ORDER BY a.id`, StagingInspection, MaintenancePreflight)
	if err != nil {
		return err
	}
	defer rows.Close()
	type recovery struct {
		id      int64
		outcome Outcome
	}
	var pending []recovery
	for rows.Next() {
		var id int64
		var step string
		var failure, remote, comparison sql.NullString
		var blocked sql.NullBool
		if err := rows.Scan(&id, &step, &failure, &remote, &comparison, &blocked); err != nil {
			return err
		}
		// Read-only inspections can be retried when no complete observations were stored.
		outcome := NoEffect
		if failure.Valid {
			outcome = Succeeded
			if failure.String != "" || remote.String == "failed" || remote.String == "missing" || comparison.String == "failed" ||
				(step == MaintenancePreflight && (!blocked.Valid || blocked.Bool)) {
				outcome = Failed
			}
		}
		pending = append(pending, recovery{id: id, outcome: outcome})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range pending {
		if err := q.Resolve(ctx, item.id, item.outcome); err != nil {
			return fmt.Errorf("reconcile read-only staging inspection: %w", err)
		}
	}
	return nil
}
