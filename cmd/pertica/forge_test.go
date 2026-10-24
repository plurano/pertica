// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plurano/pertica"
)

// fakeForge serves GitHub's issue listing for a few repositories, perPage
// issues per page with a Link header to the next page. It records every
// Authorization header, and fails the repositories named in broken.
type fakeForge struct {
	// issues holds per repository and number one word: open, reopened, closed
	// (as completed), closed-no-reason, merged and unmerged (pull requests),
	// or any other word as a closed issue with that word as its reason.
	issues  map[string]map[int]string
	perPage int
	broken  map[string]bool
	foreign bool
	mu      sync.Mutex
	auth    []string
	calls   map[string]int
	delays  map[string]time.Duration
	replies map[string]fakeForgeReply
	active  atomic.Int32
	peak    atomic.Int32
}

func (f *fakeForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/issues")
	f.calls[repo]++
	call := f.calls[repo]
	active := f.active.Add(1)
	f.peak.Store(max(f.peak.Load(), active))
	f.mu.Unlock()
	defer f.active.Add(-1)
	if f.reply(w, r, repo, call) {
		return
	}
	f.list(w, r, repo)
}

func (f *fakeForge) list(w http.ResponseWriter, r *http.Request, repo string) {
	if f.broken[repo] || r.URL.Query().Get("state") != "all" {
		http.Error(w, "boom", http.StatusInternalServerError)
		return
	}
	numbers := make([]int, 0, len(f.issues[repo]))
	for n := range f.issues[repo] {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	page := 1
	if raw := r.URL.Query().Get("page"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			http.Error(w, "bad page", http.StatusBadRequest)
			return
		}
		page = n
	}
	from, to := (page-1)*f.perPage, min(page*f.perPage, len(numbers))
	if to < len(numbers) {
		next := fmt.Sprintf("http://%s/repos/%s/issues?state=all&per_page=100&page=%d", r.Host, repo, page+1)
		if f.foreign {
			next = "http://elsewhere.example/steal"
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next", <x>; rel="last"`, next))
	}
	var out []map[string]any
	for _, n := range numbers[min(from, len(numbers)):max(to, min(from, len(numbers)))] {
		out = append(out, fakeIssue(n, f.issues[repo][n]))
	}
	if err := json.NewEncoder(w).Encode(out); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

type fakeForgeReply struct {
	status   int
	headers  map[string]string
	body     string
	failures int // zero means every attempt
}

func (f *fakeForge) reply(w http.ResponseWriter, r *http.Request, repo string, call int) bool {
	if delay := f.delays[repo]; delay > 0 {
		select {
		case <-r.Context().Done():
			return true
		case <-time.After(delay):
		}
	}
	reply, ok := f.replies[repo]
	if !ok || (reply.failures > 0 && call > reply.failures) {
		return false
	}
	for key, value := range reply.headers {
		w.Header().Set(key, value)
	}
	if reply.status != 0 {
		w.WriteHeader(reply.status)
	}
	if _, err := fmt.Fprint(w, reply.body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
	return true
}

// fakeIssue renders one entry of the listing as GitHub does.
func fakeIssue(n int, word string) map[string]any {
	issue := map[string]any{"number": n, "title": "t", "state": "closed", "state_reason": word}
	switch word {
	case "open":
		issue["state"], issue["state_reason"] = "open", nil
	case "reopened":
		issue["state"] = "open"
	case "closed":
		issue["state_reason"] = "completed"
	case "closed-no-reason":
		issue["state_reason"] = nil
	case "merged", "unmerged":
		var merged any
		if word == "merged" {
			merged = "2026-10-01T10:00:00Z"
		}
		issue["state_reason"], issue["pull_request"] = nil, map[string]any{"url": "u", "merged_at": merged}
	}
	return issue
}

func newFakeForge(t *testing.T) (*fakeForge, githubSource) {
	t.Helper()
	f := &fakeForge{perPage: 2, broken: map[string]bool{}, calls: map[string]int{}, issues: map[string]map[int]string{
		"cordanaLLM/praetor": {7: "open", 10: "closed", 11: "closed", 20: "closed", 60: "open", 61: "open", 66: "closed",
			70: "open", 71: "closed", 205: "closed", 906: "open"},
		"lusoris/praetor": {2: "closed", 6: "closed", 7: "open"},
		"plurano/pertica": {30: "closed"},
		"plurano/cistula": {40: "closed", 41: "open", 42: "open"},
		"x/y":             {5: "open"},
	}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return f, githubSource{base: server.URL, token: "test-token-value-91f2", client: server.Client(), maxPages: 10}
}

func forgeNode(id, state, issues string, extra map[string]any) map[string]any {
	n := map[string]any{"id": id, "group": "g", "kind": "implementation", "state": state, "title": id, "next": "",
		"deps": []string{}, "gain": 3, "effort": 2, "issues": issues}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

// forgeFixture covers every reference form and outcome.
func forgeFixture(t *testing.T) (string, repoMap) {
	t.Helper()
	nodes := []map[string]any{
		forgeNode("A", "idea", "#10, #11", nil),
		forgeNode("B", "in progress", "lusoris/praetor#2 #7; #205 #906 #66 (no public issue for W2/x)", nil),
		forgeNode("C", "idea", "lusoris/praetor#6 (paths only)", nil),
		forgeNode("D", "idea", "related: #20", nil),
		forgeNode("E", "idea", "no public issue yet", nil),
		forgeNode("F", "planned", "#30", map[string]any{"repo": "plurano/pertica"}),
		forgeNode("G", "planned", "#40, #41, #42", map[string]any{"group": "gx", "units": 12, "units_done": 3}),
		forgeNode("H", "done", "#10", nil),
		forgeNode("I", "idea", "#60 #61", nil),
		forgeNode("J", "idea", "#70; #71", map[string]any{"units": 2, "units_done": 1}),
		forgeNode("K", "idea", "#10 #80", nil),
		forgeNode("L", "idea", "see W2#3 and x/y#5 and decision #11", nil),
		forgeNode("M", "idea", "#10 #10 cordanaLLM/praetor#10", nil),
		forgeNode("N", "idea", "", nil),
	}
	dir := t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)
	return dir, repoMap{Default: DefaultForgeRepo, Groups: map[string]string{"gx": "plurano/cistula"}}
}

func TestForgeProposals(t *testing.T) {
	dir, repos := forgeFixture(t)
	fake, source := newFakeForge(t)
	res, err := forgeFolder(context.Background(), dir, repos, source)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"k":"state","node":"A","state":"done","ev":"forge: closed cordanaLLM/praetor#10, cordanaLLM/praetor#11"}`,
		`{"k":"set","node":"B","fields":{"units":5,"units_done":3}}`,
		`{"k":"state","node":"F","state":"done","ev":"forge: closed plurano/pertica#30"}`,
		`{"k":"note","node":"G","text":"forge: 1 of 3 issues closed"}`,
		`{"k":"state","node":"M","state":"done","ev":"forge: closed cordanaLLM/praetor#10"}`,
	}
	if !slices.Equal(res.Events, want) {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(res.Events, "\n"), strings.Join(want, "\n"))
	}
	// L is soft as a whole ("decision"), so its x/y#5 does not count; "W2#3" is no
	// reference. B's #7 follows lusoris/praetor#2 in its segment and belongs to it.
	checkForgeSummary(t, res)
	// One listing per repository the counted references name, every page of it:
	// the default repository has 11 issues at 2 per page.
	if fake.calls["cordanaLLM/praetor"] != 6 || fake.calls["lusoris/praetor"] != 2 || len(fake.calls) != 4 {
		t.Fatalf("calls %v", fake.calls)
	}
}

func checkForgeSummary(t *testing.T, res forgeResult) {
	t.Helper()
	wantForms := map[string]int{formExplicit: 2, formCarry: 1, formRepo: 1, formGroup: 3, formDefault: 14}
	if !maps.Equal(res.Refs.Forms, wantForms) || res.Refs.Soft != 4 || !slices.Equal(res.Refs.Carried, []string{"B lusoris/praetor#7"}) {
		t.Fatalf("refs %+v", res.Refs)
	}
	checkForgeOutcomes(t, res)
}

func checkForgeOutcomes(t *testing.T, res forgeResult) {
	t.Helper()
	if res.Refs.NodesSoftOnly != 3 || res.Refs.NodesTextOnly != 1 || res.Already != 1 ||
		!slices.Equal(res.Unknown, []string{"K cordanaLLM/praetor#80"}) {
		t.Fatalf("summary %+v", res)
	}
	if res.Done != 3 || res.Partial != 1 || res.Notes != 1 {
		t.Fatalf("counts done %d partial %d notes %d", res.Done, res.Partial, res.Notes)
	}
}

// TestForgeCarry checks the carry rule: a bare #N takes the last owner/repo
// named before it in its ;-segment, with or without its own #N; a ; ends the
// carry, a repository named after the #N does not reach back, and the carry
// comes before the node's repo field.
func TestForgeCarry(t *testing.T) {
	cases := []struct {
		issues string
		fields map[string]any
		want   []string
	}{
		{"lusoris/k8s #4850 #4852", nil, []string{"lusoris/k8s#4850 " + formCarry, "lusoris/k8s#4852 " + formCarry}},
		{"lusoris/praetor#2 #7; #8", nil, []string{"lusoris/praetor#2 " + formExplicit, "lusoris/praetor#7 " + formCarry, "cordanaLLM/praetor#8 " + formDefault}},
		{"#9 then lusoris/praetor", nil, []string{"cordanaLLM/praetor#9 " + formDefault}},
		{"x/y#1 #2; #3", map[string]any{"repo": "plurano/pertica"}, []string{"x/y#1 " + formExplicit, "x/y#2 " + formCarry, "plurano/pertica#3 " + formRepo}},
		{"a/b #1 c/d #2", nil, []string{"a/b#1 " + formCarry, "c/d#2 " + formCarry}},
		// A file path is no repository, nor is a name whose owner part GitHub
		// would not accept (the real graph's W19 reads this way).
		{"#884 (internal/router/arbiter.go headroom) #888", nil, []string{"cordanaLLM/praetor#884 " + formDefault, "cordanaLLM/praetor#888 " + formDefault}},
		{"see docs.example/x #5", nil, []string{"cordanaLLM/praetor#5 " + formDefault}},
	}
	for _, c := range cases {
		n := pertica.Node{ID: "X", Fields: map[string]any{"issues": c.issues}}
		for k, v := range c.fields {
			n.Fields[k] = v
		}
		sum := refSummary{Forms: map[string]int{}}
		var got []string
		for _, r := range nodeRefs(n, repoMap{Default: DefaultForgeRepo}, &sum) {
			got = append(got, r.String()+" "+r.Form)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.issues, got, c.want)
		}
	}
}

func TestForgeFailsClosed(t *testing.T) {
	dir, repos := forgeFixture(t)
	fake, source := newFakeForge(t)
	fake.broken["plurano/cistula"] = true
	res, err := forgeFolder(context.Background(), dir, repos, source)
	if err != nil {
		t.Fatalf("a failing repository must be skipped, got error: %v", err)
	}
	if !slices.Contains(res.Failed, "plurano/cistula") {
		t.Fatalf("res.Failed must contain plurano/cistula: %v", res.Failed)
	}
	if len(res.Events) == 0 {
		t.Fatal("other repositories' events must still be present")
	}

	fake.broken = map[string]bool{}
	source.maxPages = 5
	res, err = forgeFolder(context.Background(), dir, repos, source)
	if err != nil {
		t.Fatalf("exceeded maxPages repo must be skipped, got error: %v", err)
	}
	if !slices.Contains(res.Failed, "cordanaLLM/praetor") {
		t.Fatalf("res.Failed must contain cordanaLLM/praetor: %v", res.Failed)
	}
	if !strings.Contains(res.FailedErr["cordanaLLM/praetor"], "more than 5 pages") {
		t.Fatalf("res.FailedErr must contain 'more than 5 pages': %v", res.FailedErr["cordanaLLM/praetor"])
	}
}

// TestForgeRefusesForeignNextLink: a next link to another host is refused, and
// with every repository failing that way the run fails; the token never leaves.
func TestForgeRefusesForeignNextLink(t *testing.T) {
	dir, repos := forgeFixture(t)
	fake, source := newFakeForge(t)
	fake.foreign = true
	fake.issues["plurano/pertica"][31] = "open"
	fake.issues["plurano/pertica"][32] = "open"
	if _, err := forgeFolder(context.Background(), dir, repos, source); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("every repo failing with foreign next link must fail the run: %v", err)
	}
	for _, auth := range fake.auth {
		if auth != "Bearer test-token-value-91f2" {
			t.Fatalf("authorization %q", auth)
		}
	}
}

func TestForgeCommandDryRunAndApply(t *testing.T) {
	dir, _ := forgeFixture(t)
	fake, source := newFakeForge(t)
	t.Setenv("PERTICA_GITHUB_API", source.base)
	t.Setenv("GITHUB_TOKEN", source.token)
	reposFile := filepath.Join(t.TempDir(), "repos.json")
	mustWrite(t, reposFile, []byte(`{"default": "cordanaLLM/praetor", "groups": {"gx": "plurano/cistula"}}`))
	code, out, errOut := execOut("forge", "--dir", dir, "--repos", reposFile)
	if code != 0 || strings.Count(out, "\n") != 6 || !strings.Contains(out, `# {"refs":`) {
		t.Fatalf("dry run: exit %d, out %q, stderr %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, eventsName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a dry run wrote the event log")
	}
	if strings.Contains(out+errOut, source.token) {
		t.Fatal("the token reached the output")
	}
	checkForgeApply(t, dir, reposFile)
	checkForgeChangedCount(t, dir, reposFile, fake)
	if len(fake.calls) == 0 {
		t.Fatal("the command did not reach the fake forge")
	}
}

// checkForgeApply applies the proposals, folds them, and checks that a second
// forge run proposes nothing new but the note on G.
func checkForgeApply(t *testing.T, dir, reposFile string) {
	t.Helper()
	code, out, errOut := execOut("forge", "--dir", dir, "--repos", reposFile, "--apply")
	if code != 0 || !strings.Contains(out, "# 5 event(s) appended") {
		t.Fatalf("apply: exit %d, out %q, stderr %q", code, out, errOut)
	}
	if code, out, _ := execOut("run", "--dir", dir); code != 0 || !strings.HasPrefix(out, "events applied: 5;") {
		t.Fatalf("run after apply: exit %d, %q", code, out)
	}
	// Issue states unchanged: no done, no units and no note again (pertica#10).
	code, out, _ = execOut("forge", "--dir", dir, "--repos", reposFile)
	if code != 0 || strings.Count(out, "\n") != 1 || !strings.Contains(out, `"proposed_done":0,"proposed_units":0,"proposed_notes":0,"notes_already_there":1`) {
		t.Fatalf("second run must propose nothing: exit %d, out %q", code, out)
	}
}

// checkForgeChangedCount closes one more of G's issues: the next run proposes
// exactly one new note, and once that is folded in, nothing again.
func checkForgeChangedCount(t *testing.T, dir, reposFile string, fake *fakeForge) {
	t.Helper()
	fake.mu.Lock()
	fake.issues["plurano/cistula"][41] = "closed"
	fake.mu.Unlock()
	code, out, _ := execOut("forge", "--dir", dir, "--repos", reposFile, "--apply")
	want := `{"k":"note","node":"G","text":"forge: 2 of 3 issues closed"}` + "\n"
	if code != 0 || !strings.HasPrefix(out, want) || !strings.Contains(out, "# 1 event(s) appended") {
		t.Fatalf("changed count: exit %d, out %q", code, out)
	}
	if code, _, _ := execOut("run", "--dir", dir); code != 0 {
		t.Fatalf("run after the new note: exit %d", code)
	}
	if code, out, _ := execOut("forge", "--dir", dir, "--repos", reposFile); code != 0 || strings.Count(out, "\n") != 1 {
		t.Fatalf("after the new note: exit %d, out %q", code, out)
	}
}

func TestForgeNoteIsNotRepeated(t *testing.T) {
	cases := []struct {
		next string
		want int
	}{
		{"", 1},
		{"write it", 1},
		{"write it | forge: 1 of 3 issues closed", 0},
		{"forge: 1 of 3 issues closed | review", 0},
		{"forge: 2 of 3 issues closed", 1},
		{"forge: 1 of 3 issues closed | forge: 2 of 3 issues closed", 0},
		{"forge: 1 of 4 issues closed", 1},
	}
	for _, c := range cases {
		var res forgeResult
		res.note(pertica.Node{ID: "G", Fields: map[string]any{"next": c.next}}, 3, 1)
		if len(res.Events) != c.want {
			t.Errorf("next %q: %d events, want %d", c.next, len(res.Events), c.want)
		}
	}
}

func TestForgeArgsAndRepoMap(t *testing.T) {
	for _, args := range [][]string{{"forge"}, {"forge", "--dir", "x", "--bogus"}, {"forge", "--dir", "x", "--repos"},
		{"forge", "--dir", "x", "--apply", "--apply"}} {
		if code, _, _ := execOut(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	dir := t.TempDir()
	for _, bad := range []string{`{"default": "not a repo"}`, `{"groups": {"g": "x"}}`, `{"other": 1}`, `[`} {
		path := filepath.Join(dir, "r.json")
		mustWrite(t, path, []byte(bad))
		if _, err := readRepoMap(context.Background(), path); err == nil {
			t.Errorf("repo map %q accepted", bad)
		}
	}
	if m, err := readRepoMap(context.Background(), ""); err != nil || m.Default != DefaultForgeRepo {
		t.Fatalf("no file: %+v %v", m, err)
	}
}

func TestForgeTokenComesFromTheEnvironment(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", " from-env ")
	if token, err := forgeToken(context.Background()); err != nil || token != "from-env" {
		t.Fatalf("token %q, %v", token, err)
	}
}

// TestForgeRefList: a node's forge ref list counts as references next to its
// issues field; entries that are not owner/repo#N are skipped, and the bound
// holds.
func TestForgeRefList(t *testing.T) {
	sum := refSummary{Forms: map[string]int{}}
	n := pertica.Node{ID: "T", Fields: map[string]any{
		"issues": "#4",
		"forge":  []any{"lusoris/thrustworthy#15", "lusoris/thrustworthy", "o/r#0", "https://github.com/o/r/issues/2", 7, "plurano/pertica#30"},
	}}
	refs := nodeRefs(n, repoMap{Default: "cordanaLLM/praetor"}, &sum)
	got := make([]string, 0, len(refs))
	for _, r := range refs {
		got = append(got, r.String()+" "+r.Form)
	}
	want := []string{"lusoris/thrustworthy#15 " + formRefList, "plurano/pertica#30 " + formRefList, "cordanaLLM/praetor#4 " + formDefault}
	if !slices.Equal(got, want) {
		t.Fatalf("refs %v, want %v", got, want)
	}
	if sum.Forms[formRefList] != 2 || sum.NodesWithRefs != 1 {
		t.Fatalf("summary %+v", sum)
	}
	long := make([]any, maxRefsPerNode+5)
	for i := range long {
		long[i] = fmt.Sprintf("o/r#%d", i+1)
	}
	if got := refListRefs(long, &refSummary{Forms: map[string]int{}}); len(got) != maxRefsPerNode {
		t.Fatalf("bound: %d refs from %d entries", len(got), len(long))
	}
}

// TestForgeRefListAsLoaded: a loaded graph holds a ref list as []string; the
// forge list counts in that form too.
func TestForgeRefListAsLoaded(t *testing.T) {
	n := pertica.Node{ID: "T", Fields: map[string]any{"forge": []string{"plurano/pertica#30"}}}
	refs := nodeRefs(n, repoMap{Default: "cordanaLLM/praetor"}, &refSummary{Forms: map[string]int{}})
	if len(refs) != 1 || refs[0].String() != "plurano/pertica#30" {
		t.Fatalf("refs %v", refs)
	}
}

func boundaryHandler(t *testing.T, calls *sync.Map) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/issues")
		val, _ := calls.LoadOrStore(repo, 0)
		count, ok := val.(int)
		if !ok {
			t.Errorf("call count for %s is %T, want int", repo, val)
			http.Error(w, "internal state error", http.StatusInternalServerError)
			return
		}
		page := count + 1
		calls.Store(repo, page)

		switch repo {
		case "owner/missing":
			http.Error(w, "not found", http.StatusNotFound)
		case "owner/multipage-404":
			if page == 1 {
				next := fmt.Sprintf("http://%s/repos/%s/issues?state=all&per_page=100&page=2", r.Host, repo)
				w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next))
				if err := json.NewEncoder(w).Encode([]map[string]any{fakeIssue(1, "open")}); err != nil {
					t.Errorf("encode response: %v", err)
				}
				return
			}
			http.Error(w, "not found on page 2", http.StatusNotFound)
		case "owner/ok":
			if err := json.NewEncoder(w).Encode([]map[string]any{fakeIssue(1, "closed")}); err != nil {
				t.Errorf("encode response: %v", err)
			}
		default:
			http.Error(w, "unexpected", http.StatusInternalServerError)
		}
	}
}

