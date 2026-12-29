// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ReviewInput identifies the approved artifact and preflight branch choices.
type ReviewInput struct {
	StagingBundle
	Branch, Production, Staging, Remote string
	PublicStagingURL, ProductionURL     string
	ProductionBase, ProductionReleased  string
	RollbackApproved, RollbackVerified  bool
	StagingApproved                     bool
	ProductionHandoff                   bool
	Changed                             int
	Published                           bool
}

// ReviewPublicationInput revalidates the exact assembly approval and preceding successful scan.
func (q *Queue) ReviewPublicationInput(ctx context.Context, attemptID int64) (ReviewInput, error) {
	var input ReviewInput
	// Older saved scans verified the prepared chain before commit IDs were recorded.
	err := q.db.QueryRowContext(ctx, `
		SELECT r.workspace, b.staging_base, b.prepared_commit, b.artifact_key, b.changed_paths,
			i.updates_branch, i.production_ref, i.staging_ref, c.git_remote, p.run_id IS NOT NULL
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN runs r ON r.id = a.run_id
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		JOIN assembled_updates b ON b.run_id = r.id
		JOIN run_steps assembly ON assembly.run_id = r.id AND assembly.position = a.step - 1
			AND assembly.name = ? AND assembly.approval_required = 1
		JOIN run_attempts assembled ON assembled.run_id = r.id AND assembled.step = assembly.position AND assembled.status = 'succeeded'
		JOIN run_steps scan ON scan.run_id = r.id AND scan.position = a.step - 2 AND scan.name = ?
		JOIN run_attempts scanned ON scanned.run_id = r.id AND scanned.step = scan.position AND scanned.status = 'succeeded'
		JOIN malware_checks m ON m.attempt_id = scanned.id AND m.passed = 1 AND json_extract(m.summary, '$.PreparedUpdates') = 1
		JOIN run_attempts pre ON pre.run_id = r.id AND pre.step = 0 AND pre.status = 'succeeded'
		JOIN staging_inspections i ON i.attempt_id = pre.id AND i.staging_head = b.staging_base
		LEFT JOIN review_publications p ON p.run_id = r.id
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?
		AND (b.changed_paths = 0 OR json_type(m.summary, '$.PreparedCommit') IS NULL
			OR json_extract(m.summary, '$.PreparedCommit') = b.prepared_commit)
		AND NOT EXISTS (
			SELECT 1 FROM run_steps baseline
			WHERE baseline.run_id = r.id AND baseline.name = ? AND NOT EXISTS (
				SELECT 1 FROM run_attempts checked JOIN malware_checks result ON result.attempt_id = checked.id
				WHERE checked.run_id = r.id AND checked.step = baseline.position AND checked.status = 'succeeded'
					AND result.passed = 1 AND json_extract(result.summary, '$.PreparedStaging') = 1))
		AND EXISTS (SELECT 1 FROM run_events e
			WHERE e.run_id = r.id AND e.attempt_id = assembled.id AND e.event = 'run.approve')`,
		AssembleUpdates, PostUpdateScan, attemptID, PublishReview, PreUpdateScan).
		Scan(&input.Workspace, &input.Base, &input.Commit, &input.Key, &input.Changed,
			&input.Branch, &input.Production, &input.Staging, &input.Remote, &input.Published)
	return input, err
}

// SaveReviewPublication persists the verified remote receipt.
func (q *Queue) SaveReviewPublication(ctx context.Context, attemptID int64, branch, commit string) error {
	return requireAttemptUpdate(q.db.ExecContext(ctx, `
		INSERT INTO review_publications (run_id, branch, commit_hash)
		SELECT a.run_id, ?, b.prepared_commit
		FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN assembled_updates b ON b.run_id = a.run_id AND b.prepared_commit = ?
		WHERE a.id = ? AND a.status = 'running' AND s.name = ?`, branch, commit, attemptID, PublishReview))
}

