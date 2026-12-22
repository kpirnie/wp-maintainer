// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package wordpress

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

const coreOffersEndpoint = "https://api.wordpress.org/core/version-check/1.7/"

var numericCoreVersion = regexp.MustCompile(`^[0-9]{1,5}[.][0-9]{1,5}([.][0-9]{1,5})?$`)

var publicOffersClient = &http.Client{
	Timeout: 4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func observePublicCoreOffer(ctx context.Context, installed string) (state, version string) {
	if !numericCoreVersion.MatchString(installed) {
		return "unavailable", ""
	}
	query := url.Values{"version": {installed}, "locale": {"en_US"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coreOffersEndpoint+"?"+query.Encode(), nil)
	if err != nil {
		return "unavailable", ""
	}
	req.Header.Set("Accept", "application/json")
	resp, err := publicOffersClient.Do(req)
	if err != nil {
		return "unavailable", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "unavailable", ""
	}
	state, version, err = parsePublicCoreOffers(resp.Body)
	if err != nil {
		return "unavailable", ""
	}
	return state, version
}

func parsePublicCoreOffers(reader io.Reader) (state, version string, err error) {
	const sizeLimit = 256 << 10
	body := io.LimitedReader{R: reader, N: sizeLimit + 1}
	data, err := io.ReadAll(&body)
	if err != nil || len(data) > sizeLimit {
		return "", "", errors.New("public core offer response could not be read")
	}
	var result struct {
		Offers []struct {
			Response string `json:"response"`
			Current  string `json:"current"`
			Locale   string `json:"locale"`
		} `json:"offers"`
	}
	if err := json.Unmarshal(data, &result); err != nil || result.Offers == nil {
		return "", "", errors.New("invalid public core offer response")
	}
	for _, offer := range result.Offers {
		if offer.Locale == "en_US" && offer.Response == "upgrade" {
			if !numericCoreVersion.MatchString(offer.Current) {
				return "", "", errors.New("invalid public core offer version")
			}
			return "offered", offer.Current, nil
		}
	}
	return "no_offer", "", nil
}
