// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RunEvent is a recorded stage transition or operator action.
type RunEvent struct {
	ID                  int64     `json:"id"`
	Name                string    `json:"event"`
	Stage               string    `json:"stage,omitempty"`
	Actor               string    `json:"operator,omitempty"`
	At                  time.Time `json:"at"`
	RequestNumber       int64     `json:"request_number,omitempty"`
	LocalHTTPStatus     int       `json:"local_staging_http_status,omitempty"`
	DatabaseExportBytes int64     `json:"database_export_bytes,omitempty"`
}

var runEventLabels = map[string]string{
	"run.queued":                    "Run queued",
	"run.pause":                     "Pause requested",
	"run.resume":                    "Resume requested",
	"run.cancel":                    "Cancellation requested",
	"run.approve":                   "Review publication approved",
	"run.approve_database_cutover":  "Staging database cutover approved",
	"run.database_operation_closed": "Unconfirmed database operation closed after operator inspection",
	"run.blackout_override":         "Blackout overridden",
	"attempt.started":               "Stage started",
	"attempt.succeeded":             "Stage succeeded",
	"attempt.failed":                "Stage failed",
	"attempt.database_candidate_transfer_timeout":       "The database copy exceeded its transfer time limit. The staging candidate may contain a partial export.",
	"attempt.database_candidate_size_limit":             "The database copy exceeded its size limit. The staging candidate may contain a partial export.",
	"attempt.database_candidate_uncertain":              "Candidate preparation could not be confirmed. Check the broker receipt before retrying.",
	"attempt.database_candidate_prepared":               "Staging database candidate prepared and verified",
	"attempt.database_candidate_blocked":                "Database candidate preparation was blocked by the broker",
	"attempt.database_export_exported":                  "Production database export verified. SQL was discarded.",
	"attempt.database_export_not_configured":            "The production database export is not configured.",
	"attempt.database_export_source_socket_unavailable": "The production database socket was unavailable.",
	"attempt.database_export_source_identity_mismatch":  "The production database URLs did not match the registration.",
	"attempt.database_export_source_layout_unsupported": "The production database layout is unsupported.",
	"attempt.database_export_transfer_timeout":          "The production export exceeded its transfer time limit.",
	"attempt.database_export_size_limit":                "The production export exceeded its size limit.",
	"attempt.database_export_unavailable":               "The broker could not complete the production database export.",
	"attempt.database_source_access_denied":             "The production database account was refused or lacks schema-wide SELECT access.",
	"attempt.database_export_source_access_denied":      "The production database account was refused or lacks schema-wide SELECT access.",
	"attempt.database_source_export_timeout":            "The production export timed out before sending SQL. The staging import did not start.",
	"attempt.database_source_export_not_started":        "The production export returned no SQL. The staging import did not start.",
	"attempt.database_source_socket_unavailable":        "The production database socket was unavailable before copying started.",
	"attempt.database_receipt_confirmed":                "Completed database operation verified from broker receipt",
	"attempt.database_cutover_cutover_not_configured":   "Database cutover is not registered with the broker.",
	"attempt.database_cutover_candidate_not_configured": "The staging candidate is not registered with the broker.",
	"attempt.database_cutover_receipt_missing":          "The prepared candidate receipt is missing or its registration changed.",
	"attempt.database_cutover_candidate_mismatch":       "The candidate no longer matches the saved staging URLs or table layout.",
	"attempt.database_cutover_candidate_occupied":       "The candidate schema already contains tables.",
	"attempt.database_cutover_active_identity_mismatch": "The active staging database no longer matches its registered WordPress URLs.",
	"attempt.database_cutover_server_unsupported":       "This cutover requires MariaDB 10.6.1 or newer.",
	"attempt.database_cutover_schema_access_missing":    "The cutover account lacks schema-wide SELECT access to a required schema.",
	"attempt.database_cutover_schema_unsupported":       "A cutover schema contains unsupported tables or database objects.",
	"attempt.database_cutover_previous_schema_occupied": "The previous staging schema already contains tables. Review those tables before another cutover.",
	"attempt.database_cutover_schema_changed":           "The active staging or candidate table inventory changed.",
	"attempt.database_cutover_identity_changed":         "The staging or candidate WordPress URLs changed during verification.",
	"attempt.database_cutover_cutover_busy":             "Another database cutover is using the staging schema.",
	"attempt.update_target_missing":                     "A registered plugin or theme entry was missing from the prepared checkout",
	"attempt.update_archive_release":                    "An update archive version or entry did not match the release pinned for this run",
	"attempt.update_archive_missing":                    "A registered update archive was missing from the broker host",
	"attempt.update_archive_checksum":                   "An update archive did not match the checksum pinned for this run",
	"attempt.update_packages_changed":                   "Broker packages no longer match the releases pinned for this run",
	"attempt.core_package_missing":                      "No WordPress core package is registered with the broker",
	"attempt.component_packages_missing":                "No packages of this type are registered with the broker",
	"attempt.unknown":                                   "Stage needs reconciliation",
	"attempt.interrupted":                               "Stage interrupted",
	"attempt.no_effect":                                 "Attempt reconciled without a result",
	"review.no_changes":                                 "Review bundle had no changes",
	"review.publication_reconciled":                     "Review branch confirmed after reconciliation",
	"review.staging_git_observed":                       "Public staging Git branch checked",
	"review.staging_deployment_observed":                "Public staging deployment checked",
	"review.staging_approved":                           "Public staging approved",
	string(HandoffReviewRef):                            "Production handoff blocked by the review branch",
	string(HandoffProductionAbsent):                     "Production handoff blocked because the production branch was missing",
	string(HandoffProductionMoved):                      "Production handoff blocked because the production branch moved",
	"review.production_handoff":                         "Production pull request handoff confirmed",
	"review.request_link_refreshed":                     "Production pull request link refreshed",
	"review.production_request_recorded":                "Production request number recorded",
	"review.production_not_promoted":                    "Production branch had not advanced from the confirmed target",
	"review.production_ancestry_unverified":             "Production commit ancestry could not be verified",
	"review.production_tree_unverified":                 "Production managed files could not be compared",
	"review.production_managed_files_differ":            "Production managed files differed from the reviewed commit",
	"review.production_ref_changed":                     "Production branch changed during verification",
	"review.production_deployment_blocked":              "Production deployment did not confirm the expected revision",
	"review.production_rollback_approved":               "Production code rollback approved",
	"review.production_rollback_verified":               "Production code rollback verified",
	"review.production_verified":                        "Production release verified",
	"report.audit_generated":                            "Updates audit saved",
	"report.completion_generated":                       "Completion report saved",
	"visual.booking_abandoned":                          "Unconfirmed visual booking abandoned",
}

