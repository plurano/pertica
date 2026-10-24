// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// GitHub's GraphQL API as an issueSource: queries referenced issue and pull
// request numbers in batches of at most maxBatchNumbers, under perCallTimeout,
// retrying transient errors with bounded exponential backoff. The token comes
// from GITHUB_TOKEN, else from `gh auth token`; it is sent as a header and
// never printed or logged.

const (
	githubAPI        = "https://api.github.com"
	maxRefsPerRepo   = 2048
	maxBatchNumbers  = 50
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

// forgeReadError carries a stable reason through retry wrappers.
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

type githubSource struct {
	base        string
	token       string
	client      *http.Client
	maxRefs     int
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
		maxRefs:     maxRefsPerRepo,
		callTimeout: perCallTimeout,
		backoff:     retryBackoff,
	}, nil
}

func (s githubSource) maxLimit() int {
	if s.maxRefs > 0 {
		return s.maxRefs
	}
	return maxRefsPerRepo
}

func (s githubSource) timeout() time.Duration {
	if s.callTimeout > 0 {
		return s.callTimeout
	}
	return perCallTimeout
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

var errRepoNotFound = errors.New("repository not found")

var errTransient = errors.New("transient")

// States queries GitHub's GraphQL API for the states of numbers in repo.
// Up to maxBatchNumbers are queried per batch.
func (s githubSource) States(ctx context.Context, repo string, numbers []int) (map[int]issueState, error) {
	if err := ctx.Err(); err != nil {
		return nil, readError(failureRunDeadline, err)
	}
	if len(numbers) > s.maxLimit() {
		return nil, readError(failureDecode, fmt.Errorf("repository %s: %d references exceed limit %d", repo, len(numbers), s.maxLimit()))
	}
	owner, name, err := validateRepo(repo)
	if err != nil {
		return nil, err
	}
	return s.queryBatches(ctx, owner, name, numbers)
}

func validateRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return "", "", readError(failureDecode, fmt.Errorf("invalid repository %q", repo))
	}
	return owner, name, nil
}

func (s githubSource) queryBatches(ctx context.Context, owner, name string, numbers []int) (map[int]issueState, error) {
	states := make(map[int]issueState, len(numbers))
	for start := 0; start < len(numbers); start += maxBatchNumbers {
		if err := ctx.Err(); err != nil {
			return nil, readError(failureRunDeadline, err)
		}
		end := min(start+maxBatchNumbers, len(numbers))
		batch := numbers[start:end]
		if err := s.fetchBatch(ctx, owner, name, batch, states); err != nil {
			if start > 0 && errors.Is(err, errRepoNotFound) {
				return nil, readError(failureStatus, fmt.Errorf("batch %d: status %d", start/maxBatchNumbers+1, http.StatusNotFound))
			}
			return nil, err
		}
	}
	return states, nil
}

func (s githubSource) fetchBatch(ctx context.Context, owner, name string, batch []int, states map[int]issueState) error {
	var lastErr error
	for attempt := 0; attempt < maxPageAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return readError(failureRunDeadline, err)
		}
		err := s.batch(ctx, owner, name, batch, states)
		if err == nil {
			return nil
		}
		lastErr = err
		if !errors.Is(err, errTransient) || ctx.Err() != nil {
			return err
		}
		if attempt+1 < maxPageAttempts {
			if err := s.waitRetry(ctx, attempt, lastErr); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("after %d attempts: %w", maxPageAttempts, lastErr)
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

type graphQLRequest struct {
	Query     string            `json:"query"`
	Variables map[string]string `json:"variables"`
}

func (s githubSource) batch(ctx context.Context, owner, name string, batch []int, states map[int]issueState) (err error) {
	for _, n := range batch {
		if n <= 0 {
			return readError(failureDecode, fmt.Errorf("invalid reference number %d", n))
		}
	}
	payload, err := json.Marshal(graphQLRequest{
		Query: buildGraphQLQuery(batch),
		Variables: map[string]string{
			"owner": owner,
			"name":  name,
		},
	})
	if err != nil {
		return readError(failureDecode, fmt.Errorf("encode request: %w", err))
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"/graphql", bytes.NewReader(payload))
	if err != nil {
		return readError(failureTransport, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return requestError(ctx, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			err = errors.Join(err, readError(failureDecode, fmt.Errorf("close body: %w", closeErr)))
		}
	}()
	if err := responseError(resp); err != nil {
		return err
	}
	localStates, err := decodeGraphQLResponse(ctx, resp.Body, resp.Header, owner+"/"+name, batch)
	if err != nil {
		return err
	}
	maps.Copy(states, localStates)
	return nil
}

func buildGraphQLQuery(batch []int) string {
	var b strings.Builder
	b.WriteString("query($owner:String!,$name:String!){repository(owner:$owner,name:$name){")
	for _, n := range batch {
		fmt.Fprintf(&b, "n%d:issueOrPullRequest(number:%d){__typename ... on Issue{state stateReason} ... on PullRequest{state}} ", n, n)
	}
	b.WriteString("}}")
	return b.String()
}

type graphQLResponse struct {
	Data   *graphQLData   `json:"data"`
	Errors []graphQLError `json:"errors"`
}

type graphQLData struct {
	Repository map[string]json.RawMessage `json:"repository"`
}

type graphQLError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

func decodeGraphQLResponse(ctx context.Context, body io.Reader, header http.Header, repo string, batch []int) (map[int]issueState, error) {
	var respData graphQLResponse
	if err := json.NewDecoder(io.LimitReader(body, maxPageBytes)).Decode(&respData); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, readError(failureCallDeadline, fmt.Errorf("decode: %w: %w", err, errTransient))
		}
		return nil, readError(failureDecode, fmt.Errorf("decode: %w", err))
	}
	if err := checkRateLimit(respData.Errors, header); err != nil {
		return nil, err
	}
	if respData.Data == nil || respData.Data.Repository == nil {
		return nil, checkRepoNull(respData.Errors, repo)
	}
	if err := checkUnknownErrors(respData.Errors); err != nil {
		return nil, err
	}
	return decodeAliases(respData.Data.Repository, batch)
}

