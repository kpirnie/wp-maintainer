// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package visualregressor

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrAssociation indicates that a project does not match the requested site environments.
var ErrAssociation = errors.New("Visual Regressor project URLs do not match the site")

var idempotencyKey = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
var errorCode = regexp.MustCompile(`^[a-z0-9_]{1,80}$`)

const maxJSON = 2 * 1024 * 1024

// Client talks to one configured HTTPS Visual Regressor deployment.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// HTTPError contains a bounded provider error and any Retry-After information.
type HTTPError struct {
	Status     int
	Code       string
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("Visual Regressor returned HTTP %d", e.Status)
	}
	return fmt.Sprintf("Visual Regressor returned HTTP %d (%s)", e.Status, e.Code)
}

// New configures a direct TLS-verified API client with redirects disabled.
func New(endpoint, token string, roots *x509.CertPool) (*Client, error) {
	parsed, err := url.Parse(strings.TrimSuffix(endpoint, "/"))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.Opaque != "" || parsed.Path != "" || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("Visual Regressor endpoint must be an HTTPS origin")
	}
	if len(token) < 1 || len(token) > 4096 || strings.IndexFunc(token, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0 {
		return nil, errors.New("invalid Visual Regressor bearer token")
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   2,
		MaxConnsPerHost:       4,
	}
	return &Client{base: "https://" + parsed.Host + "/api/v1", token: token, http: &http.Client{
		Transport: transport,
		Timeout:   45 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

// Endpoint identifies the configured API for saved run receipts.
func (c *Client) Endpoint() string { return c.base }

// Project identifies a saved association the token can access.
type Project struct {
	ID         uint64  `json:"id"`
	Name       string  `json:"name"`
	Production *string `json:"production_url"`
	Staging    *string `json:"staging_url"`
}

// ProjectPage contains a bounded page of authorized project associations.
type ProjectPage struct {
	Projects   []Project `json:"projects"`
	NextOffset *int      `json:"next_offset"`
}

// Projects returns a bounded page of projects visible to the configured token.
func (c *Client) Projects(ctx context.Context, offset, limit int) (ProjectPage, error) {
	if err := validPage(offset, limit); err != nil {
		return ProjectPage{}, err
	}
	var page ProjectPage
	err := c.json(ctx, http.MethodGet, "/projects"+pageQuery(offset, limit), "", &page, http.StatusOK)
	if err != nil {
		return ProjectPage{}, err
	}
	if len(page.Projects) > limit || !validCursor(page.NextOffset, offset, limit) ||
		(page.NextOffset != nil && len(page.Projects) != limit) {
		return ProjectPage{}, errors.New("invalid Visual Regressor project pagination")
	}
	return page, nil
}

// Booking is the receipt for one idempotent run request.
type Booking struct {
	ID        uint64 `json:"id"`
	ProjectID uint64 `json:"project_id"`
	Status    string `json:"status"`
}

// Start verifies the saved URL association, then submits the project using a caller-persisted request key.
func (c *Client) Start(ctx context.Context, projectID uint64, liveURL, stagingURL, key string) (Booking, error) {
	if projectID == 0 || !idempotencyKey.MatchString(key) {
		return Booking{}, errors.New("Visual Regressor requires a project and valid idempotency key")
	}
	live, okLive := association(liveURL)
	stage, okStage := association(stagingURL)
	if !okLive || !okStage || live == stage {
		return Booking{}, ErrAssociation
	}

	project, err := c.project(ctx, projectID)
	if err != nil {
		return Booking{}, err
	}
	if !matchesAssociation(project, live, stage) {
		return Booking{}, ErrAssociation
	}
	return c.book(ctx, projectID, key)
}

// ProjectForSite finds the one authorized project that matches both saved URLs.
func (c *Client) ProjectForSite(ctx context.Context, liveURL, stagingURL string) (Project, error) {
	live, liveOK := association(liveURL)
	stage, stageOK := association(stagingURL)
	if !liveOK || !stageOK || live == stage {
		return Project{}, ErrAssociation
	}
	var match Project
	offset := 0
	for range 100 {
		page, err := c.Projects(ctx, offset, 100)
		if err != nil {
			return Project{}, err
		}
		for _, project := range page.Projects {
			if !matchesAssociation(project, live, stage) {
				continue
			}
			if project.ID == 0 || match.ID != 0 {
				return Project{}, fmt.Errorf("%w: expected exactly one matching project", ErrAssociation)
			}
			match = project
		}
		if page.NextOffset == nil {
			if match.ID == 0 {
				return Project{}, ErrAssociation
			}
			return match, nil
		}
		offset = *page.NextOffset
	}
	return Project{}, errors.New("Visual Regressor project search exceeded its page limit")
}

func matchesAssociation(project Project, live, stage string) bool {
	if project.Production == nil || project.Staging == nil {
		return false
	}
	production, prodOK := association(*project.Production)
	staging, stageOK := association(*project.Staging)
	return prodOK && stageOK && production == live && staging == stage
}

func (c *Client) book(ctx context.Context, projectID uint64, key string) (Booking, error) {
	var booking Booking
	err := c.json(ctx, http.MethodPost, "/projects/"+strconv.FormatUint(projectID, 10)+"/run", key,
		&booking, http.StatusAccepted, http.StatusOK)
	if err != nil {
		return Booking{}, err
	}
	if booking.ID == 0 || booking.ProjectID != projectID || booking.Status == "" {
		return Booking{}, errors.New("invalid Visual Regressor booking receipt")
	}
	return booking, nil
}

func (c *Client) project(ctx context.Context, id uint64) (Project, error) {
	offset := 0
	for range 100 {
		page, err := c.Projects(ctx, offset, 100)
		if err != nil {
			return Project{}, err
		}
		for _, project := range page.Projects {
			if project.ID == id {
				return project, nil
			}
		}
		if page.NextOffset == nil {
			return Project{}, ErrAssociation
		}
		offset = *page.NextOffset
	}
	return Project{}, errors.New("Visual Regressor project search exceeded its page limit")
}

func association(value string) (string, bool) {
	parsed, err := url.Parse(value)
	if err != nil || value == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") ||
		parsed.Hostname() == "" || parsed.User != nil || parsed.Opaque != "" || parsed.RawPath != "" ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	port := parsed.Port()
	if port == "" {
		port = "80"
		if parsed.Scheme == "https" {
			port = "443"
		}
	} else {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return "", false
		}
		port = strconv.Itoa(number)
	}
	return parsed.Scheme + "://" + net.JoinHostPort(host, port) + strings.TrimRight(parsed.EscapedPath(), "/"), true
}

func (c *Client) request(ctx context.Context, method, path, key, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	return c.http.Do(req)
}

func (c *Client) json(ctx context.Context, method, path, key string, out any, allowed ...int) error {
	response, err := c.request(ctx, method, path, key, "application/json")
	if err != nil {
		return fmt.Errorf("request Visual Regressor: %w", err)
	}
	defer response.Body.Close()
	for _, status := range allowed {
		if response.StatusCode == status {
			data, err := io.ReadAll(io.LimitReader(response.Body, maxJSON+1))
			if err != nil {
				return err
			}
			if len(data) > maxJSON {
				return errors.New("Visual Regressor response exceeded its JSON limit")
			}
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("decode Visual Regressor JSON: %w", err)
			}
			return nil
		}
	}
	return apiError(response)
}

func apiError(response *http.Response) error {
	var body struct {
		Code string `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 8192))
	_ = json.NewDecoder(bytes.NewReader(raw)).Decode(&body)
	if !errorCode.MatchString(body.Code) {
		body.Code = ""
	}
	var retry time.Duration
	value := response.Header.Get("Retry-After")
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		retry = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		retry = max(0, time.Until(at))
	}
	return &HTTPError{Status: response.StatusCode, Code: body.Code, RetryAfter: retry}
}

func validPage(offset, limit int) error {
	if offset < 0 || offset > (1<<31)-101 || limit < 1 || limit > 100 {
		return errors.New("invalid Visual Regressor pagination")
	}
	return nil
}

func validCursor(cursor *int, offset, limit int) bool {
	return cursor == nil || *cursor == offset+limit
}

func pageQuery(offset, limit int) string {
	return "?offset=" + strconv.Itoa(offset) + "&limit=" + strconv.Itoa(limit)
}
