// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package managedfiles

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
)

// ApplyCandidate overlays verified managed paths onto a disposable, exclusively owned checkout.
// A caller must discard the checkout on any error because some changes may have been applied.
func ApplyCandidate(ctx context.Context, candidate, checkout string, budget Budget) ([]Change, error) {
	return applyCandidate(ctx, candidate, checkout, budget, false)
}

func applyCandidate(ctx context.Context, candidate, checkout string, budget Budget, coreOnly bool) ([]Change, error) {
	changes, err := compare(ctx, candidate, checkout, budget, nil, coreOnly)
	if err != nil || len(changes) == 0 {
		return changes, err
	}
	source, err := os.OpenRoot(candidate)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	target, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, err
	}
	defer target.Close()

	verify := scanner{ctx: ctx, budget: budget, buffer: make([]byte, 128*1024)}
	for _, change := range changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if change.Before == nil {
			continue
		}
		info, err := target.Lstat(change.Path)
		if err != nil {
			return nil, err
		}
		if change.Before.Directory {
			if !info.IsDir() {
				return nil, errors.New("checkout directory changed after comparison")
			}
		} else {
			actual, err := verify.file(target, change.Path, info, false)
			if err != nil {
				return nil, err
			}
			if actual != *change.Before {
				return nil, errors.New("checkout file changed after comparison")
			}
		}
	}

	// Compare sorts paths lexically, so reverse order removes children before parents.
	// Remove only named paths; a directory with unexpected contents makes the overlay fail.
	for _, change := range slices.Backward(changes) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if change.Before != nil {
			if err := target.Remove(change.Path); err != nil {
				return nil, fmt.Errorf("remove managed path %q: %w", change.Path, err)
			}
		}
	}

	copyScan := scanner{ctx: ctx, budget: budget, buffer: verify.buffer}
	for _, change := range changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if change.After == nil {
			continue
		}
		if change.After.Directory {
			if err := target.MkdirAll(change.Path, 0755); err != nil {
				return nil, err
			}
		} else if err := copyCandidateFile(&copyScan, source, target, change.Path, *change.After); err != nil {
			return nil, fmt.Errorf("write managed path %q: %w", change.Path, err)
		}
	}
	remaining, err := compare(ctx, candidate, checkout, budget, nil, coreOnly)
	if err != nil {
		return nil, err
	}
	if len(remaining) != 0 {
		return nil, errors.New("managed checkout differs from the candidate after overlay")
	}
	return changes, nil
}
