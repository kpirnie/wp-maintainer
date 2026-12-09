// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package resources

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Snapshot is the observed capacity of the Linux host and visible service limits.
type Snapshot struct {
	CheckedAt  time.Time
	CPUPercent float64
	MemoryMiB  uint64
	DiskMiB    uint64
	Ready      bool
}

type counters struct {
	total, idle uint64
	usage       map[string]uint64
	at          time.Time
}

// Monitor tracks capacity without making request handlers wait for CPU sampling.
type Monitor struct {
	workDir string
	latest  atomic.Pointer[Snapshot]
}

// NewMonitor uses the filesystem holding workDir for scratch disk admission.
func NewMonitor(workDir string) *Monitor { return &Monitor{workDir: workDir} }

// Snapshot returns the latest sample and marks stale observations unavailable.
func (m *Monitor) Snapshot() Snapshot {
	if current := m.latest.Load(); current != nil {
		result := *current
		result.Ready = result.Ready && time.Since(result.CheckedAt) < 15*time.Second
		return result
	}
	return Snapshot{}
}

// Run samples capacity until the application shuts down.
func (m *Monitor) Run(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	var previous counters
	for {
		now := time.Now()
		reading, next, err := readCapacity(now, m.workDir, previous)
		if err != nil {
			m.latest.Store(&Snapshot{CheckedAt: now})
			previous = counters{}
		} else {
			m.latest.Store(&reading)
			previous = next
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func readCapacity(now time.Time, workDir string, previous counters) (Snapshot, counters, error) {
	var state Snapshot
	state.CheckedAt = now
	current := counters{at: now, usage: make(map[string]uint64)}
	total, idle, err := hostCPU()
	if err != nil {
		return state, current, err
	}
	current.total, current.idle = total, idle

	meminfo, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return state, current, err
	}
	memKiB, err := namedNumber(string(meminfo), "MemAvailable:")
	if err != nil {
		return state, current, err
	}
	state.MemoryMiB = memKiB / 1024

	var stat syscall.Statfs_t
	if err := syscall.Statfs(workDir, &stat); err != nil {
		return state, current, err
	}
	if stat.Bsize <= 0 {
		return state, current, errors.New("invalid scratch block size")
	}
	if stat.Bavail > math.MaxUint64/uint64(stat.Bsize) {
		return state, current, errors.New("scratch filesystem available size overflow")
	}
	state.DiskMiB = stat.Bavail * uint64(stat.Bsize) / (1024 * 1024)

	state.Ready = !previous.at.IsZero() && current.total > previous.total && current.idle >= previous.idle
	if state.Ready {
		delta := current.total - previous.total
		idleDelta := min(delta, current.idle-previous.idle)
		state.CPUPercent = 100 * float64(delta-idleDelta) / float64(delta)
	}

	dir, base, err := cgroupLocation()
	if err != nil {
		return state, current, err
	}
	for path := dir; path != ""; path = filepath.Dir(path) {
		if err := applyMemoryLimit(path, &state); err != nil {
			return state, current, err
		}
		if err := applyCPULimit(path, &state, &current, previous); err != nil {
			return state, current, err
		}
		if path == base {
			break
		}
	}
	return state, current, nil
}

func hostCPU() (uint64, uint64, error) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 9 || fields[0] != "cpu" {
		return 0, 0, errors.New("invalid Linux CPU counters")
	}
	var total, idle uint64
	// The last optional guest counters are already included in user and nice.
	for i, value := range fields[1:9] {
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return 0, 0, err
		}
		total += n
		if i == 3 || i == 4 {
			idle += n
		}
	}
	return total, idle, nil
}

func namedNumber(data, key string) (uint64, error) {
	for line := range strings.SplitSeq(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == key {
			return strconv.ParseUint(fields[1], 10, 64)
		}
	}
	return 0, fmt.Errorf("missing Linux capacity counter %s", key)
}

func applyMemoryLimit(path string, state *Snapshot) error {
	limit, err := os.ReadFile(filepath.Join(path, "memory.max"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(limit)) == "max" {
		return nil
	}
	maximum, err := strconv.ParseUint(strings.TrimSpace(string(limit)), 10, 64)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(filepath.Join(path, "memory.current"))
	if err != nil {
		return err
	}
	used, err := strconv.ParseUint(strings.TrimSpace(string(current)), 10, 64)
	if err != nil {
		return err
	}
	state.MemoryMiB = min(state.MemoryMiB, (maximum-min(maximum, used))/(1024*1024))
	return nil
}

func applyCPULimit(path string, state *Snapshot, current *counters, previous counters) error {
	limit, err := os.ReadFile(filepath.Join(path, "cpu.max"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	fields := strings.Fields(string(limit))
	if len(fields) != 2 {
		return errors.New("invalid cgroup CPU limit")
	}
	if fields[0] == "max" {
		return nil
	}
	quota, quotaErr := strconv.ParseUint(fields[0], 10, 64)
	period, periodErr := strconv.ParseUint(fields[1], 10, 64)
	if quotaErr != nil || periodErr != nil || quota == 0 || period == 0 {
		return errors.New("invalid cgroup CPU quota")
	}

	data, err := os.ReadFile(filepath.Join(path, "cpu.stat"))
	if err != nil {
		return err
	}
	usage, err := namedNumber(string(data), "usage_usec")
	if err != nil {
		return err
	}
	current.usage[path] = usage
	last, ok := previous.usage[path]
	elapsed := current.at.Sub(previous.at).Microseconds()
	if !ok || elapsed <= 0 || usage < last {
		state.Ready = false
		return nil
	}
	percent := 100 * float64(usage-last) / (float64(elapsed) * float64(quota) / float64(period))
	state.CPUPercent = min(100, max(state.CPUPercent, percent))
	return nil
}

func cgroupLocation() (string, string, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", "", err
	}
	var group string
	for line := range strings.SplitSeq(string(data), "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			group = path
			break
		}
	}
	if group == "" || !filepath.IsAbs(group) {
		return "", "", errors.New("cgroup v2 hierarchy unavailable")
	}
	mountinfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", "", err
	}
	var bestDir, bestBase string
	bestDepth := -1
	for line := range strings.SplitSeq(string(mountinfo), "\n") {
		left, right, ok := strings.Cut(line, " - cgroup2 ")
		if !ok || right == "" {
			continue
		}
		fields := strings.Fields(left)
		if len(fields) < 5 {
			continue
		}
		root, base := unescapeMount(fields[3]), unescapeMount(fields[4])
		if !filepath.IsAbs(root) || !filepath.IsAbs(base) {
			continue
		}
		relative, err := filepath.Rel(root, group)
		switch {
		case err == nil && (relative == "." || filepath.IsLocal(relative)):
		case group == "/":
			// A private cgroup namespace reports its own delegated root as /.
			relative = "."
		default:
			continue
		}
		dir := filepath.Join(base, relative)
		if info, err := os.Stat(dir); err == nil && info.IsDir() && len(root) > bestDepth {
			bestDir, bestBase, bestDepth = dir, base, len(root)
		}
	}
	if bestDepth < 0 {
		return "", "", errors.New("could not locate the service cgroup v2 mount")
	}
	return bestDir, bestBase, nil
}

func unescapeMount(path string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\").Replace(path)
}
