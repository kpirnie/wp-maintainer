// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/kpirnie/wp-maintainer/internal/workflow"
)

var publicComponentEntry = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}(/[a-zA-Z0-9][a-zA-Z0-9._-]{0,127})?$`)
var publicComponentVersion = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}$`)

func observePublicComponentOffers(ctx context.Context, kind string, components []Component, versions []workflow.InstalledVersion) workflow.PublicComponentOfferState {
	const maxEntries = 100
	type requestVersion struct {
		Version string `json:"Version"`
	}
	entries := make(map[string]requestVersion)
	for _, component := range components {
		if len(entries) == maxEntries {
			break
		}
		if component.UpdateURI == "" && publicComponentEntry.MatchString(component.Entry) && publicComponentVersion.MatchString(component.Version) {
			entries[component.Entry] = requestVersion{Version: component.Version}
		}
	}
	if len(entries) == 0 {
		return workflow.PublicComponentOfferSkipped
	}

	var active any = ""
	if kind == "plugins" {
		active = []string{}
	}
	payload, err := json.Marshal(map[string]any{kind: entries, "active": active})
	if err != nil {
		return workflow.PublicComponentOfferUnavailable
	}
	form := url.Values{kind: {string(payload)}, "locale": {`["en_US"]`}}
	endpoint := "https://api.wordpress.org/" + kind + "/update-check/1.1/"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return workflow.PublicComponentOfferUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := publicOffersClient.Do(req)
	if err != nil {
		return workflow.PublicComponentOfferUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return workflow.PublicComponentOfferUnavailable
	}

	const outputLimit = 256 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, outputLimit+1))
	if err != nil || len(data) > outputLimit {
		return workflow.PublicComponentOfferUnavailable
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(data, &result); err != nil {
		return workflow.PublicComponentOfferUnavailable
	}
	if bytes.Equal(bytes.TrimSpace(result[kind]), []byte("[]")) {
		return workflow.PublicComponentOfferChecked
	}
	var matches map[string]struct {
		Version string `json:"new_version"`
	}
	if err := json.Unmarshal(result[kind], &matches); err != nil || matches == nil {
		return workflow.PublicComponentOfferUnavailable
	}
	for i := range versions {
		entry := versions[i].Entry
		if _, submitted := entries[entry]; submitted && publicComponentVersion.MatchString(matches[entry].Version) {
			versions[i].PublicOfferVersion = matches[entry].Version
		}
	}
	return workflow.PublicComponentOfferChecked
}
