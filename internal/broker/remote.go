// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const refsRoute = "/v1/git/refs"
const maxAdvertisement = 4 * 1024 * 1024

var gitRefName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,127}$`)
var gitRemoteName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// Remote binds an optional Git HTTPS endpoint to an operator-approved address.
type Remote struct {
	CAFile           string `json:"ca_file,omitempty"`
	ReviewPrefix     string `json:"review_prefix,omitempty"`
	PublishTokenFile string `json:"publish_token_file,omitempty"`
	URL              string `json:"url"`
	Address          string `json:"address"`
	Username         string `json:"username,omitempty"`
	TokenFile        string `json:"token_file,omitempty"`
}

// RefCheck shows the advertised commits for the requested branch heads.
type RefCheck struct {
	updatesHead   string
	Failed        bool   `json:"failed,omitempty"`
	LocalUpdates  string `json:"local_updates,omitempty"`
	RemoteUpdates string `json:"remote_updates,omitempty"`
	Relation      string `json:"relation,omitempty"`
	Configured    bool   `json:"configured"`
	Production    string `json:"production,omitempty"`
	Staging       string `json:"staging,omitempty"`
}

type refRequest struct {
	Updates   string `json:"updates,omitempty"`
	LocalHead string `json:"local_head,omitempty"`
	request
	Remote     string `json:"remote"`
	Production string `json:"production"`
	Staging    string `json:"staging"`
}

type remoteProbe struct {
	caPEM                          []byte
	repo                           *url.URL
	target                         string
	http                           *http.Client
	username, tokenFile            string
	reviewPrefix, publishTokenFile string
}

func makeRemoteProbe(remote Remote) (*remoteProbe, error) {
	repo, err := gitRepositoryURL(remote.URL)
	if err != nil {
		return nil, err
	}
	address, err := netip.ParseAddr(remote.Address)
	if err != nil || address.Zone() != "" || address.IsUnspecified() || address.IsMulticast() || address.IsLinkLocalUnicast() {
		return nil, errors.New("Git remote requires an explicit unicast IP address")
	}
	if (remote.Username == "") != (remote.TokenFile == "") || strings.ContainsAny(remote.Username, ":\r\n") ||
		len(remote.Username) > 128 || remote.TokenFile != "" && !filepath.IsAbs(remote.TokenFile) {
		return nil, errors.New("Git remote credentials require a username and absolute token file path")
	}

	if (remote.ReviewPrefix == "") != (remote.PublishTokenFile == "") ||
		(remote.ReviewPrefix != "" && (!validBranch(remote.ReviewPrefix) || !filepath.IsAbs(remote.PublishTokenFile) || remote.Username == "")) {
		return nil, errors.New("review publishing requires a branch prefix, username, and absolute write-token file path")
	}
	var roots *x509.CertPool
	var caPEM []byte
	if remote.CAFile != "" {
		caPEM, err = readGitCA(remote.CAFile)
		if err != nil {
			return nil, err
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("Git CA file has no valid certificates")
		}
	}
	port := repo.Port()
	if port == "" {
		port = "443"
	}
	authority := net.JoinHostPort(repo.Hostname(), port)
	target := net.JoinHostPort(address.String(), port)
	dialer := net.Dialer{Timeout: 5 * time.Second}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
			DialContext: func(ctx context.Context, network, host string) (net.Conn, error) {
				// Connect only to the registered IP. TLS still validates the approved URL hostname.
				if host != authority {
					return nil, errors.New("Git HTTPS address is outside the approved endpoint")
				}
				return dialer.DialContext(ctx, network, target)
			},
			DisableKeepAlives:      true,
			DisableCompression:     true,
			TLSHandshakeTimeout:    5 * time.Second,
			ResponseHeaderTimeout:  10 * time.Second,
			MaxResponseHeaderBytes: 32 * 1024,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &remoteProbe{repo: repo, caPEM: caPEM, target: target, http: client, username: remote.Username, tokenFile: remote.TokenFile, reviewPrefix: remote.ReviewPrefix, publishTokenFile: remote.PublishTokenFile}, nil
}

func readGitCA(name string) ([]byte, error) {
	if !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return nil, errors.New("Git CA requires a canonical absolute file path")
	}
	file, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("could not open Git CA file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1<<20 {
		return nil, errors.New("Git CA must be a bounded regular file")
	}
	value, err := io.ReadAll(io.LimitReader(file, 1<<20+1))
	if err != nil || int64(len(value)) != info.Size() {
		return nil, errors.New("could not read Git CA file")
	}
	return value, nil
}

func gitRepositoryURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(u.Path, "\\\r\n\x00") {
		return nil, errors.New("Git repository must be an HTTPS URL without credentials, queries, or fragments")
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	if u.Path == "" || path.Clean(u.Path) != u.Path {
		return nil, errors.New("Git repository requires a canonical repository path")
	}
	if port := u.Port(); port != "" {
		num, err := strconv.Atoi(port)
		if err != nil || num < 1 || num > 65535 {
			return nil, errors.New("invalid Git HTTPS port")
		}
		if num == 443 {
			u.Host = u.Hostname()
			if strings.Contains(u.Host, ":") {
				u.Host = "[" + u.Host + "]"
			}
		}
	}
	u.Host = strings.ToLower(u.Host)
	return u, nil
}

func validBranches(production, staging string) bool {
	return production != staging && validBranch(production) && validBranch(staging)
}

func validBranch(name string) bool {
	if !gitRefName.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func refsCollide(candidate, existing string) bool {
	return candidate == existing || strings.HasPrefix(candidate, existing+"/") || strings.HasPrefix(existing, candidate+"/")
}

func validUpdatesBranch(branch string) bool {
	if branch == "" {
		return true
	}
	separator := strings.LastIndexByte(branch, '/')
	if separator < 1 || len(branch)-separator != 9 || !validBranch(branch[:separator]) {
		return false
	}
	_, err := time.Parse("01022006", branch[separator+1:])
	return err == nil
}

func (p *remoteProbe) check(ctx context.Context, e Engine, workspace string, input refRequest) (RefCheck, error) {
	remoteURL, err := e.remoteURL(ctx, workspace, input.Remote)
	if err != nil {
		return RefCheck{}, err
	}
	configured, err := gitRepositoryURL(remoteURL)
	if err != nil || configured.String() != p.repo.String() {
		return RefCheck{}, errors.New("checkout remote does not match its approved HTTPS repository")
	}

	endpoint := *p.repo
	endpoint.Path += "/info/refs"
	endpoint.RawQuery = "service=git-upload-pack"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return RefCheck{}, err
	}
	req.Header.Set("Accept", "application/x-git-upload-pack-advertisement")
	req.Header.Set("Cache-Control", "no-cache")
	if p.tokenFile != "" {
		token, err := readGitToken(p.tokenFile)
		if err != nil {
			return RefCheck{}, err
		}
		defer clear(token)
		req.SetBasicAuth(p.username, string(token))
	}

	resp, err := p.http.Do(req)
	if err != nil {
		return RefCheck{}, errors.New("Git HTTPS request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return RefCheck{}, fmt.Errorf("Git HTTPS endpoint returned HTTP %d", resp.StatusCode)
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/x-git-upload-pack-advertisement" {
		return RefCheck{}, errors.New("Git HTTPS endpoint did not provide a smart ref advertisement")
	}
	if resp.ContentLength > maxAdvertisement {
		return RefCheck{}, errors.New("Git ref advertisement exceeds its size limit")
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxAdvertisement + 1}
	result, err := readAdvertisement(bufio.NewReader(limited), input.Production, input.Staging, input.Updates)
	if limited.N == 0 {
		return RefCheck{}, errors.New("Git ref advertisement exceeds its size limit")
	}
	if err == nil && input.LocalHead != "" && result.Staging != "" {
		result.Relation = e.stagingRelation(ctx, workspace, input.LocalHead, result.Staging)
	}
	return result, err
}

func readGitToken(name string) ([]byte, error) {
	value, err := readPrivateCredential(name, 33)
	if err != nil {
		return nil, fmt.Errorf("read Git credential: %w", err)
	}
	return value, nil
}

func readPrivateCredential(name string, firstPrintable rune) ([]byte, error) {
	file, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("could not open credential file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("credential file must be regular and private")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (owner.Uid != 0 && int(owner.Uid) != os.Geteuid()) {
		return nil, errors.New("credential file owner is not trusted")
	}
	value, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(value) > 4096 {
		clear(value)
		return nil, errors.New("could not read credential")
	}
	token := bytes.TrimRight(value, "\r\n")
	if len(token) == 0 || bytes.IndexFunc(token, func(r rune) bool { return r < firstPrintable || r > 126 }) >= 0 {
		clear(value)
		return nil, errors.New("invalid credential")
	}
	return token, nil
}

func readAdvertisement(r *bufio.Reader, production, staging, updates string) (RefCheck, error) {
	p, err := readPacket(r)
	if err != nil || p != "# service=git-upload-pack\n" {
		return RefCheck{}, errors.New("invalid Git ref advertisement header")
	}
	p, err = readPacket(r)
	if err != nil || p != "" {
		return RefCheck{}, errors.New("invalid Git ref advertisement separator")
	}
	refs := RefCheck{Configured: true}
	if updates != "" {
		refs.RemoteUpdates = "clear"
	}
	for index := 0; ; index++ {
		packet, err := readPacket(r)
		if err != nil {
			return RefCheck{}, err
		}
		if packet == "" {
			if _, err := r.Peek(1); err != io.EOF {
				return RefCheck{}, errors.New("unexpected data after Git refs")
			}
			return refs, nil
		}
		if index == 0 && packet == "version 1\n" {
			continue
		}
		record, _, _ := strings.Cut(strings.TrimSuffix(packet, "\n"), "\x00")
		object, name, ok := strings.Cut(record, " ")
		if !ok || !validObjectID(object) {
			return RefCheck{}, errors.New("invalid Git ref advertisement record")
		}
		if updates != "" && refsCollide("refs/heads/"+updates, name) {
			if strings.Trim(object, "0") == "" {
				return RefCheck{}, errors.New("invalid conflicting Git branch advertisement")
			}
			refs.RemoteUpdates = "exists"
			if name == "refs/heads/"+updates {
				if refs.updatesHead != "" {
					return RefCheck{}, errors.New("duplicate updates branch advertisement")
				}
				refs.updatesHead = object
			}
		}
		var target *string
		switch name {
		case "refs/heads/" + production:
			target = &refs.Production
		case "refs/heads/" + staging:
			target = &refs.Staging
		}
		if target != nil {
			if *target != "" || strings.Trim(object, "0") == "" {
				return RefCheck{}, errors.New("invalid or repeated Git branch advertisement")
			}
			*target = object
		}
	}
}

func validObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func readPacket(r io.Reader) (string, error) {
	var length [4]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return "", errors.New("truncated Git ref advertisement")
	}
	size, err := strconv.ParseUint(string(length[:]), 16, 16)
	if err != nil || (size != 0 && (size < 5 || size > 65520)) {
		return "", errors.New("invalid Git packet size")
	}
	if size == 0 {
		return "", nil
	}
	payload := make([]byte, int(size)-4)
	if _, err := io.ReadFull(r, payload); err != nil {
		return "", errors.New("truncated Git packet")
	}
	return string(payload), nil
}
