// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package managedfiles

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/kpirnie/wp-maintainer/internal/wpversion"
)

// Budget limits the number of directory entries observed and the bytes hashed.
type Budget struct {
	Entries int
	Bytes   int64
}

// Entry is a managed file or directory fingerprint.
type Entry struct {
	Directory bool
	Size      int64
	Digest    [sha256.Size]byte
}

// Kind describes the direction of a managed path change.
type Kind string

const (
	// Added means the source contains a path missing from staging.
	Added Kind = "added"
	// Modified means both sides contain a file with differing content.
	Modified Kind = "modified"
	// Removed means staging contains a managed path absent from the source.
	Removed Kind = "removed"
	// Replaced means one side contains a file and the other a directory.
	Replaced Kind = "replaced"
)

// Change describes one managed path. Missing sides have nil fingerprints.
type Change struct {
	Path   string
	Kind   Kind
	Before *Entry
	After  *Entry
}

// ChangePath identifies a planned change without exposing file contents or hashes.
type ChangePath struct {
	Path string `json:"path"`
	Kind Kind   `json:"kind"`
}

// ErrBudget means the comparison stopped before complete coverage.
var ErrBudget = errors.New("managed file comparison exceeded its resource budget")

type scanner struct {
	ctx         context.Context
	budget      Budget
	buffer      []byte
	coreVersion string
	scope       string
}

type manifest struct {
	entries   map[string]Entry
	preserved map[string]bool
}

// Compare identifies changes required to make staging's managed files match the source.
// It performs no writes and returns no partial plan on error.
func Compare(ctx context.Context, source, staging string, budget Budget) ([]Change, error) {
	return compare(ctx, source, staging, budget, nil, "")
}

// CoreVersions holds the version declarations observed while hashing each tree.
type CoreVersions struct {
	Staging    string `json:"staging,omitempty"`
	Production string `json:"production,omitempty"`
}

// CompareWithVersions returns changes and the core versions observed during the same scan.
func CompareWithVersions(ctx context.Context, source, staging string, budget Budget) ([]Change, CoreVersions, error) {
	var versions CoreVersions
	changes, err := compare(ctx, source, staging, budget, &versions, "")
	return changes, versions, err
}

func compare(ctx context.Context, source, staging string, budget Budget, versions *CoreVersions, scope string) ([]Change, error) {
	if budget.Entries < 1 || budget.Entries > 500000 || budget.Bytes < 1 {
		return nil, fmt.Errorf("invalid managed file budget")
	}

	source, err := cleanRoot(source)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	staging, err = cleanRoot(staging)
	if err != nil {
		return nil, fmt.Errorf("staging: %w", err)
	}
	if overlaps(source, staging) {
		return nil, errors.New("source and staging workspaces overlap")
	}

	live, err := os.OpenRoot(source)
	if err != nil {
		return nil, fmt.Errorf("open source: %w", err)
	}
	defer live.Close()
	stage, err := os.OpenRoot(staging)
	if err != nil {
		return nil, fmt.Errorf("open staging: %w", err)
	}
	defer stage.Close()
	sourceInfo, err := live.Stat(".")
	if err != nil {
		return nil, err
	}
	stagingInfo, err := stage.Stat(".")
	if err != nil {
		return nil, err
	}
	if os.SameFile(sourceInfo, stagingInfo) {
		return nil, errors.New("source and staging describe the same directory")
	}

	scan := scanner{ctx: ctx, budget: budget, buffer: make([]byte, 128*1024), scope: scope}
	expected, err := scan.capture(live, true)
	if err != nil {
		return nil, fmt.Errorf("source manifest: %w", err)
	}
	productionVersion := scan.coreVersion
	scan.coreVersion = ""
	actual, err := scan.capture(stage, false)
	if err != nil {
		return nil, fmt.Errorf("staging manifest: %w", err)
	}
	changes, err := diff(expected, actual)
	if err == nil && versions != nil {
		*versions = CoreVersions{Staging: scan.coreVersion, Production: productionVersion}
	}
	return changes, err
}

func cleanRoot(name string) (string, error) {
	if !filepath.IsAbs(name) || filepath.Clean(name) != name || name == "/" {
		return "", errors.New("workspace must be a canonical absolute path below the filesystem root")
	}
	real, err := filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	if real != name {
		return "", errors.New("workspace must not traverse symlinks")
	}
	return real, nil
}

func overlaps(a, b string) bool {
	left, err := filepath.Rel(a, b)
	if err == nil && (left == "." || filepath.IsLocal(left)) {
		return true
	}
	right, err := filepath.Rel(b, a)
	return err == nil && filepath.IsLocal(right)
}

func (s *scanner) capture(root *os.Root, required bool) (manifest, error) {
	captured := manifest{entries: make(map[string]Entry), preserved: make(map[string]bool)}
	if s.scope != "" && s.scope != "core" {
		return captured, s.tree(root, s.scope, captured)
	}
	for _, file := range coreFiles {
		info, err := root.Lstat(file)
		if errors.Is(err, fs.ErrNotExist) && (!required || file != "wp-load.php") {
			continue
		}
		if err != nil {
			return manifest{}, err
		}
		entry, err := s.file(root, file, info, false)
		if err != nil {
			return manifest{}, err
		}
		captured.entries[file] = entry
	}
	for _, tree := range managedTrees {
		if s.scope == "core" && !coreManaged(tree) {
			continue
		}
		err := s.tree(root, tree, captured)
		if errors.Is(err, fs.ErrNotExist) && !required {
			if _, present := captured.entries[tree]; !present {
				continue
			}
		}
		if err != nil {
			return manifest{}, err
		}
	}
	if required {
		version, ok := captured.entries["wp-includes/version.php"]
		if !ok || version.Directory || version.Size == 0 {
			return manifest{}, errors.New("source WordPress core version file is missing or empty")
		}
	}
	return captured, nil
}

