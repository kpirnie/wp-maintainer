// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const gitRoute = "/v1/git/preflight"

// Site binds an application site and path to a dedicated host checkout.
type Site struct {
	ID          int64  `json:"id"`
	Application string `json:"application_path"`
	Host        string `json:"host_path"`
}

type request struct {
	SiteID int64  `json:"site_id"`
	Path   string `json:"path"`
}

// ReadToken reads a private 32-byte credential shared by the broker and primary process.
func ReadToken(name string) (string, error) {
	info, err := os.Stat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != 32 {
		return "", errors.New("broker token must be a private 32-byte file")
	}
	file, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 || opened.Size() != 32 {
		return "", errors.New("broker token changed while opening")
	}
	var token [32]byte
	defer clear(token[:])
	if _, err := io.ReadFull(file, token[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(token[:]), nil
}

// Handler serves only the authenticated and allowlisted local Git operation.
func Handler(engine Engine, sites []Site, token string) (http.Handler, error) {
	if len(token) != 43 {
		return nil, errors.New("invalid broker token")
	}
	registered := make(map[int64]Site, len(sites))
	for _, site := range sites {
		if site.ID <= 0 || !filepath.IsAbs(site.Application) || filepath.Clean(site.Application) != site.Application {
			return nil, errors.New("invalid broker site registration")
		}
		if _, exists := registered[site.ID]; exists {
			return nil, errors.New("duplicate broker site registration")
		}
		if err := safeWorkspace(site.Host); err != nil {
			return nil, fmt.Errorf("validate broker site %d: %w", site.ID, err)
		}
		for _, previous := range registered {
			if overlap(site.Host, previous.Host) || overlap(site.Application, previous.Application) {
				return nil, errors.New("overlapping broker site registrations")
			}
		}
		registered[site.ID] = site
	}

	slots := make(chan struct{}, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+gitRoute, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		var input request
		if err := decode(http.MaxBytesReader(w, r.Body, 8192), &input); err != nil {
			http.Error(w, "Invalid checkout request", http.StatusBadRequest)
			return
		}
		site, exists := registered[input.SiteID]
		if !exists || site.Application != input.Path {
			http.Error(w, "Checkout is outside the broker allowlist", http.StatusForbidden)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "Broker is busy", http.StatusServiceUnavailable)
			return
		}
		state, err := engine.Preflight(r.Context(), site.Host)
		if err != nil {
			log.Printf("broker Git preflight for site %d: %v", site.ID, err)
			http.Error(w, "Isolated Git preflight failed", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(state); err != nil {
			log.Printf("write broker Git response: %v", err)
		}
	})
	return mux, nil
}

func overlap(a, b string) bool {
	if a == b {
		return true
	}
	rel, err := filepath.Rel(a, b)
	if err == nil && filepath.IsLocal(rel) {
		return true
	}
	rel, err = filepath.Rel(b, a)
	return err == nil && filepath.IsLocal(rel)
}

func decode(r io.Reader, target any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected additional JSON input")
	}
	return nil
}

// Client requests isolated operations through the broker's Unix socket.
type Client struct {
	http  *http.Client
	token string
}

// NewClient configures a broker transport with no TCP or proxy fallback.
func NewClient(socket, token string) *Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:          2,
		IdleConnTimeout:       15 * time.Second,
		ResponseHeaderTimeout: 75 * time.Second,
	}
	return &Client{http: &http.Client{
		Transport: transport,
		Timeout:   80 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, token: token}
}

// Preflight requests the broker's fixed operation for a registered site and path.
func (c *Client) Preflight(ctx context.Context, siteID int64, path string) (Checkout, error) {
	data, err := json.Marshal(request{SiteID: siteID, Path: path})
	if err != nil {
		return Checkout{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://broker"+gitRoute, bytes.NewReader(data))
	if err != nil {
		return Checkout{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(req)
	if err != nil {
		return Checkout{}, fmt.Errorf("request Git preflight: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Checkout{}, fmt.Errorf("broker returned HTTP %d", response.StatusCode)
	}
	var state Checkout
	if err := decode(io.LimitReader(response.Body, 8192), &state); err != nil {
		return Checkout{}, fmt.Errorf("decode Git preflight: %w", err)
	}
	return state, nil
}