func checkPage1NotFound(t *testing.T, source githubSource) {
	t.Helper()
	_, err := source.States(context.Background(), "owner/missing")
	if err == nil || !errors.Is(err, errRepoNotFound) {
		t.Fatalf("page 1 404: got %v, want errRepoNotFound", err)
	}
}

func checkPage2NotFound(t *testing.T, source githubSource) {
	t.Helper()
	_, err := source.States(context.Background(), "owner/multipage-404")
	if err == nil {
		t.Fatal("page 2 404: want error, got nil")
	}
	if errors.Is(err, errRepoNotFound) {
		t.Fatalf("page 2 404: must NOT wrap errRepoNotFound, got %v", err)
	}
	if !strings.Contains(err.Error(), "page 2: status 404") {
		t.Fatalf("page 2 404: want 'page 2: status 404', got %v", err)
	}
}

func checkPageOK(t *testing.T, source githubSource) {
	t.Helper()
	states, err := source.States(context.Background(), "owner/ok")
	if err != nil {
		t.Fatalf("200: want nil error, got %v", err)
	}
	if states[1] != issueDone {
		t.Fatalf("200: got states %v, want issue 1 done", states)
	}
}

func TestGitHubSource404Boundary(t *testing.T) {
	var calls sync.Map
	server := httptest.NewServer(boundaryHandler(t, &calls))
	t.Cleanup(server.Close)

	source := githubSource{base: server.URL, token: "test-token", client: server.Client(), maxPages: 10}
	checkPage1NotFound(t, source)
	checkPage2NotFound(t, source)
	checkPageOK(t, source)
}