// ReviewApprovalInput resolves a paused site's exact successful assembly attempt for revalidation.
func (q *Queue) ReviewApprovalInput(ctx context.Context, actorID, siteID, runID int64) (StagingBundle, int64, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return StagingBundle{}, 0, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return StagingBundle{}, 0, err
	}
	var bundle StagingBundle
	var attempt int64
	err = tx.QueryRowContext(ctx, `
		SELECT r.workspace, b.staging_base, b.prepared_commit, b.artifact_key, a.id
		FROM runs r JOIN assembled_updates b ON b.run_id = r.id
		JOIN run_steps s ON s.run_id = r.id AND s.position = r.current_step AND s.name = ? AND s.approval_required = 1
		JOIN run_steps next ON next.run_id = r.id AND next.position = s.position + 1 AND next.name = ?
		JOIN run_attempts a ON a.run_id = r.id AND a.step = s.position AND a.status = 'succeeded'
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'paused' AND r.pause_reason = 'approval'
		ORDER BY a.id DESC LIMIT 1`, AssembleUpdates, PublishReview, runID, siteID).
		Scan(&bundle.Workspace, &bundle.Base, &bundle.Commit, &bundle.Key, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return StagingBundle{}, 0, ErrTransition
	}
	if err != nil {
		return StagingBundle{}, 0, err
	}
	return bundle, attempt, tx.Commit()
}

func (q *Queue) recoverReviewPublications(ctx context.Context) error {
	rows, err := q.db.QueryContext(ctx, `
		SELECT a.id FROM run_attempts a JOIN run_steps s ON s.run_id = a.run_id AND s.position = a.step
		JOIN assembled_updates b ON b.run_id = a.run_id
		LEFT JOIN review_publications p ON p.run_id = a.run_id AND p.commit_hash = b.prepared_commit
		WHERE a.status = 'unknown' AND s.name = ? AND p.run_id IS NOT NULL
		ORDER BY a.id`, PublishReview)
	if err != nil {
		return err
	}
	defer rows.Close()
	var confirmed []int64
	for rows.Next() {
		var attempt int64
		if err := rows.Scan(&attempt); err != nil {
			return err
		}
		confirmed = append(confirmed, attempt)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, attempt := range confirmed {
		if err := q.Resolve(ctx, attempt, Succeeded); err != nil {
			return err
		}
	}
	return nil
}

// ReviewReconciliationInput reads the expected remote ref for an authorized uncertain publication.
func (q *Queue) ReviewReconciliationInput(ctx context.Context, actorID, siteID, runID int64) (ReviewInput, int64, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ReviewInput{}, 0, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return ReviewInput{}, 0, err
	}
	var input ReviewInput
	var attempt int64
	err = tx.QueryRowContext(ctx, `
		SELECT r.workspace, b.prepared_commit, i.updates_branch, i.production_ref, i.staging_ref, c.git_remote, a.id
		FROM runs r JOIN assembled_updates b ON b.run_id = r.id AND b.changed_paths > 0
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		JOIN run_steps s ON s.run_id = r.id AND s.position = r.current_step AND s.name = ?
		JOIN run_attempts a ON a.run_id = r.id AND a.step = s.position AND a.status = 'unknown'
		JOIN run_attempts pre ON pre.run_id = r.id AND pre.step = 0 AND pre.status = 'succeeded'
		JOIN staging_inspections i ON i.attempt_id = pre.id AND i.staging_head = b.staging_base
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'paused' AND r.pause_reason = 'reconciliation'`, PublishReview, runID, siteID).
		Scan(&input.Workspace, &input.Commit, &input.Branch, &input.Production, &input.Staging, &input.Remote, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewInput{}, 0, ErrTransition
	}
	if err != nil {
		return ReviewInput{}, 0, err
	}
	return input, attempt, tx.Commit()
}

