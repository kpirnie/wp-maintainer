// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/resources"
)

// StageExecutor executes one approved stage and classifies its outcome.
// Implementations must stop or return Unknown when the context is cancelled.
type StageExecutor struct {
	Demand          resources.Demand
	Execute         func(context.Context, Attempt) Outcome
	DatabaseReceipt databaseReceiptLookup
}

// Dispatcher runs configured stages from the queue while capacity is available.
type Dispatcher struct {
	queue   *Queue
	limits  *resources.Service
	monitor *resources.Monitor
	stages  map[string]StageExecutor
	demand  map[string]resources.Demand
}

// NewDispatcher verifies the available stage executors before accepting work.
func NewDispatcher(queue *Queue, limits *resources.Service, monitor *resources.Monitor, stages map[string]StageExecutor) (*Dispatcher, error) {
	if queue == nil || limits == nil || monitor == nil || len(stages) == 0 {
		return nil, errors.New("a dispatcher requires a queue, resource monitor, and stage executors")
	}
	d := &Dispatcher{
		queue: queue, limits: limits, monitor: monitor,
		stages: make(map[string]StageExecutor, len(stages)), demand: make(map[string]resources.Demand, len(stages)),
	}
	for name, executor := range stages {
		if !knownStage(name) || executor.Execute == nil ||
			executor.Demand.MemoryMiB > 4000000 || executor.Demand.DiskMiB > 400000000 {
			return nil, fmt.Errorf("invalid executor for maintenance stage %q", name)
		}
		d.stages[name] = executor
		d.demand[name] = executor.Demand
	}
	return d, nil
}

func knownStage(name string) bool {
	if name == StagingInspection || name == MalwareInspection || name == CheckDatabaseExport {
		return true
	}
	for _, stage := range stageOrder {
		if stage == name {
			return true
		}
	}
	return false
}

// Run takes exclusive ownership of dispatcher recovery within the application's private state directory.
func (d *Dispatcher) Run(ctx context.Context, stateDir string) error {
	lock, err := lockDispatcher(stateDir)
	if err != nil {
		return err
	}
	defer lock.Close()

	if err := d.queue.Recover(ctx); err != nil {
		return fmt.Errorf("recover maintenance queue: %w", err)
	}

	if _, ok := d.stages[StagingInspection]; ok {
		if err := d.queue.recoverInspections(ctx); err != nil {
			return err
		}
	}
	if _, ok := d.stages[VerifyUpdates]; ok {
		if err := d.queue.recoverVisualChecks(ctx); err != nil {
			return fmt.Errorf("recover Visual Regressor checks: %w", err)
		}
	}
	if _, ok := d.stages[StagingHealth]; ok {
		if err := d.queue.recoverHealthChecks(ctx); err != nil {
			return fmt.Errorf("recover HTTP health checks: %w", err)
		}
	}
	if _, ok := d.stages[MalwareInspection]; ok {
		if err := d.queue.recoverMalwareChecks(ctx); err != nil {
			return fmt.Errorf("recover malware checks: %w", err)
		}
	}
	if _, ok := d.stages[CheckDatabaseExport]; ok {
		if err := d.queue.recoverDatabaseExportChecks(ctx); err != nil {
			return fmt.Errorf("recover production database export checks: %w", err)
		}
	}
	if executor, ok := d.stages[RefreshDatabase]; ok {
		if err := d.queue.recoverDatabaseCandidates(ctx, executor.DatabaseReceipt); err != nil {
			return fmt.Errorf("recover staging database candidates: %w", err)
		}
	}
	if executor, ok := d.stages[CutoverDatabase]; ok {
		if err := d.queue.recoverDatabaseCutovers(ctx, executor.DatabaseReceipt); err != nil {
			return fmt.Errorf("recover staging database cutovers: %w", err)
		}
	}
	if _, ok := d.stages[PrepareProductionSync]; ok {
		if err := d.queue.recoverSyncPreparations(ctx); err != nil {
			return fmt.Errorf("recover production sync preparations: %w", err)
		}
	}
	if _, ok := d.stages[PrepareStagingSync]; ok {
		if err := d.queue.recoverStagingPreparations(ctx); err != nil {
			return fmt.Errorf("recover staging preparations: %w", err)
		}
	}
	if _, ok := d.stages[UpdateCore]; ok {
		if err := d.queue.recoverCorePreparations(ctx); err != nil {
			return fmt.Errorf("recover core preparations: %w", err)
		}
	}
	if _, themes := d.stages[UpdateThemes]; themes {
		if err := d.queue.recoverComponentPreparations(ctx); err != nil {
			return fmt.Errorf("recover component preparations: %w", err)
		}
	}
	if _, ok := d.stages[AssembleUpdates]; ok {
		if err := d.queue.recoverAssemblies(ctx); err != nil {
			return fmt.Errorf("recover assembled updates: %w", err)
		}
	}
	if _, ok := d.stages[PublishReview]; ok {
		if err := d.queue.recoverReviewPublications(ctx); err != nil {
			return fmt.Errorf("recover review publications: %w", err)
		}
	}
	ctx, stop := context.WithCancel(ctx)
	var tasks sync.WaitGroup
	defer func() { stop(); tasks.Wait() }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	failure := make(chan error, 1)

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failure:
			return err
		default:
		}
		policy, err := d.limits.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read admission limits: %w", err)
		}
		for range policy.Workers {
			attempt, err := d.queue.ClaimAdmitted(ctx, policy, d.monitor.Snapshot(), d.demand)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("claim maintenance stage: %w", err)
			}
			if attempt == nil {
				break
			}
			tasks.Add(1)
			go func(attempt Attempt) {
				defer tasks.Done()
				outcome := executeStage(ctx, d.stages[attempt.Step.Name], attempt)
				// Even during shutdown, commit the outcome before giving up worker ownership.
				recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				if err := d.queue.Finish(recordCtx, attempt.ID, outcome); err != nil {
					select {
					case failure <- fmt.Errorf("record maintenance attempt outcome: %w", err):
					default:
					}
				}
			}(*attempt)
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-failure:
			return err
		case <-tick.C:
		}
	}
}

func executeStage(ctx context.Context, executor StageExecutor, attempt Attempt) (outcome Outcome) {
	outcome = Unknown
	// A panic or an invalid adapter response cannot be treated as completion.
	defer func() { _ = recover() }()
	if ctx.Err() != nil {
		return Unknown
	}
	result := executor.Execute(ctx, attempt)
	if result == Succeeded || result == Failed {
		return result
	}
	return Unknown
}

func lockDispatcher(stateDir string) (*os.File, error) {
	dir, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("dispatcher state directory must be private")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "dispatch.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	opened, err := lock.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Mode().Perm()&0077 != 0 {
		lock.Close()
		return nil, errors.New("dispatcher lock must be a private regular file")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("acquire dispatcher ownership: %w", err)
	}
	return lock, nil
}
