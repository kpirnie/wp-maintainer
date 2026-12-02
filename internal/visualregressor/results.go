// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package visualregressor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
)

// Progress reports execution state and aggregate comparison counts.
type Progress struct {
	ID          uint64 `json:"id"`
	ProjectID   uint64 `json:"project_id"`
	Status      string `json:"status"`
	Total       int    `json:"total"`
	Done        int    `json:"done"`
	Passed      int    `json:"passed"`
	Warned      int    `json:"warned"`
	Failed      int    `json:"failed"`
	Errored     int    `json:"errored"`
	SpiderState string `json:"spider_status"`
}

// Active reports whether the deployment is still processing the run.
func (p Progress) Active() bool { return p.Status == "queued" || p.Status == "running" }

// Status reads an authorized run's current execution state.
func (c *Client) Status(ctx context.Context, id uint64) (Progress, error) {
	path, err := runPath(id)
	if err != nil {
		return Progress{}, err
	}
	var progress Progress
	err = c.json(ctx, http.MethodGet, path, "", &progress, http.StatusOK)
	if err != nil {
		return Progress{}, err
	}
	if err := progress.validate(id); err != nil {
		return Progress{}, err
	}
	return progress, nil
}

func (p Progress) validate(id uint64) error {
	if p.ID != id || p.ProjectID == 0 || p.Status == "" || p.Total < 0 || p.Done < 0 ||
		p.Passed < 0 || p.Warned < 0 || p.Failed < 0 || p.Errored < 0 {
		return errors.New("invalid Visual Regressor run progress")
	}
	return nil
}

// Flag accepts both JSON booleans and the binary integers emitted for SQL expressions.
type Flag bool

// UnmarshalJSON decodes a boolean or a 0/1 integer.
func (f *Flag) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "true", "1":
		*f = true
	case "false", "0":
		*f = false
	default:
		return errors.New("invalid Visual Regressor boolean")
	}
	return nil
}

// Comparison contains the safe metrics from a saved visual comparison.
type Comparison struct {
	ID            uint64   `json:"id"`
	PageID        *uint64  `json:"page_id"`
	PageName      string   `json:"page_name"`
	Verdict       string   `json:"verdict"`
	Difference    *float64 `json:"diff_ratio"`
	Padded        *float64 `json:"padded_ratio"`
	Threshold     *float64 `json:"threshold"`
	MissingLive   *int     `json:"missing_count_a"`
	MissingStage  *int     `json:"missing_count_b"`
	ManualPass    *Flag    `json:"manual_pass"`
	CaptureFailed *Flag    `json:"capture_error"`
}

// Finding describes one URL assessed by the comparative crawler.
type Finding struct {
	ID          uint64  `json:"id"`
	URL         *string `json:"url"`
	Environment string  `json:"environment"`
	Status      *int    `json:"status"`
	Depth       int     `json:"depth"`
	FetchFailed *Flag   `json:"fetch_error"`
}

type spiderPage struct {
	Outcome      string    `json:"outcome"`
	Incomplete   *bool     `json:"incomplete"`
	FindingCount *int      `json:"finding_count"`
	NextOffset   *int      `json:"next_offset"`
	Findings     []Finding `json:"findings"`
}

type resultPage struct {
	Progress
	Incomplete    *bool        `json:"incomplete"`
	Verdict       string       `json:"verdict"`
	CaptureErrors *int         `json:"capture_errors"`
	Spider        spiderPage   `json:"spider"`
	Comparisons   []Comparison `json:"comparisons"`
	NextOffset    *int         `json:"next_offset"`
}

// Result contains the fully paginated normalized outcome of a finished run.
type Result struct {
	Progress
	Verdict          string
	Incomplete       bool
	CaptureErrors    int
	SpiderOutcome    string
	SpiderIncomplete bool
	Comparisons      []Comparison
	Findings         []Finding
}

// Passed requires an explicit pass with complete comparison coverage.
func (r Result) Passed() bool {
	return r.Status == "complete" && r.Verdict == "pass" && !r.Incomplete && !r.SpiderIncomplete &&
		r.Total > 0 && r.Done == r.Total && len(r.Comparisons) == r.Total &&
		r.Progress.Passed == r.Total && r.Warned == 0 && r.Failed == 0 && r.Errored == 0 && r.CaptureErrors == 0
}

