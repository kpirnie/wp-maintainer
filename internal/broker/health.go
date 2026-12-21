// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const healthRoute = "/v1/sites/health"
const deploymentRevisionHeader = "X-WP-Maintainer-Revision"

// ErrHealthURLMismatch indicates that a saved URL does not match the broker registration.
var ErrHealthURLMismatch = errors.New("saved site URL differs from the registered health endpoint")

// HealthEndpoint registers one exact URL and pinned address for a site health probe.
type HealthEndpoint struct {
	URL            string `json:"url"`
	Address        string `json:"address"`
	CAFile         string `json:"ca_file,omitempty"`
	Username       string `json:"username,omitempty"`
	PasswordFile   string `json:"password_file,omitempty"`
	ReportRevision bool   `json:"report_revision,omitempty"`
}

// HealthResult reports whether a registered endpoint returned a successful HTTP response.
type HealthResult struct {
	Configured      bool   `json:"configured"`
	Status          int    `json:"status,omitempty"`
	Healthy         bool   `json:"healthy"`
	ReportsRevision bool   `json:"reports_revision,omitempty"`
	Revision        string `json:"revision,omitempty"`
}

type healthRequest struct {
	request
	Scope            string `json:"scope"`
	URL              string `json:"url"`
	RegistrationOnly bool   `json:"registration_only,omitempty"`
}
type healthProbe struct {
	url            string
	http           *http.Client
	username       string
	passwordFile   string
	reportRevision bool
}

func validHealthScope(scope string) bool {
	return scope == "local" || scope == "public" || scope == "production"
}

func healthURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Opaque != "" || u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(u.Path, "\\\r\n\x00") {
		return nil, errors.New("health endpoint requires an exact HTTP(S) URL without credentials, query, or fragment")
	}
	if u.Path == "" {
		u.Path = "/"
	}
	clean := strings.TrimSuffix(u.Path, "/")
	if clean != "" && path.Clean(clean) != clean {
		return nil, errors.New("health endpoint requires a canonical path")
	}
	port := u.Port()
	if port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, errors.New("invalid health endpoint port")
		}
	}
	u.Host = strings.ToLower(u.Host)
	return u, nil
}

func newHealthProbe(scope string, endpoint HealthEndpoint) (*healthProbe, error) {
	u, err := healthURL(endpoint.URL)
	if err != nil {
		return nil, err
	}
	if !validHealthScope(scope) || (endpoint.CAFile != "" && u.Scheme != "https") {
		return nil, errors.New("invalid health scope or TLS configuration")
	}
	if (endpoint.Username == "") != (endpoint.PasswordFile == "") || len(endpoint.Username) > 128 ||
		strings.ContainsAny(endpoint.Username, ":\r\n\x00") {
		return nil, errors.New("health Basic Auth requires a valid username and password file")
	}
	if endpoint.PasswordFile != "" && (u.Scheme != "https" || !filepath.IsAbs(endpoint.PasswordFile) ||
		filepath.Clean(endpoint.PasswordFile) != endpoint.PasswordFile) {
		return nil, errors.New("health Basic Auth requires HTTPS and a canonical absolute password file path")
	}
	if endpoint.ReportRevision && u.Scheme != "https" {
		return nil, errors.New("deployment revision reporting requires HTTPS")
	}
	ip, err := netip.ParseAddr(endpoint.Address)
	if err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
		return nil, errors.New("health endpoint requires an explicit unicast IP address")
	}
	var roots *x509.CertPool
	if endpoint.CAFile != "" {
		pem, err := readGitCA(endpoint.CAFile)
		if err != nil {
			return nil, err
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("health CA file has no valid certificates")
		}
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	expected := net.JoinHostPort(u.Hostname(), port)
	target := net.JoinHostPort(ip.String(), port)
	dialer := net.Dialer{Timeout: 3 * time.Second}
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				// The saved URL supplies the Host and TLS name, while the registry controls where it can dial.
				if address != expected {
					return nil, errors.New("health request destination differs from the registered endpoint")
				}
				return dialer.DialContext(ctx, network, target)
			},
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 32768,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &healthProbe{url: u.String(), http: client, username: endpoint.Username, passwordFile: endpoint.PasswordFile, reportRevision: endpoint.ReportRevision}, nil
}

func (p *healthProbe) check(ctx context.Context, configured string) (HealthResult, error) {
	if !p.matches(configured) {
		return HealthResult{}, ErrHealthURLMismatch
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return HealthResult{}, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	if p.passwordFile != "" {
		// URL matching, the pinned IP, and disabled redirects keep credentials with the registered HTTPS endpoint.
		password, err := readPrivateCredential(p.passwordFile, 32)
		if err != nil {
			return HealthResult{}, err
		}
		defer clear(password)
		req.SetBasicAuth(p.username, string(password))
	}
	resp, err := p.http.Do(req)
	result := HealthResult{Configured: true, ReportsRevision: p.reportRevision}
	if err != nil {
		return result, nil
	}
	resp.Body.Close()
	result.Status = resp.StatusCode
	result.Healthy = result.Status >= 200 && result.Status < 300
	if result.Healthy && p.reportRevision {
		// Only a single complete object ID is accepted from the trusted HTTPS endpoint.
		if values := resp.Header.Values(deploymentRevisionHeader); len(values) == 1 && validObjectID(values[0]) {
			result.Revision = strings.ToLower(values[0])
		}
	}
	return result, nil
}

func (p *healthProbe) matches(configured string) bool {
	u, err := healthURL(configured)
	return err == nil && u.String() == p.url
}

// HealthRegistration checks the broker registration without making an HTTP request to the site.
func (c *Client) HealthRegistration(ctx context.Context, siteID int64, workspace, scope, siteURL string) (HealthResult, error) {
	var result HealthResult
	err := c.call(ctx, healthRoute, healthRequest{
		request: request{SiteID: siteID, Path: workspace}, Scope: scope, URL: siteURL, RegistrationOnly: true,
	}, &result)
	return result, err
}

// CheckHealth requests a pinned probe for one configured site environment.
func (c *Client) CheckHealth(ctx context.Context, siteID int64, workspace, scope, siteURL string) (HealthResult, error) {
	var result HealthResult
	err := c.call(ctx, healthRoute, healthRequest{request: request{SiteID: siteID, Path: workspace}, Scope: scope, URL: siteURL}, &result)
	if err == responseStatusError(http.StatusConflict) {
		return result, ErrHealthURLMismatch
	}
	return result, err
}
