// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unicode"
)

const headerBytes = 8 * 1024
const maxEntries = 50000

var coreVersion = regexp.MustCompile(`(?m)^[\t ]*\$wp_version[\t ]*=[\t ]*['"]([0-9][0-9A-Za-z.+_-]{0,63})['"][\t ]*;`)

// Component holds the installed metadata declared by a plugin or theme.
type Component struct {
	Entry   string
	Name    string
	Version string
	Parent  string
}

// Installation contains the core and component versions found on disk.
type Installation struct {
	CoreVersion string
	Plugins     []Component
	Themes      []Component
}

type inspection struct {
	root      *os.Root
	remaining int
}

// Inspect reads a standard WordPress installation's version headers without running PHP.
func Inspect(ctx context.Context, sitesRoot, workspace string) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	root, err := openWorkspace(sitesRoot, workspace)
	if err != nil {
		return Installation{}, fmt.Errorf("open staging workspace: %w", err)
	}
	defer root.Close()
	scope := inspection{root: root, remaining: maxEntries}

	core, err := scope.readHeader("wp-includes/version.php")
	if err != nil {
		return Installation{}, fmt.Errorf("read WordPress core version: %w", err)
	}
	match := coreVersion.FindSubmatch(core)
	if match == nil {
		return Installation{}, fmt.Errorf("WordPress core version declaration is missing or invalid")
	}

	plugins, err := scope.plugins(ctx)
	if err != nil {
		return Installation{}, fmt.Errorf("inspect plugins: %w", err)
	}
	themes, err := scope.themes(ctx)
	if err != nil {
		return Installation{}, fmt.Errorf("inspect themes: %w", err)
	}
	return Installation{CoreVersion: string(match[1]), Plugins: plugins, Themes: themes}, nil
}

func openWorkspace(sitesRoot, workspace string) (*os.Root, error) {
	relative, err := filepath.Rel(sitesRoot, workspace)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		return nil, fmt.Errorf("workspace is outside the staging root")
	}
	root, err := os.OpenRoot(sitesRoot)
	if err != nil {
		return nil, err
	}
	for segment := range strings.SplitSeq(relative, string(filepath.Separator)) {
		before, err := root.Lstat(segment)
		if err != nil {
			root.Close()
			return nil, err
		}
		if !before.IsDir() {
			root.Close()
			return nil, fmt.Errorf("workspace component is not a real directory")
		}
		next, err := root.OpenRoot(segment)
		root.Close()
		if err != nil {
			return nil, err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			next.Close()
			return nil, fmt.Errorf("workspace changed while opening")
		}
		root = next
	}
	return root, nil
}

func (s *inspection) plugins(ctx context.Context) ([]Component, error) {
	const base = "wp-content/plugins"
	top, err := s.directory(ctx, base)
	if err != nil {
		return nil, err
	}
	var components []Component
	for _, item := range top {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := item.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if item.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("symbolic links found in plugin directory")
		}
		if item.IsDir() {
			children, err := s.directory(ctx, path.Join(base, name))
			if err != nil {
				return nil, err
			}
			for _, child := range children {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				sub := child.Name()
				if child.IsDir() || strings.HasPrefix(sub, ".") || !strings.HasSuffix(sub, ".php") {
					continue
				}
				components, err = s.addPlugin(components, path.Join(name, sub))
				if err != nil {
					return nil, err
				}
			}
		} else if strings.HasSuffix(name, ".php") {
			components, err = s.addPlugin(components, name)
			if err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(components, func(i, j int) bool { return components[i].Entry < components[j].Entry })
	return components, nil
}

func (s *inspection) addPlugin(components []Component, entry string) ([]Component, error) {
	header, err := s.readHeader(path.Join("wp-content/plugins", entry))
	if err != nil {
		return nil, err
	}
	if name := headerValue(header, "Plugin Name"); name != "" {
		components = append(components, Component{Entry: entry, Name: name, Version: headerValue(header, "Version")})
	}
	return components, nil
}

func (s *inspection) themes(ctx context.Context) ([]Component, error) {
	const base = "wp-content/themes"
	top, err := s.directory(ctx, base)
	if err != nil {
		return nil, err
	}
	var components []Component
	for _, item := range top {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.HasPrefix(item.Name(), ".") {
			continue
		}
		if item.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("symbolic links found in theme directory")
		}
		if !item.IsDir() {
			continue
		}
		header, err := s.readHeader(path.Join(base, item.Name(), "style.css"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if name := headerValue(header, "Theme Name"); name != "" {
			components = append(components, Component{Entry: item.Name(), Name: name,
				Version: headerValue(header, "Version"), Parent: headerValue(header, "Template")})
		}
	}
	sort.Slice(components, func(i, j int) bool { return components[i].Entry < components[j].Entry })
	return components, nil
}

func (s *inspection) directory(ctx context.Context, name string) ([]fs.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	directory, err := s.root.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(s.remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	s.remaining -= len(entries)
	if s.remaining < 0 {
		return nil, fmt.Errorf("installed component inspection exceeded its directory entry budget")
	}
	return entries, nil
}

func (s *inspection) readHeader(name string) ([]byte, error) {
	info, err := s.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("component metadata path is not a regular file")
	}
	// Open without following its final link or blocking on a replacement FIFO.
	file, err := s.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !current.Mode().IsRegular() || !os.SameFile(info, current) {
		return nil, fmt.Errorf("component metadata changed while opening")
	}
	return io.ReadAll(io.LimitReader(file, headerBytes))
}

func headerValue(data []byte, field string) string {
	for line := range strings.SplitSeq(string(bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))), "\n") {
		line = strings.TrimLeft(line, " \t")
		if strings.HasPrefix(line, "<?php") {
			line = strings.TrimPrefix(line, "<?php")
		}
		line = strings.TrimLeft(line, " \t/*#@")
		key, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(key, field) {
			continue
		}
		if end := strings.Index(value, "*/"); end >= 0 {
			value = value[:end]
		}
		if end := strings.Index(value, "?>"); end >= 0 {
			value = value[:end]
		}
		value = strings.TrimSpace(value)
		if value == "" || len(value) > 256 || strings.ContainsFunc(value, unicode.IsControl) {
			return ""
		}
		return value
	}
	return ""
}
