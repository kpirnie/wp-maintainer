// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package resources

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Policy defines the admission limits for new maintenance work.
type Policy struct {
	Workers        int
	CPUCeiling     int
	MemoryFloorMiB uint64
	DiskFloorMiB   uint64
}

// Demand specifies additional headroom needed by a particular operation.
type Demand struct {
	MemoryMiB uint64
	DiskMiB   uint64
}

// ErrForbidden indicates insufficient access to resource settings.
var ErrForbidden = errors.New("resource settings are outside your access scope")

// ErrPolicy indicates resource values outside their supported ranges.
var ErrPolicy = errors.New("resource limits are outside the supported range")

// Service reads and updates the instance admission policy.
type Service struct{ db *sql.DB }

// NewService uses the application database for resource policy.
func NewService(db *sql.DB) *Service { return &Service{db: db} }

// Read returns the current policy for a scheduler or an already authorized view.
func (s *Service) Read(ctx context.Context) (Policy, error) {
	var p Policy
	err := s.db.QueryRowContext(ctx, `
		SELECT workers,cpu_ceiling,memory_floor_mib,disk_floor_mib FROM resource_limits WHERE singleton=1`).
		Scan(&p.Workers, &p.CPUCeiling, &p.MemoryFloorMiB, &p.DiskFloorMiB)
	return p, err
}

// Update saves and audits limits for an active administrator.
func (s *Service) Update(ctx context.Context, actorID int64, p Policy) error {
	if p.Workers < 1 || p.Workers > 64 || p.CPUCeiling < 1 || p.CPUCeiling > 100 ||
		p.MemoryFloorMiB > 4000000 || p.DiskFloorMiB > 400000000 {
		return ErrPolicy
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var admin bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id=? AND role='admin' AND disabled_at IS NULL)`, actorID).Scan(&admin)
	if err != nil {
		return err
	}
	if !admin {
		return ErrForbidden
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE resource_limits SET workers=?,cpu_ceiling=?,memory_floor_mib=?,disk_floor_mib=? WHERE singleton=1`,
		p.Workers, p.CPUCeiling, p.MemoryFloorMiB, p.DiskFloorMiB)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO audit_events (actor_id,action,subject,occurred_at) VALUES (?,'resources.update','instance',?)`,
		actorID, time.Now().Unix())
	if err != nil {
		return err
	}
	return tx.Commit()
}

// HoldReason reports why the measured capacity cannot admit another operation.
func (p Policy) HoldReason(measured Snapshot, additional Demand) string {
	if !measured.Ready {
		return "Waiting for a current resource sample"
	}
	if measured.CPUPercent >= float64(p.CPUCeiling) {
		return "CPU usage is at or above the configured ceiling"
	}
	if measured.MemoryMiB < p.MemoryFloorMiB || measured.MemoryMiB-p.MemoryFloorMiB < additional.MemoryMiB {
		return "Available memory is below the configured reserve"
	}
	if measured.DiskMiB < p.DiskFloorMiB || measured.DiskMiB-p.DiskFloorMiB < additional.DiskMiB {
		return "Available scratch space is below the configured reserve"
	}
	return ""
}