// RecordReconciledReview saves an observed receipt before resolving the uncertain attempt.
func (q *Queue) RecordReconciledReview(ctx context.Context, actorID, siteID, attemptID int64, branch, commit string) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO review_publications (run_id, branch, commit_hash)
		SELECT r.id, ?, b.prepared_commit
		FROM run_attempts a JOIN runs r ON r.id = a.run_id AND r.current_step = a.step
		JOIN run_steps s ON s.run_id = r.id AND s.position = a.step AND s.name = ?
		JOIN assembled_updates b ON b.run_id = r.id AND b.prepared_commit = ?
		WHERE a.id = ? AND r.site_id = ? AND a.status = 'unknown'
			AND r.status = 'paused' AND r.pause_reason = 'reconciliation'
		ON CONFLICT(run_id) DO UPDATE SET branch = excluded.branch
		WHERE branch = excluded.branch AND commit_hash = excluded.commit_hash`,
		branch, PublishReview, commit, attemptID, siteID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, attempt_id, occurred_at)
		SELECT a.run_id, ?, 'review.publication_reconciled', a.id, ?
		FROM run_attempts a WHERE a.id = ? AND NOT EXISTS (
			SELECT 1 FROM run_events e WHERE e.run_id = a.run_id AND e.attempt_id = a.id
				AND e.event = 'review.publication_reconciled')`, actorID, time.Now().Unix(), attemptID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return q.Resolve(ctx, attemptID, Succeeded)
}

// PublishedReviewInput returns the saved commit and remote branch choices for a completed review run.
func (q *Queue) PublishedReviewInput(ctx context.Context, actorID, siteID, runID int64) (ReviewInput, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ReviewInput{}, err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return ReviewInput{}, err
	}
	var input ReviewInput
	err = tx.QueryRowContext(ctx, `
		SELECT r.workspace, p.commit_hash, p.branch, i.production_ref, i.staging_ref, c.git_remote, c.public_staging_url, c.live_url, i.production_head,
			COALESCE(v.production_commit, ''), rb.run_id IS NOT NULL, rb.verified_commit IS NOT NULL,
			EXISTS (SELECT 1 FROM review_staging_approvals approved WHERE approved.run_id = r.id AND approved.commit_hash = p.commit_hash),
			EXISTS (SELECT 1 FROM review_production_handoffs handoff WHERE handoff.run_id = r.id AND handoff.target_head = i.production_head AND handoff.target_branch = i.production_ref)
		FROM runs r JOIN review_publications p ON p.run_id = r.id
		JOIN site_configurations c ON c.site_id = r.site_id AND c.revision = r.configuration_revision
		JOIN run_attempts pre ON pre.run_id = r.id AND pre.step = 0 AND pre.status = 'succeeded'
		JOIN staging_inspections i ON i.attempt_id = pre.id
		LEFT JOIN review_production_verifications v ON v.run_id = r.id
		LEFT JOIN production_code_rollbacks rb ON rb.run_id = v.run_id
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'completed'`, runID, siteID).
		Scan(&input.Workspace, &input.Commit, &input.Branch, &input.Production, &input.Staging, &input.Remote, &input.PublicStagingURL, &input.ProductionURL, &input.ProductionBase, &input.ProductionReleased, &input.RollbackApproved, &input.RollbackVerified, &input.StagingApproved, &input.ProductionHandoff)
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewInput{}, ErrTransition
	}
	if err != nil {
		return ReviewInput{}, err
	}
	return input, tx.Commit()
}

// RecordReviewStagingHead saves the last observed public staging ref for the published review.
func (q *Queue) RecordReviewStagingHead(ctx context.Context, actorID, siteID, runID int64, commit, head string) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	now := time.Now().Unix()
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		UPDATE review_publications SET staging_checked_at = ?, staging_checked_head = ?
		WHERE run_id = ? AND commit_hash = ? AND EXISTS (
			SELECT 1 FROM runs r WHERE r.id = review_publications.run_id AND r.site_id = ? AND r.status = 'completed')`,
		now, head, runID, commit, siteID)); err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, "review.staging_git_observed", now); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordReviewDeployment saves the latest HTTPS response observed for the published review.
func (q *Queue) RecordReviewDeployment(ctx context.Context, actorID, siteID, runID int64, commit string, status int, revision string) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	now := time.Now().Unix()
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		UPDATE review_publications SET deployment_checked_at = ?, deployment_http_status = ?, deployment_revision = ?
		WHERE run_id = ? AND commit_hash = ? AND EXISTS (
			SELECT 1 FROM runs r WHERE r.id = review_publications.run_id AND r.site_id = ? AND r.status = 'completed')`,
		now, status, revision, runID, commit, siteID)); err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, "review.staging_deployment_observed", now); err != nil {
		return err
	}
	return tx.Commit()
}

