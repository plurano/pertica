// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func failureReasons(t *testing.T, res forgeResult) map[string]string {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Reasons map[string]string `json:"failed_reasons"`
	}
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatal(err)
	}
	return summary.Reasons
}

// TestForgeFailureClasses checks the failure class and the attempt count of
// each forge reply; only the call-deadline case sets a short call timeout.
func TestForgeFailureClasses(t *testing.T) {
	cases := []struct {
		name, class        string
		reply              fakeForgeReply
		delay, callTimeout time.Duration
		attempts           int
	}{
		{name: "call-deadline", class: "call-deadline", delay: 5 * time.Second, callTimeout: 250 * time.Millisecond, attempts: 3},
		{name: "rate-429", class: "rate-limit", reply: fakeForgeReply{status: 429, headers: map[string]string{"Retry-After": "0"}}, attempts: 3},
		{name: "rate-403-primary", class: "rate-limit", reply: fakeForgeReply{status: 403, headers: map[string]string{"X-RateLimit-Remaining": "0"}}, attempts: 3},
		{name: "rate-403-secondary", class: "rate-limit", reply: fakeForgeReply{status: 403, headers: map[string]string{"Retry-After": "0"}}, attempts: 3},
		{name: "rate-403-empty-header", class: "rate-limit", reply: fakeForgeReply{status: 403, headers: map[string]string{"Retry-After": ""}}, attempts: 3},
		{name: "status-403", class: "status", reply: fakeForgeReply{status: 403}, attempts: 1},
		{name: "status-422", class: "status", reply: fakeForgeReply{status: 422}, attempts: 1},
		{name: "status-503", class: "status", reply: fakeForgeReply{status: 503}, attempts: 3},
		{name: "decode-json", class: "decode", reply: fakeForgeReply{body: "{"}, attempts: 1},
		{name: "decode-classify", class: "decode", reply: fakeForgeReply{body: `{"data":{"repository":{"n10":{"__typename":"Issue","state":"UNKNOWN"}}}}`}, attempts: 1},
		{name: "rate-recovery", reply: fakeForgeReply{status: 429, headers: map[string]string{"Retry-After": "0"}, failures: 1}, attempts: 2},
		// A 404 slower than the former 20 ms timeout must still take one attempt.
		{name: "missing", reply: fakeForgeReply{status: 404}, delay: 50 * time.Millisecond, attempts: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, repos := missingFixture(t)
			fake, source := newFakeForge(t)
			fake.issues = map[string]map[int]string{"owner/ok": {1: "closed"}, "owner/missing": {10: "closed", 20: "open"}}
			fake.replies = map[string]fakeForgeReply{"owner/missing": tc.reply}
			fake.delays = map[string]time.Duration{"owner/missing": tc.delay}
			source.callTimeout = tc.callTimeout
			res, err := forgeFolder(context.Background(), dir, repos, source)
			if err != nil {
				t.Fatal(err)
			}
			checkFailureReason(t, res, "owner/missing", tc.class)
			fake.mu.Lock()
			calls := fake.calls["owner/missing"]
			fake.mu.Unlock()
			if calls != tc.attempts {
				t.Fatalf("attempts=%d, want %d", calls, tc.attempts)
			}
		})
	}
}

func checkFailureReason(t *testing.T, res forgeResult, repo, class string) {
	t.Helper()
	want := map[string]string{}
	if class != "" {
		want[repo] = class
		if !slices.Equal(res.Failed, []string{repo}) {
			t.Errorf("failed=%v, want [%s]", res.Failed, repo)
		}
	}
	if got := failureReasons(t, res); !reflect.DeepEqual(got, want) {
		t.Errorf("failed_reasons=%v, want %v (non-nil)", got, want)
	}
}