func checkRateLimit(errors []graphQLError, header http.Header) error {
	for _, e := range errors {
		if e.Type == "RATE_LIMITED" {
			return &forgeReadError{
				Class:      failureRateLimit,
				RetryAfter: retryAfter(header.Get("Retry-After")),
				Err:        fmt.Errorf("graphql: %s: %w", e.Message, errTransient),
			}
		}
	}
	return nil
}

func checkRepoNull(errors []graphQLError, repo string) error {
	for _, e := range errors {
		if e.Type == "NOT_FOUND" {
			return readError(failureStatus, fmt.Errorf("repository %s: %w", repo, errRepoNotFound))
		}
	}
	if len(errors) > 0 {
		return readError(failureStatus, fmt.Errorf("graphql: %s", errors[0].Message))
	}
	return readError(failureDecode, fmt.Errorf("repository %s: null data", repo))
}

func checkUnknownErrors(errors []graphQLError) error {
	for _, e := range errors {
		if !isAliasNotFound(e) {
			return readError(failureStatus, fmt.Errorf("graphql: %s", e.Message))
		}
	}
	return nil
}

func decodeAliases(repoData map[string]json.RawMessage, batch []int) (map[int]issueState, error) {
	localStates := make(map[int]issueState, len(batch))
	for _, num := range batch {
		alias := fmt.Sprintf("n%d", num)
		raw, ok := repoData[alias]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var item struct {
			TypeName    string  `json:"__typename"`
			State       string  `json:"state"`
			StateReason *string `json:"stateReason"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, readError(failureDecode, fmt.Errorf("issue %d: %w", num, err))
		}
		st, err := classifyGraphQL(item.TypeName, item.State, item.StateReason)
		if err != nil {
			return nil, readError(failureDecode, fmt.Errorf("issue %d: %w", num, err))
		}
		localStates[num] = st
	}
	return localStates, nil
}

func isAliasNotFound(e graphQLError) bool {
	if e.Type != "NOT_FOUND" || len(e.Path) != 2 {
		return false
	}
	p0, ok0 := e.Path[0].(string)
	p1, ok1 := e.Path[1].(string)
	if !ok0 || !ok1 || p0 != "repository" || !strings.HasPrefix(p1, "n") {
		return false
	}
	_, err := strconv.Atoi(strings.TrimPrefix(p1, "n"))
	return err == nil
}

func classifyGraphQL(typeName, state string, reason *string) (issueState, error) {
	switch typeName {
	case "Issue":
		return classifyIssue(state, reason)
	case "PullRequest":
		return classifyPullRequest(state)
	default:
		return "", fmt.Errorf("typename %q", typeName)
	}
}

func classifyIssue(state string, reason *string) (issueState, error) {
	switch state {
	case "OPEN":
		if reason != nil && *reason == "REOPENED" {
			return issueReopened, nil
		}
		return issueOpen, nil
	case "CLOSED":
		return classifyClosedReason(reason)
	default:
		return "", fmt.Errorf("state %q", state)
	}
}

func classifyClosedReason(reason *string) (issueState, error) {
	r := ""
	if reason != nil {
		r = *reason
	}
	switch r {
	case "", "COMPLETED":
		return issueDone, nil
	case "NOT_PLANNED":
		return issueNotPlanned, nil
	case "DUPLICATE":
		return issueDuplicate, nil
	default:
		return "", fmt.Errorf("closed with reason %q", r)
	}
}

func classifyPullRequest(state string) (issueState, error) {
	switch state {
	case "OPEN":
		return issueOpen, nil
	case "MERGED":
		return issueDone, nil
	case "CLOSED":
		return issueUnmerged, nil
	default:
		return "", fmt.Errorf("state %q", state)
	}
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
