// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// GitHub's REST API as an issueSource: one listing of all issues (open and
// closed, pull requests included) per repository, 100 per page, at most
// maxIssuePages pages, each call under its own timeout, retrying transient
// page failures with bounded exponential backoff. The token comes from
// GITHUB_TOKEN, else from `gh auth token`; it is sent as a header and never
// printed or logged.

const (
	githubAPI       = "https://api.github.com"
	maxIssuePages   = 100
	maxPageBytes    = 32 << 20
	perCallTimeout  = 30 * time.Second
	ghTokenTimeout  = 10 * time.Second
	maxPageAttempts = 3
	retryBackoff    = 2 * time.Second
)

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

type githubSource struct {
	base        string
	token       string
	client      *http.Client
	maxPages    int
	callTimeout time.Duration
	backoff     time.Duration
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
	return githubSource{
		base:        base,
		token:       token,
		client:      &http.Client{},
		maxPages:    maxIssuePages,
		callTimeout: perCallTimeout,
		backoff:     retryBackoff,
	}, nil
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

// errRepoNotFound marks a repository that does not exist on the forge (HTTP 404).
var errRepoNotFound = errors.New("repository not found")

// errTransient marks a page failure worth retrying: a transport error, a
// 5xx status or a body cut off by the call's deadline.
var errTransient = errors.New("transient")

// States lists every issue of repo with its state. More than maxPages pages,
// a failed call or a page that does not decode fail the whole read. A 404 on
// the first page returns errRepoNotFound wrapping the status; a 404 on a later
// page remains a plain error.
func (s githubSource) States(ctx context.Context, repo string) (map[int]issueState, error) {
	states := make(map[int]issueState)
	url := fmt.Sprintf("%s/repos/%s/issues?state=all&per_page=100", s.base, repo)
	for page := 0; url != ""; page++ {
		if page >= s.maxPages {
			return nil, fmt.Errorf("more than %d pages of issues", s.maxPages)
		}
		next, err := s.fetchPage(ctx, url, states)
		if err != nil {
			if page > 0 && errors.Is(err, errRepoNotFound) {
				return nil, fmt.Errorf("page %d: status %d", page+1, http.StatusNotFound)
			}
			return nil, fmt.Errorf("page %d: %w", page+1, err)
		}
		url = next
	}
	return states, nil
}

func (s githubSource) timeout() time.Duration {
	if s.callTimeout > 0 {
		return s.callTimeout
	}
	return perCallTimeout
}

// fetchPage fetches one page of issues from url, retrying transient errors up to
// maxPageAttempts with exponential backoff.
func (s githubSource) fetchPage(ctx context.Context, url string, states map[int]issueState) (string, error) {
	var lastErr error
	for attempt := 0; attempt < maxPageAttempts; attempt++ {
		next, err := s.page(ctx, url, states)
		if err == nil {
			return next, nil
		}
		lastErr = err
		if !errors.Is(err, errTransient) || ctx.Err() != nil {
			return "", err
		}
		if attempt+1 < maxPageAttempts && s.backoff > 0 {
			wait := s.backoff << attempt
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("%w: %w", ctx.Err(), lastErr)
			case <-time.After(wait):
			}
		}
	}
	return "", fmt.Errorf("after %d attempts: %w", maxPageAttempts, lastErr)
}

// page fetches one page of issues from url, decodes them into a fresh local
// map, and merges into states on full success.
func (s githubSource) page(ctx context.Context, url string, states map[int]issueState) (next string, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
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
		return "", fmt.Errorf("request failed: %w: %w", err, errTransient)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("status %d: %w", resp.StatusCode, errRepoNotFound)
	}
	if resp.StatusCode >= 500 {
		return "", fmt.Errorf("status %d: %w", resp.StatusCode, errTransient)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	localStates, err := decodePageIssues(ctx, resp.Body)
	if err != nil {
		return "", err
	}
	next, err = s.next(resp.Header.Get("Link"))
	if err != nil {
		return "", err
	}
	maps.Copy(states, localStates)
	return next, nil
}

// decodePageIssues decodes one page; a body cut off by the call's deadline is
// transient, any other decode or classify error is not.
func decodePageIssues(ctx context.Context, body io.Reader) (map[int]issueState, error) {
	var issues []githubIssue
	if err := json.NewDecoder(io.LimitReader(body, maxPageBytes)).Decode(&issues); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("decode: %w: %w", err, errTransient)
		}
		return nil, fmt.Errorf("decode: %w", err)
	}
	states := make(map[int]issueState, len(issues))
	for _, issue := range issues {
		state, err := issue.classify()
		if err != nil {
			return nil, fmt.Errorf("issue %d: %w", issue.Number, err)
		}
		states[issue.Number] = state
	}
	return states, nil
}

// githubIssue is what the forge reads of one entry of the issue listing; pull
// requests are in the listing too, with a pull_request object.
type githubIssue struct {
	Number      int     `json:"number"`
	State       string  `json:"state"`
	StateReason *string `json:"state_reason"`
	PullRequest *struct {
		MergedAt *string `json:"merged_at"`
	} `json:"pull_request"`
}

// classify maps an entry to an issueState. A pull request is done only when
// merged. An issue is done when closed as completed, or closed without a
// reason (closed before GitHub recorded reasons). A reason the forge does not
// know fails the read: it is never taken for done.
func (issue githubIssue) classify() (issueState, error) {
	reason := ""
	if issue.StateReason != nil {
		reason = *issue.StateReason
	}
	switch issue.State {
	case "open":
		if reason == "reopened" {
			return issueReopened, nil
		}
		return issueOpen, nil
	case "closed":
		if issue.PullRequest != nil {
			if issue.PullRequest.MergedAt != nil {
				return issueDone, nil
			}
			return issueUnmerged, nil
		}
		return closedIssue(reason)
	}
	return "", fmt.Errorf("state %q", issue.State)
}

func closedIssue(reason string) (issueState, error) {
	switch reason {
	case "", "completed":
		return issueDone, nil
	case "not_planned":
		return issueNotPlanned, nil
	case "duplicate":
		return issueDuplicate, nil
	}
	return "", fmt.Errorf("closed with reason %q", reason)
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