// ApproveReviewStaging records an operator's approval of a freshly observed review revision.
func (q *Queue) ApproveReviewStaging(ctx context.Context, actorID, siteID, runID int64, commit, stagingHead, deployedRevision string, status int) error {
	if commit == "" || stagingHead != commit || deployedRevision != commit || status < http.StatusOK || status >= http.StatusMultipleChoices {
		return ErrTransition
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	now := time.Now().Unix()
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO review_staging_approvals (run_id, commit_hash, actor_id, approved_at, deployment_http_status)
		SELECT p.run_id, p.commit_hash, ?, ?, ?
		FROM review_publications p JOIN runs r ON r.id = p.run_id
		WHERE p.run_id = ? AND p.commit_hash = ? AND r.site_id = ? AND r.status = 'completed'
		AND COALESCE((
			SELECT check_run.status = 'completed' AND COALESCE(check_result.outcome = 'succeeded'
				AND json_extract(CASE WHEN json_valid(check_result.summary) THEN check_result.summary ELSE '{}' END, '$.verdict') = 'pass', 0)
			FROM review_visual_checks linked JOIN runs check_run ON check_run.id = linked.check_run_id
			LEFT JOIN visual_checks check_result ON check_result.run_id = check_run.id
			WHERE linked.review_run_id = r.id AND linked.reviewed_commit = p.commit_hash
			ORDER BY linked.check_run_id DESC LIMIT 1), r.review_visual_required = 0)
		ON CONFLICT(run_id) DO NOTHING`, actorID, now, status, runID, commit, siteID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE review_publications SET staging_checked_at = ?, staging_checked_head = ?,
			deployment_checked_at = ?, deployment_http_status = ?, deployment_revision = ?
		WHERE run_id = ?`, now, stagingHead, now, status, deployedRevision, runID); err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, "review.staging_approved", now); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrRequestLinkUnavailable indicates the verified repository has no supported request link.
var ErrRequestLinkUnavailable = errors.New("This Git host has no supported request link. Use the saved branches to open the request manually.")

// HandoffRefBlocker identifies a Git ref that prevented production handoff.
type HandoffRefBlocker string

const (
	HandoffReviewRef        HandoffRefBlocker = "review.handoff_review_ref"
	HandoffProductionAbsent HandoffRefBlocker = "review.handoff_production_absent"
	HandoffProductionMoved  HandoffRefBlocker = "review.handoff_production_moved"
)

// RecordHandoffRefBlocker records a known branch mismatch for the approved review.
func (q *Queue) RecordHandoffRefBlocker(ctx context.Context, actorID, siteID, runID int64, commit string, status int, blocker HandoffRefBlocker) error {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return ErrTransition
	}
	switch blocker {
	case HandoffReviewRef, HandoffProductionAbsent, HandoffProductionMoved:
	default:
		return ErrTransition
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	now := time.Now().Unix()
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, occurred_at)
		SELECT r.id, ?, ?, ? FROM runs r JOIN review_staging_approvals approved ON approved.run_id = r.id
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'completed' AND approved.commit_hash = ?`,
		actorID, blocker, now, runID, siteID, commit)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE review_publications SET staging_checked_at = ?, staging_checked_head = ?,
			deployment_checked_at = ?, deployment_http_status = ?, deployment_revision = ?
		WHERE run_id = ? AND commit_hash = ?`, now, commit, now, status, commit, runID, commit); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordProductionHandoff saves the observed production target or fills in a missing repository link.
