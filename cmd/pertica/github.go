// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// GitHub's REST API as an issueSource: one listing of all issues (open and
// closed, pull requests included) per repository, 100 per page, at most
// maxIssuePages pages, each call under its own timeout. The token comes from
// GITHUB_TOKEN, else from `gh auth token`; it is sent as a header and never
// printed or logged.

const (
	githubAPI      = "https://api.github.com"
	maxIssuePages  = 100
	maxPageBytes   = 32 << 20
	perCallTimeout = 30 * time.Second
	ghTokenTimeout = 10 * time.Second
)

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

type githubSource struct {
	base     string
	token    string
	client   *http.Client
	maxPages int
}

func newGitHubSource(ctx context.Context) (githubSource, error) {
	token, err := forgeToken(ctx)
	if err != nil {
		return githubSource{}, err
	}
	base := githubAPI
	if override := os.Getenv("PERTICA_GITHUB_API"); override != "" {
		base = strings.TrimRight(override, "/")
	}
	return githubSource{base: base, token: token, client: &http.Client{}, maxPages: maxIssuePages}, nil
}

// forgeToken reads GITHUB_TOKEN, else asks gh; the value is never printed.
func forgeToken(ctx context.Context) (string, error) {
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
		return token, nil
	}
	ctx, cancel := context.WithTimeout(ctx, ghTokenTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return "", errNoToken
	}
	if token := strings.TrimSpace(string(out)); token != "" {
		return token, nil
	}
	return "", errNoToken
}

// States lists every issue of repo with its state. More than maxPages pages,
// a failed call or a page that does not decode fail the whole read.
func (s githubSource) States(ctx context.Context, repo string) (map[int]string, error) {
	states := make(map[int]string)
	url := fmt.Sprintf("%s/repos/%s/issues?state=all&per_page=100", s.base, repo)
	for page := 0; url != ""; page++ {
		if page >= s.maxPages {
			return nil, fmt.Errorf("more than %d pages of issues", s.maxPages)
		}
		next, err := s.page(ctx, url, states)
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", page+1, err)
		}
		url = next
	}
	return states, nil
}

func (s githubSource) page(ctx context.Context, url string, states map[int]string) (next string, err error) {
	ctx, cancel := context.WithTimeout(ctx, perCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	var issues []struct {
		Number int    `json:"number"`
		State  string `json:"state"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPageBytes)).Decode(&issues); err != nil {
		return "", fmt.Errorf("decode: %w", err)
	}
	for _, issue := range issues {
		if issue.State != "open" && issue.State != "closed" {
			return "", fmt.Errorf("issue %d has state %q", issue.Number, issue.State)
		}
		states[issue.Number] = issue.State
	}
	return s.next(resp.Header.Get("Link"))
}

// next returns the next page's address; one outside the API base is refused,
// so the token never goes elsewhere.
func (s githubSource) next(link string) (string, error) {
	m := nextLink.FindStringSubmatch(link)
	if m == nil {
		return "", nil
	}
	if !strings.HasPrefix(m[1], s.base+"/") {
		return "", fmt.Errorf("next page %q is outside %s", m[1], s.base)
	}
	return m[1], nil
}
