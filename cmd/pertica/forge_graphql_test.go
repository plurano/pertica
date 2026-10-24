// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestGraphQLBatchSplitAndVariables checks that 120 numbers are split into 3 queries
// of at most 50, and that the query text never contains owner or name (variables only).
func TestGraphQLBatchSplitAndVariables(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	var variables []map[string]string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req graphQLIncomingReq
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.Unmarshal(bodyBytes, &req)
		mu.Lock()
		queries = append(queries, req.Query)
		variables = append(variables, req.Variables)
		mu.Unlock()

		matches := aliasPattern.FindAllStringSubmatch(req.Query, -1)
		repoData := make(map[string]any, len(matches))
		for _, m := range matches {
			repoData["n"+m[1]] = fakeIssueGraphQL("open")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": repoData}})
	}))
	t.Cleanup(server.Close)

	source := githubSource{base: server.URL, token: "test-tok", client: server.Client(), maxRefs: 2048}
	numbers := make([]int, 120)
	for i := range numbers {
		numbers[i] = i + 1
	}

	owner, name := "acme-corp", "super-project"
	states, err := source.States(context.Background(), owner+"/"+name, numbers)
	if err != nil || len(states) != 120 {
		t.Fatalf("States failed: len=%d err=%v", len(states), err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 3 {
		t.Fatalf("queries count=%d, want 3 batches", len(queries))
	}
	checkBatchQueries(t, queries, variables, owner, name)
}

func checkBatchQueries(t *testing.T, queries []string, variables []map[string]string, owner, name string) {
	t.Helper()
	expectedSizes := []int{50, 50, 20}
	for i, q := range queries {
		if strings.Contains(q, owner) || strings.Contains(q, name) {
			t.Errorf("batch %d query leaked owner or name: %s", i+1, q)
		}
		matches := aliasPattern.FindAllStringSubmatch(q, -1)
		if len(matches) != expectedSizes[i] {
			t.Errorf("batch %d aliases=%d, want %d", i+1, len(matches), expectedSizes[i])
		}
		vars := variables[i]
		if vars["owner"] != owner || vars["name"] != name {
			t.Errorf("batch %d variables=%v, want owner=%s name=%s", i+1, vars, owner, name)
		}
	}
}

// TestGraphQLMappingRows tests every row of GraphQL issue and pull request mapping:
// - Issue OPEN + stateReason REOPENED -> issueReopened
// - Issue OPEN otherwise -> issueOpen
// - Issue CLOSED + COMPLETED or null -> issueDone
// - Issue CLOSED + NOT_PLANNED -> issueNotPlanned
// - Issue CLOSED + DUPLICATE -> issueDuplicate
// - PullRequest OPEN -> issueOpen
// - PullRequest MERGED -> issueDone
// - PullRequest CLOSED -> issueUnmerged
func TestGraphQLMappingRows(t *testing.T) {
	cases := []struct {
		num      int
		typeName string
		state    string
		reason   *string
		want     issueState
	}{
		{1, "Issue", "OPEN", ptrString("REOPENED"), issueReopened},
		{2, "Issue", "OPEN", nil, issueOpen},
		{3, "Issue", "OPEN", ptrString("OTHER"), issueOpen},
		{4, "Issue", "CLOSED", ptrString("COMPLETED"), issueDone},
		{5, "Issue", "CLOSED", nil, issueDone},
		{6, "Issue", "CLOSED", ptrString("NOT_PLANNED"), issueNotPlanned},
		{7, "Issue", "CLOSED", ptrString("DUPLICATE"), issueDuplicate},
		{8, "PullRequest", "OPEN", nil, issueOpen},
		{9, "PullRequest", "MERGED", nil, issueDone},
		{10, "PullRequest", "CLOSED", nil, issueUnmerged},
	}

	repoData := make(map[string]any, len(cases))
	numbers := make([]int, len(cases))
	for i, c := range cases {
		numbers[i] = c.num
		item := map[string]any{"__typename": c.typeName, "state": c.state}
		if c.reason != nil {
			item["stateReason"] = *c.reason
		} else {
			item["stateReason"] = nil
		}
		repoData[fmt.Sprintf("n%d", c.num)] = item
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": repoData}})
	}))
	t.Cleanup(server.Close)

	source := githubSource{base: server.URL, token: "test-tok", client: server.Client(), maxRefs: 2048}
	states, err := source.States(context.Background(), "owner/repo", numbers)
	if err != nil {
		t.Fatalf("States failed: %v", err)
	}

	for _, c := range cases {
		got, ok := states[c.num]
		if !ok || got != c.want {
			t.Errorf("issue %d (%s %s %v): got %v, want %v", c.num, c.typeName, c.state, c.reason, got, c.want)
		}
	}
}

func ptrString(s string) *string {
	return &s
}