func (q *Queue) RecordProductionHandoff(ctx context.Context, actorID, siteID, runID int64, commit, target, targetHead, stagingRevision, repository string, status int, refresh bool) error {
	if commit == "" || stagingRevision != commit || status < http.StatusOK || status >= http.StatusMultipleChoices {
		return ErrTransition
	}
	requestRepository := reviewRequestRepository(repository)
	if refresh && requestRepository == "" {
		return ErrRequestLinkUnavailable
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	now := time.Now().Unix()
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO review_production_handoffs (run_id, target_branch, target_head, actor_id, confirmed_at, request_repository)
		SELECT p.run_id, i.production_ref, i.production_head, ?, ?, ?
		FROM review_publications p JOIN runs r ON r.id = p.run_id
		JOIN review_staging_approvals approved ON approved.run_id = r.id AND approved.commit_hash = p.commit_hash
		JOIN run_attempts pre ON pre.run_id = r.id AND pre.step = 0 AND pre.status = 'succeeded'
		JOIN staging_inspections i ON i.attempt_id = pre.id
		WHERE p.run_id = ? AND r.site_id = ? AND r.status = 'completed' AND p.commit_hash = ?
			AND i.production_ref = ? AND i.production_head = ? AND i.production_head <> ''
			AND (NOT ? OR EXISTS (SELECT 1 FROM review_production_handoffs saved WHERE saved.run_id = p.run_id))
		ON CONFLICT(run_id) DO UPDATE SET request_repository = excluded.request_repository
		WHERE ? AND review_production_handoffs.request_repository = ''
			AND review_production_handoffs.target_branch = excluded.target_branch
			AND review_production_handoffs.target_head = excluded.target_head
			AND NOT EXISTS (SELECT 1 FROM review_production_verifications verified
				WHERE verified.run_id = excluded.run_id)`, actorID, now, requestRepository, runID, siteID, commit, target, targetHead, refresh, refresh)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE review_publications SET staging_checked_at = ?, staging_checked_head = ?,
			deployment_checked_at = ?, deployment_http_status = ?, deployment_revision = ?
		WHERE run_id = ?`, now, commit, now, status, stagingRevision, runID); err != nil {
		return err
	}
	action := "review.production_handoff"
	if refresh {
		action = "review.request_link_refreshed"
	}
	if err := event(ctx, tx, runID, actorID, 0, action, now); err != nil {
		return err
	}
	return tx.Commit()
}

var twoPartRepositoryPattern = regexp.MustCompile(`^/[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`)
var gitlabRepositoryPattern = regexp.MustCompile(`^(/[A-Za-z0-9_][A-Za-z0-9_.-]*){2,}$`)

func reviewRequestRepository(repository string) string {
	u, err := url.Parse(repository)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	project := strings.TrimSuffix(u.Path, ".git")
	if strings.HasSuffix(project, "/.") || strings.HasSuffix(project, "/..") {
		return ""
	}
	if ((u.Host == "github.com" || u.Host == "bitbucket.org") && twoPartRepositoryPattern.MatchString(project)) ||
		(u.Host == "gitlab.com" && gitlabRepositoryPattern.MatchString(project)) {
		return "https://" + u.Host + project
	}
	return ""
}