type fakeSourceMap struct {
	states map[string]map[int]issueState
	errs   map[string]error
}

func (f fakeSourceMap) States(_ context.Context, repo string) (map[int]issueState, error) {
	if err, ok := f.errs[repo]; ok {
		return nil, err
	}
	if s, ok := f.states[repo]; ok {
		return s, nil
	}
	return nil, fmt.Errorf("status 404: %w", errRepoNotFound)
}

func missingFixture(t *testing.T) (string, repoMap) {
	t.Helper()
	nodes := []map[string]any{
		forgeNode("A", "idea", "owner/ok#1", nil),
		forgeNode("B", "idea", "owner/missing#10", nil),
		forgeNode("C", "idea", "owner/missing#20", nil),
	}
	dir := t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)
	return dir, repoMap{Default: "owner/ok"}
}

func TestForgeMissingRepoSkipped(t *testing.T) {
	dir, repos := missingFixture(t)
	source := fakeSourceMap{
		states: map[string]map[int]issueState{"owner/ok": {1: issueDone}},
		errs:   map[string]error{"owner/missing": fmt.Errorf("status 404: %w", errRepoNotFound)},
	}
	res, err := forgeFolder(context.Background(), dir, repos, source)
	if err != nil {
		t.Fatalf("forgeFolder failed: %v", err)
	}
	if res.Done != 1 || len(res.Events) != 1 {
		t.Fatalf("expected 1 done proposal for node A, got done=%d events=%v", res.Done, res.Events)
	}
	if !slices.Equal(res.Missing, []string{"owner/missing"}) {
		t.Fatalf("missing: got %v, want ['owner/missing']", res.Missing)
	}
	if len(res.Unknown) != 0 {
		t.Fatalf("references into missing repo must not appear in unknown: %v", res.Unknown)
	}
}

