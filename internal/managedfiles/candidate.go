// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package managedfiles

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
)

// BuildCandidate copies managed source paths into a new private scratch tree.
// The caller owns the returned directory. A partial candidate is removed on failure.
func BuildCandidate(ctx context.Context, source, scratch string, budget Budget) (string, error) {
	if budget.Entries < 1 || budget.Entries > 500000 || budget.Bytes < 1 {
		return "", errors.New("invalid managed file budget")
	}
	source, err := cleanRoot(source)
	if err != nil {
		return "", fmt.Errorf("source: %w", err)
	}
	scratch, err = cleanRoot(scratch)
	if err != nil {
		return "", fmt.Errorf("scratch: %w", err)
	}
	if overlaps(source, scratch) {
		return "", errors.New("production source and candidate scratch overlap")
	}
	sourceRoot, err := os.OpenRoot(source)
	if err != nil {
		return "", err
	}
	defer sourceRoot.Close()

	scan := scanner{ctx: ctx, budget: budget, buffer: make([]byte, 128*1024)}
	captured, err := scan.capture(sourceRoot, true)
	if err != nil {
		return "", fmt.Errorf("capture candidate source: %w", err)
	}

	candidate, err := os.MkdirTemp(scratch, "wpm-candidate-")
	if err != nil {
		return "", err
	}
	complete := false
	defer func() {
		if !complete {
			os.RemoveAll(candidate)
		}
	}()
	target, err := os.OpenRoot(candidate)
	if err != nil {
		return "", err
	}
	defer target.Close()

	// Verify the bytes again during copy. A changed source can never publish a stale candidate.
	scan.budget = budget
	for _, name := range slices.Sorted(maps.Keys(captured.entries)) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		expected := captured.entries[name]
		if expected.Directory {
			if err := target.MkdirAll(name, 0755); err != nil {
				return "", err
			}
			continue
		}
		if err := copyCandidateFile(&scan, sourceRoot, target, name, expected); err != nil {
			return "", fmt.Errorf("copy managed path %q: %w", name, err)
		}
	}
	complete = true
	return candidate, nil
}

func copyCandidateFile(scan *scanner, source, target *os.Root, name string, expected Entry) error {
	info, err := source.Lstat(name)
	if err != nil {
		return err
	}
	if info.Size() != expected.Size {
		return errors.New("source file changed after capture")
	}
	if err := target.MkdirAll(path.Dir(name), 0755); err != nil {
		return err
	}
	out, err := target.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	observed, readErr := scan.readFile(source, name, info, false, out)
	closeErr := out.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return err
	}
	if observed != expected {
		return errors.New("source file changed after capture")
	}
	return nil
}