// RecordProductionGitBlocker saves a known Git check result for a confirmed production handoff.
func (q *Queue) RecordProductionGitBlocker(ctx context.Context, actorID, siteID, runID int64, approvedCommit, targetBase, issue string) error {
	var eventName string
	switch issue {
	case "production_not_promoted":
		eventName = "review.production_not_promoted"
	case "ancestry_unverified":
		eventName = "review.production_ancestry_unverified"
	case "tree_unverified":
		eventName = "review.production_tree_unverified"
	case "managed_files_differ":
		eventName = "review.production_managed_files_differ"
	default:
		return nil
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, occurred_at)
		SELECT r.id, ?, ?, ? FROM runs r
		JOIN review_production_handoffs handoff ON handoff.run_id = r.id
		JOIN review_staging_approvals approved ON approved.run_id = r.id
		WHERE r.id = ? AND r.site_id = ? AND r.status = 'completed'
			AND handoff.target_head = ? AND approved.commit_hash = ?`,
		actorID, eventName, time.Now().Unix(), runID, siteID, targetBase, approvedCommit)); err != nil {
		return err
	}
	return tx.Commit()
}

// ProductionObservation is the last deployment observation that blocked production verification.
type ProductionObservation struct {
	Expected, Reported string
	HTTPStatus         int
	BranchAfter        *string `json:",omitempty"`
	At                 time.Time
}

// BranchMissing reports whether the production ref disappeared during verification.
func (o ProductionObservation) BranchMissing() bool {
	return o.BranchAfter != nil && *o.BranchAfter == ""
}

var productionObservationRevision = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

// RecordBlockedProductionCheck saves a production observation without recording deployment success.
func (q *Queue) RecordBlockedProductionCheck(ctx context.Context, actorID, siteID, runID int64, approvedCommit, targetBase string, observation ProductionObservation) error {
	if !productionObservationRevision.MatchString(observation.Expected) || observation.Expected == targetBase ||
		(observation.Reported != "" && !productionObservationRevision.MatchString(observation.Reported)) ||
		(observation.HTTPStatus != 0 && (observation.HTTPStatus < 100 || observation.HTTPStatus > 599)) {
		return ErrTransition
	}
	eventName := "review.production_deployment_blocked"
	matched := observation.HTTPStatus >= http.StatusOK && observation.HTTPStatus < http.StatusMultipleChoices &&
		observation.Reported == observation.Expected
	if observation.BranchAfter != nil {
		after := *observation.BranchAfter
		if !matched || after == observation.Expected || (after != "" && !productionObservationRevision.MatchString(after)) {
			return ErrTransition
		}
		eventName = "review.production_ref_changed"
	} else if matched {
		return ErrTransition
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	now := time.Now().UTC()
	observation.At = now
	payload, err := json.Marshal(observation)
	if err != nil {
		return err
	}
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		UPDATE review_production_handoffs SET blocked_observation = ?
		WHERE run_id = ? AND target_head = ? AND EXISTS (
			SELECT 1 FROM runs r JOIN review_staging_approvals a ON a.run_id = r.id
			WHERE r.id = review_production_handoffs.run_id AND r.site_id = ? AND r.status = 'completed' AND a.commit_hash = ?)`,
		string(payload), runID, targetBase, siteID, approvedCommit)); err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, eventName, now.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordProductionVerification records the deployed production commit observed after the handoff.
func (q *Queue) RecordProductionVerification(ctx context.Context, actorID, siteID, runID int64, approvedCommit, targetBase, productionHead, deployedRevision string, status int, autoReport bool) error {
	if productionHead == "" || productionHead == targetBase || deployedRevision != productionHead ||
		status < http.StatusOK || status >= http.StatusMultipleChoices {
		return ErrTransition
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	now := time.Now().Unix()
	if err := requireAttemptUpdate(tx.ExecContext(ctx, `
		INSERT INTO review_production_verifications (run_id, production_commit, actor_id, verified_at, report_pending, production_http_status)
		SELECT h.run_id, ?, ?, ?, ?, ?
		FROM review_production_handoffs h JOIN review_staging_approvals a ON a.run_id = h.run_id
		JOIN runs r ON r.id = h.run_id
		WHERE h.run_id = ? AND h.target_head = ? AND a.commit_hash = ?
			AND r.site_id = ? AND r.status = 'completed'
		ON CONFLICT(run_id) DO NOTHING`, productionHead, actorID, now, autoReport, status, runID, targetBase, approvedCommit, siteID)); err != nil {
		return err
	}
	if err := event(ctx, tx, runID, actorID, 0, "review.production_verified", now); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordProductionRequestNumber saves an operator-provided request number for a confirmed handoff.
func (q *Queue) RecordProductionRequestNumber(ctx context.Context, actorID, siteID, runID, number int64) error {
	if number <= 0 {
		return ErrTransition
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorize(ctx, tx, actorID, siteID); err != nil {
		return err
	}
	var previous sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT h.request_number FROM review_production_handoffs h JOIN runs r ON r.id = h.run_id
		WHERE h.run_id = ? AND r.site_id = ? AND r.status = 'completed'`, runID, siteID).Scan(&previous)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	if previous.Valid && previous.Int64 == number {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE review_production_handoffs SET request_number = ? WHERE run_id = ?", number, runID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO run_events (run_id, actor_id, event, occurred_at, request_number)
		VALUES (?, ?, 'review.production_request_recorded', ?, ?)`, runID, actorID, time.Now().Unix(), number); err != nil {
		return err
	}
	return tx.Commit()
}