func TestForgeTransportReason(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	source := githubSource{base: server.URL, client: server.Client(), maxRefs: 1}
	_, readErr := source.States(context.Background(), "owner/missing", []int{1})
	if readErr == nil || !strings.Contains(readErr.Error(), "after 3 attempts") {
		t.Fatalf("closed server must exhaust transport retries: %v", readErr)
	}
	dir, repos := missingFixture(t)
	res, err := forgeFolder(context.Background(), dir, repos, fakeSourceMap{
		states: map[string]map[int]issueState{"owner/ok": {1: issueDone}},
		errs:   map[string]error{"owner/missing": readErr},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkFailureReason(t, res, "owner/missing", "transport")
}

// TestForgeRunDeadline checks that calls still open when the run deadline
// passes are recorded as run-deadline failures.
func TestForgeRunDeadline(t *testing.T) {
	fake, source := newFakeForge(t)
	fake.issues = map[string]map[int]string{"owner/00ok": {1: "closed"}}
	fake.delays = map[string]time.Duration{}
	refs := map[string][]forgeRef{"ok": {{Repo: "owner/00ok", Number: 1}}}
	for i := 0; i < 8; i++ {
		repo := fmt.Sprintf("owner/slow%d", i)
		fake.delays[repo] = 5 * time.Second
		refs[repo] = []forgeRef{{Repo: repo, Number: 1}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, _, failed, err := fetchStates(ctx, source, refs, map[string]int{})
	if err != nil {
		t.Fatal(err)
	}
	res := forgeResult{FailedErr: map[string]string{}}
	// Decode through the public summary so this test also runs on the base.
	res.recordFailed(failed)
	reasons := failureReasons(t, res)
	for i := 0; i < 8; i++ {
		repo := fmt.Sprintf("owner/slow%d", i)
		if reasons[repo] != "run-deadline" {
			t.Errorf("%s class=%q, want run-deadline", repo, reasons[repo])
		}
	}
	fake.mu.Lock()
	before := maps.Clone(fake.calls)
	fake.mu.Unlock()
	_, _, _, nextErr := fetchStates(ctx, source, refs, map[string]int{})
	if nextErr == nil {
		t.Error("expired run must fail when no repository can be read")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !maps.Equal(before, fake.calls) {
		t.Errorf("requests after run expiry: before=%v after=%v", before, fake.calls)
	}
	if fake.calls["owner/slow7"] != 0 {
		t.Errorf("queued repository was requested after expiry: %v", fake.calls)
	}
}

func TestForgeRateLimitRunBudget(t *testing.T) {
	dir, repos := missingFixture(t)
	fake, source := newFakeForge(t)
	fake.issues = map[string]map[int]string{"owner/ok": {1: "closed"}}
	fake.replies = map[string]fakeForgeReply{"owner/missing": {status: 429, headers: map[string]string{"Retry-After": "60"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := forgeFolder(ctx, dir, repos, source)
	if err != nil {
		t.Fatal(err)
	}
	checkFailureReason(t, res, "owner/missing", "rate-limit")
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Errorf("unaffordable retry should fail immediately: %s", elapsed)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.calls["owner/missing"] != 1 {
		t.Errorf("unaffordable retry sent requests: %v", fake.calls)
	}
}

func TestForgePoolOrderAndTiming(t *testing.T) {
	fake, source := newFakeForge(t)
	fake.issues, fake.delays = map[string]map[int]string{}, map[string]time.Duration{}
	nodes := make([]map[string]any, 0, 8)
	states := map[string]map[int]issueState{}
	for i := 0; i < 8; i++ {
		repo := fmt.Sprintf("owner/repo%d", 7-i)
		fake.issues[repo] = map[int]string{1: "closed"}
		fake.delays[repo] = 200 * time.Millisecond
		nodes = append(nodes, forgeNode(fmt.Sprintf("N%d", i), "idea", repo+"#1", nil))
		states[repo] = map[int]issueState{1: issueDone}
	}
	dir := t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "pool", "title": "pool", "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)
	serial, err := forgeFolder(context.Background(), dir, repoMap{}, fakeSourceMap{states: states})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	pooled, err := forgeFolder(context.Background(), dir, repoMap{}, source)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	serialTime := 8 * 200 * time.Millisecond
	t.Logf("pool=%s serial-share=%s limit=%s peak=%d", elapsed, serialTime, serialTime/2, fake.peak.Load())
	if elapsed >= serialTime/2 || fake.peak.Load() != 4 {
		t.Errorf("want four workers and pool < %s; elapsed=%s peak=%d", serialTime/2, elapsed, fake.peak.Load())
	}
	want, got := forgeOutput(t, dir, serial), forgeOutput(t, dir, pooled)
	if got != want {
		t.Errorf("pool output differs from serial order:\n%s\nwant:\n%s", got, want)
	}
	if reasons := failureReasons(t, pooled); reasons == nil || len(reasons) != 0 {
		t.Errorf("successful repos must have no failed reasons: %v", reasons)
	}
}

func forgeOutput(t *testing.T, dir string, res forgeResult) string {
	t.Helper()
	var out bytes.Buffer
	if err := writeProposals(context.Background(), &out, dir, res.Events, res, false); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestForgeFailureReasonStderr(t *testing.T) {
	dir, _ := missingFixture(t)
	fake, source := newFakeForge(t)
	fake.issues = map[string]map[int]string{"owner/ok": {1: "closed"}}
	fake.replies = map[string]fakeForgeReply{"owner/missing": {status: 422}}
	t.Setenv("PERTICA_GITHUB_API", source.base)
	t.Setenv("GITHUB_TOKEN", "test-token")
	code, out, stderr := execOut("forge", "--dir", dir)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "forge: owner/missing: status: ") || !strings.Contains(stderr, ", skipped") {
		t.Errorf("missing stderr reason: %q", stderr)
	}
	if !strings.Contains(out, `"failed_reasons":{"owner/missing":"status"}`) {
		t.Errorf("missing summary reason: %s", out)
	}
}

func TestForgeRateLimitRetryDelay(t *testing.T) {
	cases := []struct {
		name, retryAfter string
		backoff          time.Duration
		minWait          time.Duration
	}{
		{"zero-overrides-backoff", "0", time.Second, 0},
		{"seconds", "1", 0, time.Second},
		{"invalid-falls-back", "invalid", 20 * time.Millisecond, 20 * time.Millisecond},
		{"negative-falls-back", "-1", 20 * time.Millisecond, 20 * time.Millisecond},
		{"absent-falls-back", "", 20 * time.Millisecond, 20 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, source := newFakeForge(t)
			fake.issues = map[string]map[int]string{"owner/repo": {1: "closed"}}
			fake.replies = map[string]fakeForgeReply{"owner/repo": {status: 429, headers: map[string]string{"Retry-After": tc.retryAfter}, failures: 1}}
			source.backoff = tc.backoff
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			start := time.Now()
			states, err := source.States(ctx, "owner/repo", []int{1})
			elapsed := time.Since(start)
			if err != nil || states[1] != issueDone {
				t.Fatalf("retry failed: states=%v err=%v", states, err)
			}
			if elapsed < tc.minWait || elapsed >= tc.minWait+500*time.Millisecond {
				t.Errorf("wait=%s, want [%s, %s)", elapsed, tc.minWait, tc.minWait+500*time.Millisecond)
			}
		})
	}
}

func TestForgeBodyCallDeadlineReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := fmt.Fprint(w, "["); err != nil {
			t.Errorf("write body: %v", err)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("response writer cannot flush")
			return
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	}))
	t.Cleanup(server.Close)
	source := githubSource{base: server.URL, client: server.Client(), maxRefs: 1, callTimeout: 20 * time.Millisecond}
	_, readErr := source.States(context.Background(), "owner/missing", []int{1})
	if readErr == nil || !strings.Contains(readErr.Error(), "after 3 attempts") {
		t.Fatalf("body timeout must exhaust retries: %v", readErr)
	}
	dir, repos := missingFixture(t)
	res, err := forgeFolder(context.Background(), dir, repos, fakeSourceMap{
		states: map[string]map[int]issueState{"owner/ok": {1: issueDone}},
		errs:   map[string]error{"owner/missing": readErr},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkFailureReason(t, res, "owner/missing", "call-deadline")
}

type forgeSourceFunc func(context.Context, string, []int) (map[int]issueState, error)

func (f forgeSourceFunc) States(ctx context.Context, repo string, numbers []int) (map[int]issueState, error) {
	return f(ctx, repo, numbers)
}

func TestForgeExpiredRunDoesNotCallSource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A source that ignores cancellation exposes unwanted calls even when the
	// HTTP client itself refuses to send a cancelled request.
	source := forgeSourceFunc(func(context.Context, string, []int) (map[int]issueState, error) {
		t.Error("source called after run expired")
		return map[int]issueState{1: issueDone}, nil
	})
	refs := map[string][]forgeRef{"N": {{Repo: "owner/repo", Number: 1}}}
	if _, _, _, err := fetchStates(ctx, source, refs, map[string]int{}); err == nil {
		t.Error("expired run with no successful read must fail")
	}
}

func TestForgeFailureOrder(t *testing.T) {
	fake, source := newFakeForge(t)
	fake.issues = map[string]map[int]string{"owner/ok": {1: "closed"}}
	fake.replies = map[string]fakeForgeReply{
		"owner/abroken": {status: 422}, "owner/zbroken": {status: 503},
	}
	fake.delays = map[string]time.Duration{"owner/abroken": 50 * time.Millisecond}
	refs := map[string][]forgeRef{"N": {
		{Repo: "owner/zbroken", Number: 1}, {Repo: "owner/ok", Number: 1}, {Repo: "owner/abroken", Number: 1},
	}}
	counts := map[string]int{}
	states, missing, failed, err := fetchStates(context.Background(), source, refs, counts)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 2 || failed[0].Repo != "owner/abroken" || failed[1].Repo != "owner/zbroken" {
		t.Fatalf("failures not in repository order: %v", failed)
	}
	if len(missing) != 0 || len(states) != 1 || !maps.Equal(counts, map[string]int{"owner/ok": 1}) {
		t.Errorf("failed reads leaked into successful counts: states=%v counts=%v missing=%v", states, counts, missing)
	}
	res := forgeResult{FailedErr: map[string]string{}}
	res.recordFailed(failed)
	if got := failureReasons(t, res); !maps.Equal(got, map[string]string{"owner/abroken": "status", "owner/zbroken": "status"}) {
		t.Errorf("wrong ordered failure reasons: %v", got)
	}
}