func TestForgeNon404RepoSkipped(t *testing.T) {
	dir, repos := missingFixture(t)
	for _, badErr := range []error{fmt.Errorf("status 500"), errors.New("network timeout")} {
		source := fakeSourceMap{
			states: map[string]map[int]issueState{"owner/ok": {1: issueDone}},
			errs:   map[string]error{"owner/missing": badErr},
		}
		res, err := forgeFolder(context.Background(), dir, repos, source)
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		if res.Done != 1 || len(res.Events) != 1 {
			t.Fatalf("expected 1 done proposal for node A, got done=%d events=%v", res.Done, res.Events)
		}
		if len(res.Missing) != 0 {
			t.Fatalf("missing must be empty, got %v", res.Missing)
		}
		if !slices.Equal(res.Failed, []string{"owner/missing"}) {
			t.Fatalf("failed: got %v, want ['owner/missing']", res.Failed)
		}
	}
}

func TestForgeMissingRepoCLIExitZeroAndStderr(t *testing.T) {
	dir, _ := missingFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/issues")
		if repo == "owner/missing" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode([]map[string]any{fakeIssue(1, "closed")}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	t.Setenv("PERTICA_GITHUB_API", server.URL)
	t.Setenv("GITHUB_TOKEN", "test-tok")
	reposFile := filepath.Join(t.TempDir(), "repos.json")
	mustWrite(t, reposFile, []byte(`{"default": "owner/ok"}`))

	code, out, errOut := execOut("forge", "--dir", dir, "--repos", reposFile)
	if code != 0 {
		t.Fatalf("exit code: got %d, want 0; stderr: %q", code, errOut)
	}
	wantStderr := "forge: owner/missing: not found (404), skipped\n"
	if errOut != wantStderr {
		t.Fatalf("stderr: got %q, want %q", errOut, wantStderr)
	}
	if !strings.Contains(out, `"missing":["owner/missing"]`) {
		t.Fatalf("output summary must contain missing list: %s", out)
	}
}

// slowPage3Handler serves pages 1 to 3 of owner/repo, one closed issue each;
// the first request for page 3 hangs until the client gives up.
func slowPage3Handler(t *testing.T, page3Calls *atomic.Int32) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		page, err := strconv.Atoi(cmp.Or(r.URL.Query().Get("page"), "1"))
		if err != nil || page < 1 || page > 3 {
			http.Error(w, "bad page", http.StatusBadRequest)
			return
		}
		if page == 3 && page3Calls.Add(1) == 1 {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		if page < 3 {
			next := fmt.Sprintf("http://%s/repos/owner/repo/issues?state=all&per_page=100&page=%d", r.Host, page+1)
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next))
		}
		if err := json.NewEncoder(w).Encode([]map[string]any{fakeIssue(page, "closed")}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}
}