// TestGraphQLUnknownEnumValue checks that unexpected enum or typename values
// produce an error of class decode naming the value.
func TestGraphQLUnknownEnumValue(t *testing.T) {
	cases := []struct {
		name     string
		item     map[string]any
		badValue string
	}{
		{"unknown-issue-state", map[string]any{"__typename": "Issue", "state": "MYSTERY_STATE"}, "MYSTERY_STATE"},
		{"unknown-issue-closed-reason", map[string]any{"__typename": "Issue", "state": "CLOSED", "stateReason": "BOGUS_REASON"}, "BOGUS_REASON"},
		{"unknown-pr-state", map[string]any{"__typename": "PullRequest", "state": "UNKNOWN_PR"}, "UNKNOWN_PR"},
		{"unknown-typename", map[string]any{"__typename": "Discussion", "state": "OPEN"}, "Discussion"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"repository": map[string]any{"n1": tc.item}},
				})
			}))
			defer server.Close()

			source := githubSource{base: server.URL, token: "test-tok", client: server.Client(), maxRefs: 2048}
			_, err := source.States(context.Background(), "owner/repo", []int{1})
			if err == nil {
				t.Fatalf("expected error for bad value %q, got nil", tc.badValue)
			}
			if class := failureClass(err); class != failureDecode {
				t.Errorf("class=%q, want %q", class, failureDecode)
			}
			if !strings.Contains(err.Error(), tc.badValue) {
				t.Errorf("error %q does not name bad value %q", err.Error(), tc.badValue)
			}
		})
	}
}

// TestGraphQLRateLimitedError checks that errors[].type == "RATE_LIMITED" returns
// class rate-limit retryable via waitRetry.
func TestGraphQLRateLimitedError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errors": []map[string]any{
				{"type": "RATE_LIMITED", "message": "GraphQL rate limit exceeded"},
			},
		})
	}))
	t.Cleanup(server.Close)

	source := githubSource{
		base:        server.URL,
		token:       "test-tok",
		client:      server.Client(),
		maxRefs:     2048,
		callTimeout: 20 * time.Millisecond,
		backoff:     0,
	}

	_, err := source.States(context.Background(), "owner/repo", []int{1})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if class := failureClass(err); class != failureRateLimit {
		t.Errorf("class=%q, want %q", class, failureRateLimit)
	}
}

// TestGraphQLRepoNotFoundBecomesMissing checks that repository null with NOT_FOUND
// error results in errRepoNotFound and appears in res.Missing.
func TestGraphQLRepoNotFoundBecomesMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"repository": nil},
			"errors": []map[string]any{
				{"type": "NOT_FOUND", "path": []any{"repository"}, "message": "Could not resolve to a Repository"},
			},
		})
	}))
	t.Cleanup(server.Close)

	source := githubSource{base: server.URL, token: "test-tok", client: server.Client(), maxRefs: 2048}
	nodes := []map[string]any{forgeNode("A", "idea", "missing/repo#1", nil)}
	dir := t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)

	res, err := forgeFolder(context.Background(), dir, repoMap{Default: "missing/repo"}, source)
	if err != nil {
		t.Fatalf("forgeFolder failed: %v", err)
	}
	if !slices.Equal(res.Missing, []string{"missing/repo"}) {
		t.Errorf("res.Missing=%v, want [missing/repo]", res.Missing)
	}
}

// TestGraphQLNumberNotFoundBecomesUnknown checks that alias null with NOT_FOUND
// error on path [repository, nN] leaves the number absent from map and records
// it in unknown_issues.
func TestGraphQLNumberNotFoundBecomesUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"repository": map[string]any{
					"n1": fakeIssueGraphQL("closed"),
					"n2": nil,
				},
			},
			"errors": []map[string]any{
				{"type": "NOT_FOUND", "path": []any{"repository", "n2"}, "message": "Could not resolve to an Issue with number 2"},
			},
		})
	}))
	t.Cleanup(server.Close)

	source := githubSource{base: server.URL, token: "test-tok", client: server.Client(), maxRefs: 2048}
	nodes := []map[string]any{forgeNode("A", "idea", "owner/repo#1 #2", nil)}
	dir := t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)

	res, err := forgeFolder(context.Background(), dir, repoMap{Default: "owner/repo"}, source)
	if err != nil {
		t.Fatalf("forgeFolder failed: %v", err)
	}
	if !slices.Equal(res.Unknown, []string{"A owner/repo#2"}) {
		t.Errorf("res.Unknown=%v, want [A owner/repo#2]", res.Unknown)
	}
	if res.Done != 0 || len(res.Events) != 0 {
		t.Errorf("node with unknown issue must not be proposed done: done=%d events=%v", res.Done, res.Events)
	}
}

// TestGraphQLMaxRefsPerRepoBound checks that more than maxRefsPerRepo numbers
// fails with class decode naming the count.
func TestGraphQLMaxRefsPerRepoBound(t *testing.T) {
	source := githubSource{
		base:    "http://127.0.0.1:9999",
		maxRefs: 2048,
	}
	numbers := make([]int, 2049)
	for i := range numbers {
		numbers[i] = i + 1
	}
	_, err := source.States(context.Background(), "owner/repo", numbers)
	if err == nil {
		t.Fatal("expected error for 2049 numbers, got nil")
	}
	if class := failureClass(err); class != failureDecode {
		t.Errorf("class=%q, want %q", class, failureDecode)
	}
	if !strings.Contains(err.Error(), "2049") {
		t.Errorf("error %q does not name count 2049", err.Error())
	}
}
