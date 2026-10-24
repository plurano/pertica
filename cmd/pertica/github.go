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
	"strconv"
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
	githubAPI        = "https://api.github.com"
	maxIssuePages    = 100
	maxPageBytes     = 32 << 20
	perCallTimeout   = 30 * time.Second
	ghTokenTimeout   = 10 * time.Second
	maxPageAttempts  = 3
	retryBackoff     = 2 * time.Second
	maxRateLimitWait = 60 * time.Second
)

const (
	failureRunDeadline  = "run-deadline"
	failureCallDeadline = "call-deadline"
	failureRateLimit    = "rate-limit"
	failureStatus       = "status"
	failureTransport    = "transport"
	failureDecode       = "decode"
)

// forgeReadError carries a stable reason through page and retry wrappers.
// RetryAfter is negative when the response supplies no valid delay in seconds.
type forgeReadError struct {
	Class      string
	RetryAfter time.Duration
	Err        error
}

func (e *forgeReadError) Error() string { return e.Err.Error() }
func (e *forgeReadError) Unwrap() error { return e.Err }

func readError(class string, err error) error {
	return &forgeReadError{Class: class, RetryAfter: -1, Err: err}
}

func failureClass(err error) string {
	if failure, ok := errors.AsType[*forgeReadError](err); ok {
		return failure.Class
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return failureCallDeadline
	}
	return failureTransport
}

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
	for page := 0; page < s.maxPages && url != ""; page++ {
		if err := ctx.Err(); err != nil {
			return nil, readError(failureRunDeadline, err)
		}
		next, err := s.fetchPage(ctx, url, states)
		if err != nil {
			if page > 0 && errors.Is(err, errRepoNotFound) {
				return nil, readError(failureStatus, fmt.Errorf("page %d: status %d", page+1, http.StatusNotFound))
			}
			return nil, fmt.Errorf("page %d: %w", page+1, err)
		}
		url = next
	}
	if url != "" {
		return nil, readError(failureDecode, fmt.Errorf("more than %d pages of issues", s.maxPages))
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
		if err := ctx.Err(); err != nil {
			return "", readError(failureRunDeadline, err)
		}
		next, err := s.page(ctx, url, states)
		if err == nil {
			return next, nil
		}
		lastErr = err
		if !errors.Is(err, errTransient) || ctx.Err() != nil {
			return "", err
		}
		if attempt+1 < maxPageAttempts {
			if err := s.waitRetry(ctx, attempt, lastErr); err != nil {
				return "", err
			}
		}
	}
	return "", fmt.Errorf("after %d attempts: %w", maxPageAttempts, lastErr)
}

func (s githubSource) waitRetry(ctx context.Context, attempt int, lastErr error) error {
	wait := s.backoff << attempt
	failure, ok := errors.AsType[*forgeReadError](lastErr)
	if ok && failure.RetryAfter >= 0 {
		wait = failure.RetryAfter
	}
	if wait <= 0 {
		return nil
	}
	if ok && failure.Class == failureRateLimit {
		if deadline, bounded := ctx.Deadline(); bounded && wait >= time.Until(deadline) {
			return fmt.Errorf("retry exceeds run deadline: %w", lastErr)
		}
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ctx.Err(), lastErr)
	case <-time.After(wait):
		return nil
	}
}

// page fetches one page of issues from url, decodes them into a fresh local
// map, and merges into states on full success.
func (s githubSource) page(ctx context.Context, url string, states map[int]issueState) (next string, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", readError(failureTransport, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", requestError(ctx, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			err = errors.Join(err, readError(failureDecode, fmt.Errorf("close body: %w", closeErr)))
		}
	}()
	if err := responseError(resp); err != nil {
		return "", err
	}
	localStates, err := decodePageIssues(ctx, resp.Body)
	if err != nil {
		return "", err
	}
	next, err = s.next(resp.Header.Get("Link"))
	if err != nil {
		return "", readError(failureDecode, err)
	}
	maps.Copy(states, localStates)
	return next, nil
}

func requestError(ctx context.Context, err error) error {
	class := failureTransport
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		class = failureCallDeadline
	}
	return readError(class, fmt.Errorf("request failed: %w: %w", err, errTransient))
}

func responseError(resp *http.Response) error {
	code := resp.StatusCode
	if code == http.StatusOK {
		return nil
	}
	err := fmt.Errorf("status %d", code)
	switch {
	case code == http.StatusNotFound:
		return readError(failureStatus, fmt.Errorf("%w: %w", err, errRepoNotFound))
	case rateLimited(resp):
		return &forgeReadError{Class: failureRateLimit, RetryAfter: retryAfter(resp.Header.Get("Retry-After")), Err: fmt.Errorf("%w: %w", err, errTransient)}
	case code >= 500:
		err = fmt.Errorf("%w: %w", err, errTransient)
	}
	return readError(failureStatus, err)
}

func rateLimited(resp *http.Response) bool {
	return resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden &&
			(len(resp.Header.Values("Retry-After")) > 0 || resp.Header.Get("X-RateLimit-Remaining") == "0"))
}

func retryAfter(raw string) time.Duration {
	seconds, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return -1
	}
	return time.Duration(min(seconds, uint64(maxRateLimitWait/time.Second))) * time.Second
}

// decodePageIssues decodes one page; a body cut off by the call's deadline is
// transient, any other decode or classify error is not.
func decodePageIssues(ctx context.Context, body io.Reader) (map[int]issueState, error) {
	var issues []githubIssue
	if err := json.NewDecoder(io.LimitReader(body, maxPageBytes)).Decode(&issues); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, readError(failureCallDeadline, fmt.Errorf("decode: %w: %w", err, errTransient))
		}
		return nil, readError(failureDecode, fmt.Errorf("decode: %w", err))
	}
	states := make(map[int]issueState, len(issues))
	for _, issue := range issues {
		state, err := issue.classify()
		if err != nil {
			return nil, readError(failureDecode, fmt.Errorf("issue %d: %w", issue.Number, err))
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