// UpdatePackageIssue identifies a known failure before a package can be prepared.
type UpdatePackageIssue string

const (
	UpdatePackagesMissing UpdatePackageIssue = "missing"
	UpdatePackagesChanged UpdatePackageIssue = "attempt.update_packages_changed"
	UpdateArchiveMissing  UpdatePackageIssue = "attempt.update_archive_missing"
	UpdateArchiveChecksum UpdatePackageIssue = "attempt.update_archive_checksum"
	UpdateArchiveRelease  UpdatePackageIssue = "attempt.update_archive_release"
	UpdateTargetMissing   UpdatePackageIssue = "attempt.update_target_missing"
)

// RecordUpdatePackageIssue records a known package failure for an active update attempt.
func (q *Queue) RecordUpdatePackageIssue(ctx context.Context, attemptID int64, issue UpdatePackageIssue) error {
	switch issue {
	case UpdatePackagesMissing, UpdatePackagesChanged, UpdateArchiveMissing, UpdateArchiveChecksum, UpdateArchiveRelease, UpdateTargetMissing:
	default:
		return ErrTransition
	}
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO run_events (run_id, event, attempt_id, occurred_at)
		SELECT a.run_id, COALESCE(NULLIF(?, 'missing'), CASE WHEN s.name = ? THEN 'attempt.core_package_missing'
			ELSE 'attempt.component_packages_missing' END), a.id, ?
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		WHERE a.id = ? AND a.status = 'running' AND s.name IN (?, ?, ?)`,
		issue, UpdateCore, time.Now().Unix(), attemptID, UpdateCore, UpdateThemes, UpdatePlugins))
}

// RunEvents returns a page of events for a run the actor can manage.
func (q *Queue) RunEvents(ctx context.Context, actorID, siteID, runID, before int64, limit int) ([]RunEvent, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return nil, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, "SELECT id FROM runs WHERE id = ? AND site_id = ?", runID, siteID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrForbidden
	}
	if err != nil {
		return nil, err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT e.id, e.event, e.occurred_at, COALESCE(s.name, ''), COALESCE(a.username, ''), COALESCE(e.request_number, 0), COALESCE(e.local_staging_http_status, 0), COALESCE(e.database_export_bytes, 0)
		FROM run_events e LEFT JOIN accounts a ON a.id = e.actor_id
		LEFT JOIN run_attempts attempt ON attempt.id = e.attempt_id AND attempt.run_id = e.run_id
		LEFT JOIN run_steps s ON s.run_id = attempt.run_id AND s.position = attempt.step
		WHERE e.run_id = ? AND (? = 0 OR e.id < ?) ORDER BY e.id DESC LIMIT ?`, id, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []RunEvent
	for rows.Next() {
		var item RunEvent
		var name, stage string
		var occurred int64
		if err := rows.Scan(&item.ID, &name, &occurred, &stage, &item.Actor, &item.RequestNumber, &item.LocalHTTPStatus, &item.DatabaseExportBytes); err != nil {
			return nil, err
		}
		item.Name = runEventLabels[name]
		if name == "run.approve" && stage == StagingHealth {
			item.Name = "Local staging approved"
		}
		if item.Name == "" {
			item.Name = "Maintenance event recorded"
		}
		item.Stage = inspectionStageLabels[stage]
		item.At = time.Unix(occurred, 0).UTC()
		events = append(events, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return events, tx.Commit()
}