func TestGitHubSourceRetriesTimedOutPage(t *testing.T) {
	var page3Calls atomic.Int32
	server := httptest.NewServer(slowPage3Handler(t, &page3Calls))
	t.Cleanup(server.Close)

	source := githubSource{
		base:        server.URL,
		token:       "test-tok",
		client:      server.Client(),
		maxPages:    10,
		callTimeout: 50 * time.Millisecond,
		backoff:     0,
	}
	states, err := source.States(context.Background(), "owner/repo")
	if err != nil {
		t.Fatalf("States failed: %v", err)
	}
	if len(states) != 3 {
		t.Fatalf("states len: got %d, want 3", len(states))
	}
	for i := 1; i <= 3; i++ {
		if states[i] != issueDone {
			t.Fatalf("issue %d state: got %v, want %v", i, states[i], issueDone)
		}
	}
	if calls := page3Calls.Load(); calls != 2 {
		t.Fatalf("page 3 calls: got %d, want 2", calls)
	}
}

func TestGitHubSourceRetries5xxBounded(t *testing.T) {
	var mu sync.Mutex
	calls503 := 0
	calls404 := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(r.URL.Path, "5xx") {
			calls503++
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			return
		}
		if strings.Contains(r.URL.Path, "404") {
			calls404++
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)

	source := githubSource{
		base:     server.URL,
		token:    "test-tok",
		client:   server.Client(),
		maxPages: 10,
		backoff:  0,
	}

	_, err := source.States(context.Background(), "owner/5xx")
	if err == nil || !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("503: want error containing 'after 3 attempts', got %v", err)
	}
	mu.Lock()
	c503 := calls503
	mu.Unlock()
	if c503 != maxPageAttempts {
		t.Fatalf("503 calls: got %d, want %d", c503, maxPageAttempts)
	}

	_, err = source.States(context.Background(), "owner/404")
	if err == nil || !errors.Is(err, errRepoNotFound) {
		t.Fatalf("404: want errRepoNotFound, got %v", err)
	}
	mu.Lock()
	c404 := calls404
	mu.Unlock()
	if c404 != 1 {
		t.Fatalf("404 calls: got %d, want 1", c404)
	}
}