func (s *scanner) tree(root *os.Root, name string, captured manifest) error {
	local := root
	for component := range strings.SplitSeq(name, "/") {
		next, err := openDirectory(local, component)
		if local != root {
			local.Close()
		}
		if err != nil {
			return err
		}
		local = next
	}
	defer local.Close()
	return s.walk(local, name, captured, 0)
}

func openDirectory(root *os.Root, name string) (*os.Root, error) {
	parent, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	parentStat, ok := parent.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("cannot verify the managed directory filesystem")
	}
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("managed directory %q is not a real directory", name)
	}
	childStat, ok := before.Sys().(*syscall.Stat_t)
	if !ok || childStat.Dev != parentStat.Dev {
		return nil, fmt.Errorf("managed directory %q crosses a filesystem mount", name)
	}
	opened, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := opened.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		opened.Close()
		return nil, fmt.Errorf("managed directory %q changed while opening", name)
	}
	return opened, nil
}

func (s *scanner) walk(root *os.Root, prefix string, captured manifest, depth int) error {
	if depth > 64 {
		return ErrBudget
	}
	if err := s.takeEntry(); err != nil {
		return err
	}
	captured.entries[prefix] = Entry{Directory: true}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		batch, err := dir.ReadDir(128)
		if err != nil && err != io.EOF {
			return err
		}
		for _, item := range batch {
			name := item.Name()
			relative := path.Join(prefix, name)
			if !Managed(relative) {
				// A destination directory containing protected content cannot be removed.
				for parent := prefix; Managed(parent); parent = path.Dir(parent) {
					captured.preserved[parent] = true
				}
				if err := s.takeEntry(); err != nil {
					return err
				}
				continue
			}
			if item.IsDir() {
				child, err := openDirectory(root, name)
				if err != nil {
					return err
				}
				err = s.walk(child, relative, captured, depth+1)
				child.Close()
				if err != nil {
					return err
				}
				continue
			}
			info, err := root.Lstat(name)
			if err != nil {
				return err
			}
			entry, err := s.file(root, name, info, relative == "wp-includes/version.php")
			if err != nil {
				return fmt.Errorf("%s: %w", relative, err)
			}
			captured.entries[relative] = entry
		}
		if err == io.EOF {
			return nil
		}
	}
}

func (s *scanner) takeEntry() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.budget.Entries == 0 {
		return ErrBudget
	}
	s.budget.Entries--
	return nil
}

func (s *scanner) file(root *os.Root, name string, before fs.FileInfo, readVersion bool) (Entry, error) {
	return s.readFile(root, name, before, readVersion, io.Discard)
}

func (s *scanner) readFile(root *os.Root, name string, before fs.FileInfo, readVersion bool, destination io.Writer) (Entry, error) {
	if err := s.takeEntry(); err != nil {
		return Entry{}, err
	}
	initial, ok := before.Sys().(*syscall.Stat_t)
	if !before.Mode().IsRegular() || !ok || initial.Nlink != 1 {
		return Entry{}, fmt.Errorf("managed path %q is not a regular file with a single link", name)
	}
	if before.Size() < 0 || before.Size() > s.budget.Bytes {
		return Entry{}, ErrBudget
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Entry{}, err
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil {
		return Entry{}, err
	}
	if !os.SameFile(before, current) || !current.Mode().IsRegular() {
		return Entry{}, errors.New("managed file changed while opening")
	}
	hash := sha256.New()
	var size int64
	var versionHeader []byte
	for {
		if err := s.ctx.Err(); err != nil {
			return Entry{}, err
		}
		n, err := file.Read(s.buffer)
		if int64(n) > s.budget.Bytes {
			return Entry{}, ErrBudget
		}
		s.budget.Bytes -= int64(n)
		if readVersion && len(versionHeader) < 8192 {
			versionHeader = append(versionHeader, s.buffer[:min(n, 8192-len(versionHeader))]...)
		}
		size += int64(n)
		hash.Write(s.buffer[:n])
		if _, writeErr := destination.Write(s.buffer[:n]); writeErr != nil {
			return Entry{}, writeErr
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return Entry{}, err
		}
	}
	after, err := file.Stat()
	if err != nil {
		return Entry{}, err
	}
	final, ok := after.Sys().(*syscall.Stat_t)
	if !ok || final.Nlink != 1 || !os.SameFile(before, after) || size != before.Size() ||
		after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return Entry{}, errors.New("managed file changed while reading")
	}
	if len(versionHeader) > 0 {
		s.coreVersion = wpversion.Parse(versionHeader)
	}
	entry := Entry{Size: size}
	hash.Sum(entry.Digest[:0])
	return entry, nil
}

func diff(expected, actual manifest) ([]Change, error) {
	var changes []Change
	for name, want := range expected.entries {
		seen, found := actual.entries[name]
		switch {
		case !found:
			changes = append(changes, Change{Path: name, Kind: Added, After: &want})
		case seen.Directory != want.Directory:
			if actual.preserved[name] {
				return nil, fmt.Errorf("managed path %q cannot replace a directory containing preserved files", name)
			}
			changes = append(changes, Change{Path: name, Kind: Replaced, Before: &seen, After: &want})
		case seen != want:
			changes = append(changes, Change{Path: name, Kind: Modified, Before: &seen, After: &want})
		}
	}
	for name, seen := range actual.entries {
		if _, found := expected.entries[name]; !found && !actual.preserved[name] {
			changes = append(changes, Change{Path: name, Kind: Removed, Before: &seen})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes, nil
}
