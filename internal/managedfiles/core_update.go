// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package managedfiles

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kpirnie/wp-maintainer/internal/wpversion"
)

const maxUpdateArchive = 256 << 20

// ErrUpdateArchiveMissing indicates that the source package could not be found.
var ErrUpdateArchiveMissing = errors.New("registered update archive is missing from the broker host")

// ErrUpdateArchiveChecksum indicates that the archive bytes do not match the pinned checksum.
var ErrUpdateArchiveChecksum = errors.New("WordPress package checksum mismatch")

// ErrUpdateArchiveRelease indicates that the archive header does not identify the pinned release.
var ErrUpdateArchiveRelease = errors.New("WordPress package version or entry does not match the expected release")

// ApplyCorePackage applies a checksum-pinned WordPress ZIP to a disposable checkout.
// The caller must discard the checkout if the overlay fails after starting.
func ApplyCorePackage(ctx context.Context, archive, digest, version, checkout, scratch string, budget Budget) ([]Change, error) {
	want, err := hex.DecodeString(digest)
	if err != nil || len(want) != sha256.Size || version == "" {
		return nil, errors.New("core package requires a SHA-256 checksum and expected version")
	}
	if budget.Entries < 1 || budget.Entries > 500000 || budget.Bytes < 1 {
		return nil, errors.New("invalid WordPress package budget")
	}
	scratch, err = cleanRoot(scratch)
	if err != nil {
		return nil, err
	}
	checkout, err = cleanRoot(checkout)
	if err != nil {
		return nil, err
	}
	if scratch == checkout || strings.HasPrefix(scratch, checkout+string(filepath.Separator)) {
		return nil, errors.New("package scratch must be outside the checkout")
	}
	work, err := os.MkdirTemp(scratch, "wpm-core-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	zipPath := filepath.Join(work, "core.zip")
	if err := copyUpdateArchive(ctx, archive, zipPath, digest); err != nil {
		return nil, err
	}
	candidate := filepath.Join(work, "core")
	if err := os.Mkdir(candidate, 0700); err != nil {
		return nil, err
	}
	if err := extractPackage(ctx, zipPath, candidate, "wordpress", "", budget, coreManaged); err != nil {
		return nil, err
	}
	for _, required := range []string{"wp-admin/admin.php", "wp-includes/version.php", "wp-settings.php", "wp-load.php"} {
		info, err := os.Lstat(filepath.Join(candidate, required))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, fmt.Errorf("WordPress package is missing required core file %q", required)
		}
	}
	versionFile, err := os.Open(filepath.Join(candidate, "wp-includes", "version.php"))
	if err != nil {
		return nil, err
	}
	header, err := io.ReadAll(io.LimitReader(versionFile, 8192))
	if err := errors.Join(err, versionFile.Close()); err != nil {
		return nil, err
	}
	if wpversion.Parse(header) != version {
		return nil, ErrUpdateArchiveRelease
	}
	return applyCandidate(ctx, candidate, checkout, budget, "core")
}

func copyUpdateArchive(ctx context.Context, source, target, digest string) error {
	input, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return ErrUpdateArchiveMissing
	}
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxUpdateArchive {
		return errors.New("WordPress package must be a regular bounded file")
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	size, err := copyPackageBytes(ctx, io.MultiWriter(output, hash), input, maxUpdateArchive)
	if err := errors.Join(err, output.Close()); err != nil {
		return err
	}
	if size != info.Size() || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), digest) {
		return ErrUpdateArchiveChecksum
	}
	return nil
}

func extractPackage(ctx context.Context, archive, candidate, prefix, destination string, budget Budget, eligible func(string) bool) error {
	zipped, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zipped.Close()
	if len(zipped.File) > budget.Entries {
		return ErrBudget
	}
	root, err := os.OpenRoot(candidate)
	if err != nil {
		return err
	}
	defer root.Close()
	seen := make(map[string]struct{}, len(zipped.File))
	for _, item := range zipped.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(item.Name, "/")
		if name == prefix && item.FileInfo().IsDir() {
			continue
		}
		relative, ok := strings.CutPrefix(name, prefix+"/")
		if !ok || relative == "." || !fs.ValidPath(relative) || strings.ContainsAny(relative, "\\:\x00") {
			return errors.New("invalid path in WordPress package")
		}
		relative = path.Join(destination, relative)
		if !eligible(relative) {
			continue
		}
		if _, ok := seen[relative]; ok {
			return fmt.Errorf("duplicate WordPress package path %q", relative)
		}
		seen[relative] = struct{}{}
		if item.FileInfo().IsDir() {
			if err := root.MkdirAll(relative, 0755); err != nil {
				return err
			}
			continue
		}
		if !item.Mode().IsRegular() || item.UncompressedSize64 > uint64(budget.Bytes) {
			return fmt.Errorf("unsupported or oversized WordPress package entry %q", relative)
		}
		if err := extractPackageFile(ctx, root, item, relative); err != nil {
			return err
		}
		budget.Bytes -= int64(item.UncompressedSize64)
	}
	return nil
}

func extractPackageFile(ctx context.Context, root *os.Root, item *zip.File, name string) error {
	if err := root.MkdirAll(path.Dir(name), 0755); err != nil {
		return err
	}
	input, err := item.Open()
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	size, err := copyPackageBytes(ctx, output, input, int64(item.UncompressedSize64))
	if err := errors.Join(err, output.Close()); err != nil {
		return err
	}
	if uint64(size) != item.UncompressedSize64 {
		return errors.New("WordPress archive entry size mismatch")
	}
	return nil
}

type packageReader struct {
	ctx context.Context
	io.Reader
}

func (r packageReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func copyPackageBytes(ctx context.Context, output io.Writer, input io.Reader, max int64) (int64, error) {
	count, err := io.Copy(output, packageReader{ctx, io.LimitReader(input, max+1)})
	if err == nil && count > max {
		err = ErrBudget
	}
	return count, err
}
