// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/wordpress"
	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

func (s *server) inspectionFileReport(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	run, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || run <= 0 || s.inspections == nil {
		http.NotFound(w, r)
		return
	}
	report, err := s.inspections.InspectionFileReport(r.Context(), actor.ID, site.ID, run)
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, workflow.ErrForbidden):
		http.NotFound(w, r)
	case err != nil:
		s.internalError(w, err)
	case len(report) == 0:
		http.NotFound(w, r)
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="production-comparison.json"`)
		if _, err := w.Write(report); err != nil {
			return
		}
	}
}

func (s *server) stagingInspection(w http.ResponseWriter, r *http.Request) {
	actor, site, ok := s.requireSiteManager(w, r)
	if !ok {
		return
	}
	if s.inspections == nil {
		http.Error(w, "Configure the Git execution broker first", http.StatusServiceUnavailable)
		return
	}
	var err error
	var reviewRun int64
	switch r.PostForm.Get("action") {
	case "start", "preflight", "visual", "malware", "staging-health", "public-staging-health", "production-health", "check-database-export", "prepare-database", "prepare-database-cutover":
		stage := workflow.StagingInspection
		switch r.PostForm.Get("action") {
		case "check-database-export":
			stage = workflow.CheckDatabaseExport
		case "prepare-database", "prepare-database-cutover":
			stage = workflow.RefreshDatabase
		case "preflight":
			stage = workflow.MaintenancePreflight
		case "staging-health":
			stage = workflow.StagingHealth
		case "public-staging-health":
			stage = workflow.PublicStagingHealth
		case "production-health":
			stage = workflow.ProductionHealth
		case "malware":
			stage = workflow.MalwareInspection
		case "visual":
			stage = workflow.VerifyUpdates
			if s.visual == nil {
				http.Error(w, "Configure Visual Regressor first", http.StatusServiceUnavailable)
				return
			}
		}
		if stage != workflow.VerifyUpdates && s.broker == nil {
			http.Error(w, "Configure the Git execution broker first", http.StatusServiceUnavailable)
			return
		}
		var config inventory.Configuration
		config, err = s.inventory.Configuration(r.Context(), actor.ID, site.ID)
		if err == nil {
			if config.Revision == 0 {
				err = workflow.ErrConfigurationChanged
			} else {
				steps := []workflow.Step{{Name: stage}}
				if stage == workflow.RefreshDatabase {
					steps = []workflow.Step{{Name: workflow.MaintenancePreflight}, {Name: stage}}
					if r.PostForm.Get("action") == "prepare-database-cutover" {
						steps[1].ApprovalRequired = true
						steps = append(steps, workflow.Step{Name: workflow.CutoverDatabase})
						if s.requireLocalApproval {
							if err := wordpress.RequireLocalStagingHealth(r.Context(), s.broker, site.ID, config.Workspace, config.LocalURL); err != nil {
								var missing workflow.MissingPreparation
								if errors.As(err, &missing) {
									http.Error(w, missing.Error(), http.StatusConflict)
								} else {
									http.Error(w, "Could not check local staging health registration", http.StatusBadGateway)
								}
								return
							}
							steps = append(steps, workflow.Step{Name: workflow.StagingHealth, ApprovalRequired: true})
						}
					}
				}
				_, err = s.inspections.Enqueue(r.Context(), actor.ID, workflow.Plan{
					SiteID: site.ID, Workspace: config.Workspace, ConfigurationRevision: config.Revision,
					Steps: steps,
				})
			}
		}
	case "prepare-sync", "prepare-and-scan", "prepare-core", "prepare-packages", "prepare-packages-scan", "prepare-review":
		if s.broker == nil {
			http.Error(w, "Configure the Git execution broker first", http.StatusServiceUnavailable)
			return
		}
		config, lookupErr := s.inventory.Configuration(r.Context(), actor.ID, site.ID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		if config.Revision == 0 {
			err = workflow.ErrConfigurationChanged
			break
		}
		steps, planErr := wordpress.PreparationPlan(r.Context(), s.broker, site.ID, config.Workspace, config.UpdatesPrefix, r.PostForm.Get("action"), wordpress.PreparationOptions{
			LocalURL: config.LocalURL, PublicStagingURL: config.PublicStagingURL,
			RequireLocalApproval: s.requireLocalApproval, RequireReviewVisual: s.reviewVisualRequired, VisualConfigured: s.visual != nil,
		})
		var missing workflow.MissingPreparation
		if errors.As(planErr, &missing) {
			http.Error(w, planErr.Error(), http.StatusConflict)
			return
		}
		if planErr != nil {
			http.Error(w, "Could not read WordPress preparation settings from the broker", http.StatusServiceUnavailable)
			return
		}
		_, err = s.inspections.Enqueue(r.Context(), actor.ID, workflow.Plan{
			SiteID: site.ID, Workspace: config.Workspace, ConfigurationRevision: config.Revision, Steps: steps,
			RequireReviewVisual: s.reviewVisualRequired && r.PostForm.Get("action") == "prepare-review",
		})
	case "queue-review-visual":
		reviewRunID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if parseErr != nil || reviewRunID <= 0 {
			err = workflow.ErrTransition
			break
		}
		if s.visual == nil || s.broker == nil {
			http.Error(w, "Configure Visual Regressor and the Git execution broker first", http.StatusServiceUnavailable)
			return
		}
		config, lookupErr := s.inventory.Configuration(r.Context(), actor.ID, site.ID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		if config.Revision == 0 {
			err = workflow.ErrConfigurationChanged
			break
		}
		_, err = s.inspections.Enqueue(r.Context(), actor.ID, workflow.Plan{
			SiteID: site.ID, Workspace: config.Workspace, ConfigurationRevision: config.Revision,
			ReviewVisualSource: reviewRunID, Steps: []workflow.Step{{Name: workflow.VerifyUpdates}},
		})
	case "approve-local-staging":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if s.broker == nil || parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		attemptID, workspace, url, lookupErr := s.inspections.LocalStagingApprovalInput(r.Context(), actor.ID, site.ID, runID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		probe, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		result, probeErr := s.broker.CheckHealth(probe, site.ID, workspace, "local", url)
		cancel()
		if errors.Is(probeErr, broker.ErrHealthURLMismatch) {
			http.Error(w, probeErr.Error(), http.StatusConflict)
			return
		}
		if probeErr != nil {
			http.Error(w, "Local staging availability could not be rechecked", http.StatusBadGateway)
			return
		}
		if !result.Configured || !result.Healthy || result.Status < http.StatusOK || result.Status >= http.StatusMultipleChoices {
			http.Error(w, "Local staging must return a successful HTTP response before approval", http.StatusConflict)
			return
		}
		err = s.inspections.ApproveLocalStaging(r.Context(), actor.ID, runID, attemptID, result.Status)
	case "approve-database-cutover":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if s.broker == nil || parseErr != nil || runID <= 0 || r.PostForm.Get("staging_quiesced") != "yes" {
			err = workflow.ErrTransition
			break
		}
		attemptID, workspace, key, lookupErr := s.inspections.DatabaseCutoverApprovalInput(r.Context(), actor.ID, site.ID, runID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		probe, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		state, checkErr := s.broker.CheckDatabaseCutover(probe, site.ID, workspace, key)
		cancel()
		if checkErr != nil {
			http.Error(w, "The broker could not verify the staging database cutover", http.StatusBadGateway)
			return
		}
		if state != "cutover_compatible" {
			reason := workflow.DatabaseCutoverBlocker(state)
			if reason == "" {
				reason = "The staging database did not pass the cutover checks"
			}
			http.Error(w, reason, http.StatusConflict)
			return
		}
		err = s.inspections.ApproveDatabaseCutover(r.Context(), actor.ID, runID, attemptID)
	case "approve-review":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if s.broker == nil || parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		var bundle workflow.StagingBundle
		var attemptID int64
		bundle, attemptID, err = s.inspections.ReviewApprovalInput(r.Context(), actor.ID, site.ID, runID)
		if err != nil {
			break
		}
		probe, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		verifyErr := s.broker.VerifyReviewArtifact(probe, site.ID, bundle.Workspace, bundle.Base, bundle.Commit, bundle.Key)
		cancel()
		if verifyErr != nil {
			http.Error(w, "The saved update bundle could not be verified", http.StatusConflict)
			return
		}
		err = s.inspections.ApproveVerified(r.Context(), actor.ID, runID, attemptID)
	case "reconcile-database", "close-unconfirmed-database":
		closeUnconfirmed := r.PostForm.Get("action") == "close-unconfirmed-database"
		if closeUnconfirmed && r.PostForm.Get("database_inspected") != "yes" {
			err = workflow.ErrTransition
			break
		}
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if s.broker == nil || parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		attemptID, stage, workspace, key, lookupErr := s.inspections.DatabaseReconciliationInput(r.Context(), actor.ID, site.ID, runID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		lookup := s.broker.DatabaseCandidateReceipt
		if stage == workflow.CutoverDatabase {
			lookup = s.broker.DatabaseCutoverReceipt
		}
		probe, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		confirmed, verifyErr := lookup(probe, site.ID, workspace, key)
		cancel()
		if closeUnconfirmed {
			if verifyErr != nil {
				http.Error(w, "The broker could not confirm that the database operation is idle. The run remains paused.", http.StatusConflict)
				return
			}
			if confirmed {
				http.Error(w, "A completed database receipt exists. Recheck the receipt to resolve this run.", http.StatusConflict)
				return
			}
			err = s.inspections.CloseUnconfirmedDatabase(r.Context(), actor.ID, site.ID, attemptID)
			break
		}
		if verifyErr != nil || !confirmed {
			http.Error(w, "The broker could not confirm a completed database operation. The run remains paused.", http.StatusConflict)
			return
		}
		err = s.inspections.RecordReconciledDatabase(r.Context(), actor.ID, site.ID, attemptID, stage)
	case "reconcile-review":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if s.broker == nil || parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		input, attemptID, lookupErr := s.inspections.ReviewReconciliationInput(r.Context(), actor.ID, site.ID, runID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		probe, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		confirmed, verifyErr := s.broker.ConfirmReviewBranch(probe, site.ID, input.Workspace, input.Commit,
			input.Branch, input.Production, input.Staging, input.Remote)
		cancel()
		if verifyErr != nil || !confirmed {
			http.Error(w, "The approved commit could not be confirmed on the review branch. The run remains paused.", http.StatusConflict)
			return
		}
		err = s.inspections.RecordReconciledReview(r.Context(), actor.ID, site.ID, attemptID, input.Branch, input.Commit)
	case "approve-production-rollback", "verify-production-rollback":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if s.broker == nil || parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		input, lookupErr := s.inspections.PublishedReviewInput(r.Context(), actor.ID, site.ID, runID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		approve := r.PostForm.Get("action") == "approve-production-rollback"
		if input.ProductionReleased == "" || !input.ProductionHandoff || input.RollbackVerified ||
			(approve && (input.RollbackApproved || r.PostForm.Get("confirm_code_rollback") != "yes")) ||
			(!approve && !input.RollbackApproved) {
			err = workflow.ErrTransition
			break
		}
		reviewRun = runID
		probe, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		verified, responseStatus, rollbackErr := s.checkProductionRollback(probe, site.ID, input, approve)
		if rollbackErr != nil {
			http.Error(w, rollbackErr.Error(), responseStatus)
			return
		}
		err = s.inspections.RecordProductionRollback(r.Context(), actor.ID, site.ID, runID,
			input.ProductionReleased, input.ProductionBase, verified)
	case "verify-staging-ref", "verify-staging-deployment", "approve-staging", "confirm-production-handoff", "refresh-production-request-link", "verify-production-release":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if s.broker == nil || parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		input, lookupErr := s.inspections.PublishedReviewInput(r.Context(), actor.ID, site.ID, runID)
		if lookupErr != nil {
			err = lookupErr
			break
		}
		reviewRun = runID
		if r.PostForm.Get("action") == "verify-staging-deployment" {
			probe, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			result, probeErr := s.broker.CheckHealth(probe, site.ID, input.Workspace, "public", input.PublicStagingURL)
			cancel()
			if errors.Is(probeErr, broker.ErrHealthURLMismatch) {
				http.Error(w, probeErr.Error(), http.StatusConflict)
				return
			}
			if probeErr != nil {
				http.Error(w, "The public staging deployment could not be checked", http.StatusBadGateway)
				return
			}
			if issue := revisionEndpointIssue(result, "public staging"); issue != "" {
				http.Error(w, issue, http.StatusConflict)
				return
			}
			err = s.inspections.RecordReviewDeployment(r.Context(), actor.ID, site.ID, runID, input.Commit, result.Status, result.Revision)
			break
		}
		probe, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		refreshRequestLink := r.PostForm.Get("action") == "refresh-production-request-link"
		if r.PostForm.Get("action") == "confirm-production-handoff" || refreshRequestLink {
			if !input.StagingApproved || (refreshRequestLink && !input.ProductionHandoff) {
				err = workflow.ErrTransition
				break
			}
			result, probeErr := s.broker.CheckHealth(probe, site.ID, input.Workspace, "public", input.PublicStagingURL)
			if errors.Is(probeErr, broker.ErrHealthURLMismatch) {
				http.Error(w, probeErr.Error(), http.StatusConflict)
				return
			}
			if probeErr != nil {
				http.Error(w, "The public staging deployment could not be checked", http.StatusBadGateway)
				return
			}
			if issue := revisionEndpointIssue(result, "public staging"); issue != "" {
				http.Error(w, issue, http.StatusConflict)
				return
			}
			if !result.Healthy || result.Revision != input.Commit {
				err = s.inspections.RecordReviewDeployment(r.Context(), actor.ID, site.ID, runID, input.Commit, result.Status, result.Revision)
				if err != nil {
					break
				}
				http.Error(w, "Public staging must still serve the approved commit before production handoff", http.StatusConflict)
				return
			}
			refs, probeErr := s.broker.ReadReviewBranchStatus(probe, site.ID, input.Workspace, input.Commit,
				input.Branch, input.Production, input.Staging, input.Remote)
			if probeErr != nil {
				http.Error(w, "The review, staging, and production branches could not be checked", http.StatusBadGateway)
				return
			}
			var refIssue string
			var blocker workflow.HandoffRefBlocker
			switch {
			case refs.StagingHead != input.Commit:
				err = s.inspections.RecordReviewStagingHead(r.Context(), actor.ID, site.ID, runID, input.Commit, refs.StagingHead)
				if err != nil {
					break
				}
				if refs.StagingHead == "" {
					refIssue = "The public staging branch is missing"
				} else {
					refIssue = "The public staging branch must point to the approved review commit"
				}
			case !refs.Confirmed:
				refIssue = "The review branch must still point to the approved commit"
				blocker = workflow.HandoffReviewRef
			case refs.ProductionHead == "":
				refIssue = "The production branch is missing"
				blocker = workflow.HandoffProductionAbsent
			case refs.ProductionHead != input.ProductionBase:
				refIssue = "The production branch has moved since preflight"
				blocker = workflow.HandoffProductionMoved
			}
			if err != nil {
				break
			}
			if refIssue != "" {
				if blocker != "" {
					err = s.inspections.RecordHandoffRefBlocker(r.Context(), actor.ID, site.ID, runID, input.Commit, result.Status, blocker)
					if err != nil {
						break
					}
				}
				http.Error(w, refIssue, http.StatusConflict)
				return
			}
			err = s.inspections.RecordProductionHandoff(r.Context(), actor.ID, site.ID, runID, input.Commit, input.Production,
				refs.ProductionHead, result.Revision, refs.Repository, result.Status, refreshRequestLink)
			if errors.Is(err, workflow.ErrRequestLinkUnavailable) {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			break
		}
		if r.PostForm.Get("action") == "verify-production-release" {
			if !input.ProductionHandoff {
				err = workflow.ErrTransition
				break
			}
			var responseStatus int
			responseStatus, err = s.verifyProductionRelease(probe, actor.ID, site.ID, runID, input)
			if responseStatus != 0 {
				http.Error(w, err.Error(), responseStatus)
				return
			}
			break
		}
		approvingStaging := r.PostForm.Get("action") == "approve-staging"
		var result broker.HealthResult
		if approvingStaging {
			var probeErr error
			result, probeErr = s.broker.CheckHealth(probe, site.ID, input.Workspace, "public", input.PublicStagingURL)
			if errors.Is(probeErr, broker.ErrHealthURLMismatch) {
				http.Error(w, probeErr.Error(), http.StatusConflict)
				return
			}
			if probeErr != nil {
				http.Error(w, "The public staging deployment could not be checked", http.StatusBadGateway)
				return
			}
			if issue := revisionEndpointIssue(result, "public staging"); issue != "" {
				http.Error(w, issue, http.StatusConflict)
				return
			}
			if !result.Healthy || result.Revision != input.Commit {
				err = s.inspections.RecordReviewDeployment(r.Context(), actor.ID, site.ID, runID, input.Commit, result.Status, result.Revision)
				if err != nil {
					break
				}
				http.Error(w, "Public staging must report the published review commit before approval", http.StatusConflict)
				return
			}
		}
		refs, verifyErr := s.broker.RemoteRefs(probe, site.ID, input.Workspace, input.Remote, input.Production, input.Staging, "", "")
		if verifyErr != nil || !refs.Configured || refs.Failed {
			http.Error(w, "The remote public staging branch could not be checked", http.StatusBadGateway)
			return
		}
		if approvingStaging {
			if refs.Staging != input.Commit {
				err = s.inspections.RecordReviewStagingHead(r.Context(), actor.ID, site.ID, runID, input.Commit, refs.Staging)
				if err != nil {
					break
				}
				http.Error(w, "Public staging must point to the published review commit before approval", http.StatusConflict)
				return
			}
			err = s.inspections.ApproveReviewStaging(r.Context(), actor.ID, site.ID, runID, input.Commit, refs.Staging, result.Revision, result.Status)
			break
		}
		err = s.inspections.RecordReviewStagingHead(r.Context(), actor.ID, site.ID, runID, input.Commit, refs.Staging)
	case "record-production-request":
		runID, parseRun := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		number, parseNumber := strconv.ParseInt(r.PostForm.Get("request_number"), 10, 64)
		if parseRun != nil || parseNumber != nil || runID <= 0 || number <= 0 {
			http.Error(w, "Enter a positive request number", http.StatusBadRequest)
			return
		}
		reviewRun = runID
		err = s.inspections.RecordProductionRequestNumber(r.Context(), actor.ID, site.ID, runID, number)
	case "generate-completion-report", "generate-audit-report":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		path := detailPath("sites", site.ID) + "/reports/"
		if r.PostForm.Get("action") == "generate-audit-report" {
			err = s.inspections.GenerateAuditReport(r.Context(), actor.ID, site.ID, runID)
			path += "audit/"
		} else {
			err = s.inspections.GenerateCompletionReport(r.Context(), actor.ID, site.ID, runID)
		}
		if err == nil {
			http.Redirect(w, r, path+strconv.FormatInt(runID, 10), http.StatusSeeOther)
			return
		}
	case "abandon-visual-booking":
		runID, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if parseErr != nil || runID <= 0 {
			err = workflow.ErrTransition
			break
		}
		err = s.inspections.AbandonVisualBooking(r.Context(), actor.ID, site.ID, runID)
	case "pause", "resume", "cancel":
		var run *workflow.InspectionRun
		run, err = s.inspections.LatestInspection(r.Context(), actor.ID, site.ID)
		id, parseErr := strconv.ParseInt(r.PostForm.Get("run"), 10, 64)
		if err == nil {
			if run == nil || parseErr != nil || run.ID != id {
				err = workflow.ErrTransition
			} else if r.PostForm.Get("action") == "resume" && run.VisualPollingResumable && s.visual == nil {
				http.Error(w, "Configure Visual Regressor first", http.StatusServiceUnavailable)
				return
			} else {
				err = s.inspections.Transition(r.Context(), actor.ID, run.ID, workflow.Control(r.PostForm.Get("action")))
			}
		}
	default:
		http.Error(w, "Invalid staging inspection action", http.StatusBadRequest)
		return
	}
	switch {
	case err == nil:
		path := detailPath("sites", site.ID) + "#staging-inspection"
		if reviewRun != 0 {
			path = detailPath("sites", site.ID) + "?before_check=" + strconv.FormatInt(reviewRun+1, 10) +
				"#inspection-run-" + strconv.FormatInt(reviewRun, 10)
		}
		http.Redirect(w, r, path, http.StatusSeeOther)
	case errors.Is(err, workflow.ErrBusy), errors.Is(err, workflow.ErrTransition), errors.Is(err, workflow.ErrSiteUnavailable), errors.Is(err, workflow.ErrConfigurationChanged):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, inventory.ErrForbidden), errors.Is(err, workflow.ErrForbidden):
		http.NotFound(w, r)
	default:
		s.internalError(w, err)
	}
}

func (s *server) verifyProductionRelease(ctx context.Context, actorID, siteID, runID int64, input workflow.ReviewInput) (int, error) {
	refs, err := s.broker.CheckReviewProduction(ctx, siteID, input.Workspace, input.ProductionBase, input.Commit,
		input.Branch, input.Production, input.Staging, input.Remote)
	if err != nil {
		return http.StatusBadGateway, errors.New("The production Git branch could not be checked")
	}
	if !refs.ProductionVerified || refs.ProductionHead == "" {
		if err := s.inspections.RecordProductionGitBlocker(ctx, actorID, siteID, runID, input.Commit, input.ProductionBase, refs.ProductionIssue); err != nil {
			return 0, err
		}
		message := "The production commit could not be verified"
		switch refs.ProductionIssue {
		case "production_not_promoted":
			message = "The production branch has not moved from the confirmed pull request target"
		case "ancestry_unverified":
			message = "Could not prove that production contains the previous production commit and the approved review commit. Check that the broker checkout has both histories."
		case "tree_unverified":
			message = "Could not compare the managed WordPress files in production with the reviewed commit"
		case "managed_files_differ":
			message = "The production commit changes managed WordPress files relative to the reviewed commit"
		}
		return http.StatusConflict, errors.New(message)
	}
	result, err := s.broker.CheckHealth(ctx, siteID, input.Workspace, "production", input.ProductionURL)
	if errors.Is(err, broker.ErrHealthURLMismatch) {
		return http.StatusConflict, err
	}
	if err != nil {
		return http.StatusBadGateway, errors.New("The production HTTPS deployment could not be checked")
	}
	if issue := revisionEndpointIssue(result, "production"); issue != "" {
		return http.StatusConflict, errors.New(issue)
	}
	observation := workflow.ProductionObservation{Expected: refs.ProductionHead, Reported: result.Revision, HTTPStatus: result.Status}
	if !result.Healthy || result.Revision != refs.ProductionHead {
		if err := s.inspections.RecordBlockedProductionCheck(ctx, actorID, siteID, runID, input.Commit, input.ProductionBase,
			observation); err != nil {
			return 0, err
		}
		return http.StatusConflict, errors.New("Production must return a successful response reporting the verified production branch commit")
	}
	current, err := s.broker.RemoteRefs(ctx, siteID, input.Workspace, input.Remote, input.Production, input.Staging, "", "")
	if err != nil || !current.Configured || current.Failed {
		return http.StatusBadGateway, errors.New("The production Git branch could not be rechecked after the HTTPS probe")
	}
	if current.Production != refs.ProductionHead {
		observation.BranchAfter = &current.Production
		if err := s.inspections.RecordBlockedProductionCheck(ctx, actorID, siteID, runID, input.Commit, input.ProductionBase, observation); err != nil {
			return 0, err
		}
		return http.StatusConflict, errors.New("The production branch changed during verification. Check the release again.")
	}
	return 0, s.inspections.RecordProductionVerification(ctx, actorID, siteID, runID, input.Commit, input.ProductionBase,
		refs.ProductionHead, result.Revision, result.Status, s.autoCompletionReports)
}

func (s *server) checkProductionRollback(ctx context.Context, siteID int64, input workflow.ReviewInput, approve bool) (string, int, error) {
	expected := input.ProductionReleased
	if !approve {
		refs, err := s.broker.CheckReviewRollback(ctx, siteID, input.Workspace, input.ProductionReleased,
			input.ProductionBase, input.Branch, input.Production, input.Staging, input.Remote)
		if err != nil {
			return "", http.StatusBadGateway, errors.New("The production rollback commit could not be checked")
		}
		if !refs.ProductionVerified || refs.ProductionHead == "" {
			return "", http.StatusConflict, errors.New("The production branch must contain the released commit and restore the previous managed WordPress files without changing other tracked files. Ensure the broker checkout has the relevant history.")
		}
		expected = refs.ProductionHead
		result, err := s.broker.CheckHealth(ctx, siteID, input.Workspace, "production", input.ProductionURL)
		if errors.Is(err, broker.ErrHealthURLMismatch) {
			return "", http.StatusConflict, err
		}
		if err != nil {
			return "", http.StatusBadGateway, errors.New("The production HTTPS deployment could not be checked")
		}
		if issue := revisionEndpointIssue(result, "production"); issue != "" {
			return "", http.StatusConflict, errors.New(issue)
		}
		if !result.Healthy || result.Revision != expected {
			return "", http.StatusConflict, errors.New("Production must report the verified rollback commit in a successful HTTPS response")
		}
	}
	current, err := s.broker.RemoteRefs(ctx, siteID, input.Workspace, input.Remote, input.Production, input.Staging, "", "")
	if err != nil || !current.Configured || current.Failed {
		return "", http.StatusBadGateway, errors.New("The current production Git branch could not be checked")
	}
	if current.Production != expected {
		return "", http.StatusConflict, errors.New("The production branch no longer points to the expected commit")
	}
	if approve {
		return "", 0, nil
	}
	return expected, 0, nil
}

func revisionEndpointIssue(result broker.HealthResult, environment string) string {
	if !result.Configured {
		return "Register an HTTPS health endpoint matching the saved " + environment + " URL"
	}
	if !result.ReportsRevision {
		return "Enable revision reporting for the registered " + environment + " HTTPS endpoint"
	}
	return ""
}
