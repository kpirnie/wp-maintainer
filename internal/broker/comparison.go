// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/managedfiles"
)

const comparisonRoute = "/v1/files/comparison"
const maxComparisonReport = 4 << 20

// FileComparison summarizes managed file changes against a registered production snapshot.
type FileComparison struct {
	CoreVersions managedfiles.CoreVersions `json:"wordpress_core"`
	Report       json.RawMessage           `json:"report,omitempty"`
	Paths        []managedfiles.ChangePath `json:"paths,omitempty"`
	Configured   bool                      `json:"configured"`
	Added        int                       `json:"added"`
	Modified     int                       `json:"modified"`
	Removed      int                       `json:"removed"`
	Replaced     int                       `json:"replaced"`
}

type reportChange struct {
	managedfiles.ChangePath
	Before *reportEntry `json:"before,omitempty"`
	After  *reportEntry `json:"after,omitempty"`
}

type reportEntry struct {
	Type      string `json:"type"`
	SizeBytes *int64 `json:"size_bytes,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

func reportFingerprint(entry *managedfiles.Entry) *reportEntry {
	switch {
	case entry == nil:
		return nil
	case entry.Directory:
		return &reportEntry{Type: "directory"}
	default:
		return &reportEntry{
			Type: "file", SizeBytes: &entry.Size, SHA256: hex.EncodeToString(entry.Digest[:]),
		}
	}
}

func compareSnapshot(ctx context.Context, site Site) (FileComparison, error) {
	if site.Source == "" {
		return FileComparison{}, nil
	}
	if err := safeDirectory(site.Source); err != nil {
		return FileComparison{}, err
	}
	if err := safeDirectory(site.Host); err != nil {
		return FileComparison{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	changes, versions, err := managedfiles.CompareWithVersions(ctx, site.Source, site.Host, managedfiles.Budget{
		Entries: 100000,
		Bytes:   2 << 30,
	})
	if err != nil {
		return FileComparison{}, err
	}
	result := FileComparison{Configured: true, CoreVersions: versions}
	remainingPathBytes := 8192
	var report bytes.Buffer
	header, err := json.Marshal(struct {
		SchemaVersion int                       `json:"schema_version"`
		CoreVersions  managedfiles.CoreVersions `json:"wordpress_core"`
	}{SchemaVersion: 2, CoreVersions: versions})
	if err != nil {
		return FileComparison{}, err
	}
	report.Write(header[:len(header)-1])
	report.WriteString(`,"changes":[`)
	reportComplete := true
	for index, change := range changes {
		path := managedfiles.ChangePath{Path: change.Path, Kind: change.Kind}
		if reportComplete {
			row, err := json.Marshal(reportChange{
				ChangePath: path,
				Before:     reportFingerprint(change.Before),
				After:      reportFingerprint(change.After),
			})
			if err != nil {
				return FileComparison{}, err
			}
			reportComplete = report.Len()+len(row)+3 <= maxComparisonReport
			if reportComplete {
				if index > 0 {
					report.WriteByte(',')
				}
				report.Write(row)
			}
		}
		if len(result.Paths) < 50 && len(change.Path) <= remainingPathBytes {
			result.Paths = append(result.Paths, path)
			remainingPathBytes -= len(change.Path)
		}
		switch change.Kind {
		case managedfiles.Added:
			result.Added++
		case managedfiles.Modified:
			result.Modified++
		case managedfiles.Removed:
			result.Removed++
		case managedfiles.Replaced:
			result.Replaced++
		}
	}
	if reportComplete {
		report.WriteString("]}")
		result.Report = report.Bytes()
	}
	return result, nil
}

// CompareFiles requests a read-only comparison with the site's registered snapshot.
func (c *Client) CompareFiles(ctx context.Context, siteID int64, path string) (FileComparison, error) {
	var result FileComparison
	err := c.call(ctx, comparisonRoute, request{SiteID: siteID, Path: path}, &result)
	return result, err
}