func TestForgeFailingRepoNamedOthersReturned(t *testing.T) {
	dir, _ := missingFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/issues")
		if repo == "owner/missing" {
			http.Error(w, "server error", http.StatusInternalServerError)
			return
		}
		if err := json.NewEncoder(w).Encode([]map[string]any{fakeIssue(1, "closed")}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	t.Setenv("PERTICA_GITHUB_API", server.URL)
	t.Setenv("GITHUB_TOKEN", "test-tok")
	reposFile := filepath.Join(t.TempDir(), "repos.json")
	mustWrite(t, reposFile, []byte(`{"default": "owner/ok"}`))

	code, out, errOut := execOut("forge", "--dir", dir, "--repos", reposFile)
	if code != 0 {
		t.Fatalf("exit code: got %d, want 0; stderr: %q", code, errOut)
	}
	if !strings.Contains(out, `"failed":["owner/missing"]`) {
		t.Fatalf("output summary must contain failed list: %s", out)
	}
	if !strings.Contains(errOut, "forge: owner/missing:") || !strings.Contains(errOut, "skipped") {
		t.Fatalf("stderr must contain failure and skipped notice: %q", errOut)
	}
	if !strings.Contains(out, `{"k":"state","node":"A","state":"done"`) {
		t.Fatalf("node A done event must be present: %s", out)
	}
}

func TestForgeAllReposFailingErrors(t *testing.T) {
	dir, repos := missingFixture(t)
	source := fakeSourceMap{
		errs: map[string]error{
			"owner/ok":      fmt.Errorf("server 500"),
			"owner/missing": fmt.Errorf("server 503"),
		},
	}
	_, err := forgeFolder(context.Background(), dir, repos, source)
	if err == nil || !strings.Contains(err.Error(), "forge: every repository failed:") {
		t.Fatalf("all repos failing must return error: got %v", err)
	}
	// One repository failed and the other answered 404: nothing was read.
	source.errs["owner/missing"] = fmt.Errorf("status 404: %w", errRepoNotFound)
	if _, err := forgeFolder(context.Background(), dir, repos, source); err == nil {
		t.Fatal("a failure plus a 404 leaves nothing read and must fail the run")
	}
}