// Results collects both result streams and rejects changed or truncated coverage.
func (c *Client) Results(ctx context.Context, id uint64) (Result, error) {
	path, err := runPath(id)
	if err != nil {
		return Result{}, err
	}

	const limit = 100
	const maxRows = 10000
	var result Result
	var initial resultPage
	offset := 0
	var comparisonID, findingID uint64
	for range maxRows / limit {
		var page resultPage
		if err := c.json(ctx, http.MethodGet, path+"/results"+pageQuery(offset, limit), "", &page, http.StatusOK); err != nil {
			return Result{}, err
		}
		if err := page.validate(id, offset, limit, maxRows); err != nil {
			return Result{}, err
		}
		if offset == 0 {
			initial = page
			result.Progress = page.Progress
			result.Incomplete = *page.Incomplete
			result.Verdict = page.Verdict
			result.CaptureErrors = *page.CaptureErrors
			result.SpiderOutcome = page.Spider.Outcome
			result.SpiderIncomplete = page.Spider.Incomplete != nil && *page.Spider.Incomplete
		} else if !page.sameSummary(initial) {
			return Result{}, errors.New("Visual Regressor results changed during pagination")
		}

		for _, row := range page.Comparisons {
			if row.ID <= comparisonID || row.CaptureFailed == nil || row.Verdict == "" {
				return Result{}, errors.New("invalid or duplicated Visual Regressor comparison")
			}
			comparisonID = row.ID
			if *row.CaptureFailed {
				result.Incomplete = true
			}
			if row.Verdict != "pass" && result.Verdict == "pass" {
				result.Incomplete = true
			}
			result.Comparisons = append(result.Comparisons, row)
		}
		for _, row := range page.Spider.Findings {
			if row.ID <= findingID {
				return Result{}, errors.New("invalid or duplicated Visual Regressor crawler finding")
			}
			findingID = row.ID
			result.Findings = append(result.Findings, row)
		}
		if page.NextOffset == nil && page.Spider.NextOffset == nil {
			if len(result.Comparisons) != result.Done || len(result.Findings) != *page.Spider.FindingCount {
				return Result{}, errors.New("incomplete Visual Regressor result pagination")
			}
			return result, nil
		}
		offset += limit
	}
	return Result{}, errors.New("Visual Regressor results exceeded their pagination limit")
}

func (p resultPage) validate(id uint64, offset, limit, maxRows int) error {
	if err := p.Progress.validate(id); err != nil {
		return err
	}
	if p.Progress.Active() || p.Incomplete == nil || p.CaptureErrors == nil || *p.CaptureErrors < 0 ||
		p.Spider.FindingCount == nil || *p.Spider.FindingCount < 0 || *p.Spider.FindingCount > maxRows ||
		p.Done > maxRows || !expectedPage(p.Done, len(p.Comparisons), offset, limit, p.NextOffset) ||
		!expectedPage(*p.Spider.FindingCount, len(p.Spider.Findings), offset, limit, p.Spider.NextOffset) ||
		!validCursor(p.NextOffset, offset, limit) || !validCursor(p.Spider.NextOffset, offset, limit) {
		return errors.New("invalid Visual Regressor result metadata")
	}
	switch p.Verdict {
	case "pass", "warn", "fail", "incomplete":
		return nil
	default:
		return errors.New("unknown Visual Regressor result verdict")
	}
}

func (p resultPage) sameSummary(other resultPage) bool {
	return p.Progress == other.Progress && p.Verdict == other.Verdict && *p.Incomplete == *other.Incomplete &&
		*p.CaptureErrors == *other.CaptureErrors && p.Spider.Outcome == other.Spider.Outcome &&
		equalOptional(p.Spider.Incomplete, other.Spider.Incomplete) &&
		*p.Spider.FindingCount == *other.Spider.FindingCount
}

func expectedPage(total, size, offset, limit int, next *int) bool {
	return size == min(limit, max(0, total-offset)) && (next != nil) == (total > offset+limit)
}

func equalOptional[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// DownloadReport streams an existing provider PDF. The caller must discard the destination on failure.
func (c *Client) DownloadReport(ctx context.Context, id uint64, destination io.Writer) error {
	path, err := runPath(id)
	if err != nil {
		return err
	}
	resp, err := c.request(ctx, http.MethodGet, path+"/report", "", "application/pdf")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return apiError(resp)
	}
	const maxBytes = 32 * 1024 * 1024
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if contentType != "application/pdf" || resp.ContentLength > maxBytes {
		return errors.New("invalid Visual Regressor PDF response")
	}
	var signature [5]byte
	if _, err := io.ReadFull(resp.Body, signature[:]); err != nil || !bytes.Equal(signature[:], []byte("%PDF-")) {
		return errors.New("invalid Visual Regressor PDF header")
	}
	reader := io.MultiReader(bytes.NewReader(signature[:]), resp.Body)
	n, err := io.Copy(destination, io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return fmt.Errorf("write Visual Regressor PDF: %w", err)
	}
	if n > maxBytes {
		return errors.New("Visual Regressor PDF exceeded its size limit")
	}
	return nil
}

func runPath(id uint64) (string, error) {
	if id == 0 {
		return "", errors.New("Visual Regressor run ID is required")
	}
	return "/runs/" + strconv.FormatUint(id, 10), nil
}
