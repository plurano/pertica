// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func publishNode(id, state string, extra map[string]any) map[string]any {
	n := map[string]any{"id": id, "group": "g", "kind": "implementation", "state": state, "title": "Title " + id,
		"next": "next of " + id, "deps": []string{}, "gain": 3, "effort": 2}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

const (
	repoPertica = "plurano/pertica"
	repoCistula = "plurano/cistula"
	repoK8s     = "lusoris/k8s"
)

// publishNodes plants one node per rule, in the source forms of the real
// graph: a milestone address, forge-no-milestone:, repo-state:, ledger: and
// free text.
func publishNodes() []map[string]any {
	return []map[string]any{
		publishNode("A", "idea", map[string]any{"source": "repo-state:" + repoPertica}),                 // create
		publishNode("B", "planned", map[string]any{"issues": repoPertica + "#5"}),                       // carried: none
		publishNode("E", "idea", map[string]any{"source": "repo-state:" + repoPertica}),                 // filter false
		publishNode("L", "idea", map[string]any{"source": "repo-state:" + repoPertica}),                 // not in the filter
		publishNode("P", "idea", map[string]any{"source": "repo-state:" + repoPertica, "parked": true}), // parked
		publishNode("C", "idea", map[string]any{"source": "repo-state:" + repoPertica, "deps": []string{"A", "D"}}),
		publishNode("X", "idea", map[string]any{"source": "repo-state:" + repoK8s, "deps": []string{"A"}}),
		publishNode("M", "idea", map[string]any{"source": "forge-no-milestone:" + repoCistula, "units_from_forge": true}),
		publishNode("M2", "idea", map[string]any{"source": "forge-no-milestone:" + repoCistula, "units_from_forge": true, "deps": []string{"M"}}),
		publishNode("R", "planned", map[string]any{"kind": "container", "source": "repo-state:" + repoCistula, "deps": []string{"K1", "K2"}}),
		publishNode("K1", "idea", map[string]any{"group": "gc"}), // repository from the group map
		publishNode("K2", "in progress", map[string]any{"group": "gc", "deps": []string{"K1"}}),
		publishNode("D", "done", map[string]any{"source": "repo-state:" + repoPertica}),
		publishNode("N", "idea", map[string]any{"group": "unmapped"}),                                        // no repository
		publishNode("G", "idea", map[string]any{"source": "ledger:example-20261014"}),                        // no repository
		publishNode("F", "idea", map[string]any{"source": "controller 2026-10-12 " + repoPertica + " work"}), // free text: none
	}
}

var publishFilterJSON = func() string {
	entries := []string{`"E": {"publish": false, "reason": "embargoed"}`}
	for _, id := range []string{"A", "B", "P", "C", "X", "M", "M2", "R", "K1", "K2", "D", "N", "G", "F"} {
		entries = append(entries, fmt.Sprintf(`%q: {"publish": true, "reason": "open work"}`, id))
	}
	return `{"nodes": {` + strings.Join(entries, ", ") + `}}`
}()

const publishSnapshotJSON = `{"repos": {"plurano/pertica": {"issues": [{"n": 5, "m": null}], "prs": [], "milestones": []}}}`

func publishFixture(t *testing.T, nodes []map[string]any, snapshot string) (dir, filterPath, snapPath, reposPath string) {
	t.Helper()
	dir, files := t.TempDir(), t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)
	filterPath, snapPath, reposPath = filepath.Join(files, "filter.json"), filepath.Join(files, "forge.json"), filepath.Join(files, "repos.json")
	mustWrite(t, filterPath, []byte(publishFilterJSON))
	mustWrite(t, snapPath, []byte(snapshot))
	mustWrite(t, reposPath, []byte(`{"default": "cordanaLLM/praetor", "groups": {"gc": "plurano/cistula"}}`))
	return dir, filterPath, snapPath, reposPath
}

func runPublish(t *testing.T, nodes []map[string]any, snapshot string) publishResult {
	t.Helper()
	dir, filterPath, snapPath, reposPath := publishFixture(t, nodes, snapshot)
	res, err := publishPaths(context.Background(), dir, filterPath, snapPath, reposPath)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// planned finds the planned object of a node, or fails.
func planned(t *testing.T, res publishResult, id string) plannedObject {
	t.Helper()
	for _, objects := range res.Repos {
		for _, o := range objects {
			if o.Node == id {
				return o
			}
		}
	}
	t.Fatalf("node %s is not planned; result %+v", id, res)
	return plannedObject{}
}

func notPlanned(t *testing.T, res publishResult, id string) {
	t.Helper()
	for _, objects := range res.Repos {
		for _, o := range objects {
			if o.Node == id {
				t.Fatalf("node %s is planned: %+v", id, o)
			}
		}
	}
}

func TestPublishCreatesInEmptyRepo(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	a := planned(t, res, "A")
	if a.Repo != repoPertica || a.Kind != "issue" || a.Action != "create" || a.Title != "Title A" || !strings.Contains(a.Body, "next of A") {
		t.Fatalf("A: %+v", a)
	}
	if x := planned(t, res, "X"); x.Repo != repoK8s || x.Action != "create" {
		t.Fatalf("X in a repository the snapshot lacks: %+v", x)
	}
}

func TestPublishReferencedNodeIsNone(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	if b := planned(t, res, "B"); b.Action != "none" || b.Carried != repoPertica+"#5" {
		t.Fatalf("B: %+v", b)
	}
}

func TestPublishFilterRefuses(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	notPlanned(t, res, "E")
	notPlanned(t, res, "L")
	if !slices.Contains(res.Summary.Refused, "E: embargoed") || !slices.Contains(res.Summary.Unlisted, "L") {
		t.Fatalf("summary %+v", res.Summary)
	}
}

func TestPublishSkipsParkedDoneAndUnplaced(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	for _, id := range []string{"P", "D", "N", "G", "F"} {
		notPlanned(t, res, id)
	}
	if !slices.Equal(res.Summary.Parked, []string{"P"}) || !slices.Equal(res.Summary.Unplaced, []string{"N", "G", "F"}) {
		t.Fatalf("summary %+v", res.Summary)
	}
}

func TestPublishDepsInsideRepoBlockedBy(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	// D is done: no blocker.
	if c := planned(t, res, "C"); !slices.Equal(c.BlockedBy, []string{"A"}) || len(c.References) != 0 {
		t.Fatalf("C: %+v", c)
	}
}

func TestPublishCrossRepoDepIsReference(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	x := planned(t, res, "X")
	if len(x.BlockedBy) != 0 || !slices.Equal(x.References, []string{"depends on " + repoPertica + ": A Title A"}) {
		t.Fatalf("X: %+v", x)
	}
	if !strings.Contains(x.Body, "depends on "+repoPertica+": A Title A") {
		t.Fatalf("X body %q", x.Body)
	}
}

func TestPublishContainerIsMilestone(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	for _, id := range []string{"M", "M2", "R"} {
		if m := planned(t, res, id); m.Repo != repoCistula || m.Kind != "milestone" || m.Action != "create" || len(m.BlockedBy) != 0 {
			t.Fatalf("%s: %+v", id, m)
		}
	}
	if m2 := planned(t, res, "M2"); !slices.Equal(m2.Follows, []string{"M"}) {
		t.Fatalf("M2 follows %v, want [M]", m2.Follows)
	}
	if got := res.Summary; got.Create != 8 || got.None != 1 || got.Update != 0 {
		t.Fatalf("counts %+v", got)
	}
}

// TestPublishContainerMembersJoinIt: a container's deps are its members; they
// join its milestone and keep their own deps as blockers.
func TestPublishContainerMembersJoinIt(t *testing.T) {
	res := runPublish(t, publishNodes(), publishSnapshotJSON)
	for _, id := range []string{"K1", "K2"} {
		if k := planned(t, res, id); k.Repo != repoCistula || k.Kind != "issue" || k.Milestone != "R" || k.Action != "create" {
			t.Fatalf("%s: %+v", id, k)
		}
	}
	if k2 := planned(t, res, "K2"); !slices.Equal(k2.BlockedBy, []string{"K1"}) {
		t.Fatalf("K2: %+v", k2)
	}
}

// TestPublishRerunAfterCreateIsEmpty carries every created item on the forge:
// the nodes name their new issues, the container its milestone.
func TestPublishRerunAfterCreateIsEmpty(t *testing.T) {
	nodes := publishNodes()
	carried := map[string]map[string]any{
		"A": {"forge": []string{repoPertica + "#10"}}, "C": {"forge": []string{repoPertica + "#11"}},
		"X": {"forge": []string{repoK8s + "#1"}}, "M": {"source": "https://github.com/plurano/cistula/milestone/3"},
		"M2": {"source": "https://github.com/plurano/cistula/milestone/5"}, "R": {"source": "https://github.com/plurano/cistula/milestone/4"},
		"K1": {"forge": []string{repoCistula + "#20"}}, "K2": {"forge": []string{repoCistula + "#21"}},
	}
	for _, n := range nodes {
		for k, v := range carried[text(n["id"])] {
			n[k] = v
		}
	}
	snapshot := `{"repos": {
  "plurano/pertica": {"issues": [{"n": 5, "m": null}, {"n": 10, "m": null}, {"n": 11, "m": null}], "prs": [], "milestones": []},
  "lusoris/k8s": {"issues": [{"n": 1, "m": null}], "prs": [], "milestones": []},
  "plurano/cistula": {"issues": [{"n": 20, "m": 4}, {"n": 21, "m": 4}], "prs": [], "milestones": [3, 4, 5]}}}`
	res := runPublish(t, nodes, snapshot)
	if res.Summary.Create != 0 || res.Summary.Update != 0 || res.Summary.None != 9 {
		t.Fatalf("rerun %+v", res.Summary)
	}
	// A child issue outside its milestone is an update.
	snapshot = strings.Replace(snapshot, `{"n": 21, "m": 4}`, `{"n": 21, "m": null}`, 1)
	res = runPublish(t, nodes, snapshot)
	if k2 := planned(t, res, "K2"); k2.Action != "update" || res.Summary.Update != 1 {
		t.Fatalf("K2 off its milestone: %+v, %+v", k2, res.Summary)
	}
}

func TestPublishRefusesMalformed(t *testing.T) {
	filters := map[string]string{
		"filter not json":     `{"nodes": `,
		"filter a list":       `[{"id": "A", "publish": true}]`,
		"filter no publish":   `{"nodes": {"A": {"reason": "x"}}}`,
		"filter publish text": `{"nodes": {"A": {"publish": "yes", "reason": "x"}}}`,
		"filter extra key":    `{"nodes": {"A": {"publish": true, "reason": "x", "why": 1}}}`,
		"filter trailing":     `{"nodes": {}} {}`,
	}
	snapshots := map[string]string{
		"snapshot not json":    `{"repos": `,
		"snapshot no repos":    `{"issues": []}`,
		"snapshot bad repo":    `{"repos": {"pertica": {"issues": [], "prs": [], "milestones": []}}}`,
		"snapshot issue no n":  `{"repos": {"a/b": {"issues": [{"m": 1}], "prs": [], "milestones": []}}}`,
		"snapshot issue n = 0": `{"repos": {"a/b": {"issues": [{"n": 0, "m": null}], "prs": [], "milestones": []}}}`,
		"snapshot milestone 0": `{"repos": {"a/b": {"issues": [], "prs": [], "milestones": [0]}}}`,
	}
	for name, text := range filters {
		dir, filterPath, snapPath, reposPath := publishFixture(t, publishNodes(), publishSnapshotJSON)
		mustWrite(t, filterPath, []byte(text))
		if _, err := publishPaths(context.Background(), dir, filterPath, snapPath, reposPath); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, text := range snapshots {
		dir, filterPath, snapPath, reposPath := publishFixture(t, publishNodes(), text)
		if _, err := publishPaths(context.Background(), dir, filterPath, snapPath, reposPath); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestPublishCommand(t *testing.T) {
	dir, filterPath, snapPath, reposPath := publishFixture(t, publishNodes(), publishSnapshotJSON)
	code, out, errOut := execOut("publish", "--dir", dir, "--plan-filter", filterPath, "--forge", snapPath, "--repos", reposPath)
	if code != 0 || !strings.Contains(out, "create issue A ") || !strings.Contains(out, "# {") {
		t.Fatalf("text: exit %d, out %q, stderr %q", code, out, errOut)
	}
	code, out, errOut = execOut("publish", "--dir", dir, "--plan-filter", filterPath, "--forge", snapPath, "--repos", reposPath, "--json")
	var doc publishResult
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil || doc.Summary.Create != 8 {
		t.Fatalf("json: exit %d, out %q, stderr %q", code, out, errOut)
	}
	if code, _, _ = execOut("publish", "--dir", dir, "--forge", snapPath); code != 2 {
		t.Fatalf("missing --plan-filter gave exit %d, want 2", code)
	}
}

// TestPublishReadsTheCollectorShape: the snapshot is the planning folder's
// forge-items.json as graph_coverage.py writes it, with its read time, its gaps
// and the issues a pull request closes; strict decoding accepts that shape.
func TestPublishReadsTheCollectorShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "forge-items.json")
	data := `{"at": "2026-10-14T15:01:35", "gaps": [], "repos": {"o/r": {"issues": [{"n": 1, "m": 2}], "prs": [{"n": 3, "closes": [1]}], "milestones": [2]}}}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := readSnapshot(context.Background(), path)
	if err != nil || snap.At == "" || len(snap.Repos["o/r"].PRs) != 1 || len(snap.Repos["o/r"].PRs[0].Closes) != 1 {
		t.Fatalf("snapshot %+v, %v", snap, err)
	}
}

// TestRepoNameAllowsALeadingDot: GitHub repository names may start with a dot
// (cordanaLLM/.github); . and .. are never repository names.
func TestRepoNameAllowsALeadingDot(t *testing.T) {
	for name, want := range map[string]bool{"cordanaLLM/.github": true, "o/r": true, "o/.": false, "o/..": false, ".o/r": false, "o/": false} {
		if got := repoName.MatchString(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}

// A milestone of a repository whose name starts with a dot (an organisation's
// .github) is read like any other; . and .. are never repositories.
func TestSourceRepoDotRepository(t *testing.T) {
	cases := []struct {
		source    string
		repo      string
		milestone int
	}{
		{"https://github.com/jellysin/.github/milestone/2", "jellysin/.github", 2},
		{"https://github.com/o/r/milestone/7", "o/r", 7},
		{"https://github.com/o/../milestone/1", "", 0},
		{"https://github.com/o/./milestone/1", "", 0},
		{"repo-state:o/.github", "o/.github", 0},
	}
	for _, c := range cases {
		repo, milestone := sourceRepo(map[string]any{"source": c.source})
		if repo != c.repo || milestone != c.milestone {
			t.Errorf("%s: got %q %d, want %q %d", c.source, repo, milestone, c.repo, c.milestone)
		}
	}
}

// A node whose source is a forge milestone's address projects to that
// milestone even without units_from_forge: one the snapshot holds carries it
// (none), one it lacks is created as a milestone, never as an issue (dry run
// 2026-10-14: about 140 milestone nodes without the flag were planned as new
// issues, duplicates of their own milestones).
func TestPublishMilestoneSourceIsMilestone(t *testing.T) {
	nodes := []map[string]any{
		publishNode("A", "planned", map[string]any{"source": "https://github.com/plurano/pertica/milestone/7"}),
		publishNode("C", "planned", map[string]any{"source": "https://github.com/plurano/pertica/milestone/8"}),
	}
	snap := `{"repos": {"plurano/pertica": {"issues": [], "prs": [], "milestones": [7]}}}`
	res := runPublish(t, nodes, snap)
	if a := planned(t, res, "A"); a.Kind != "milestone" || a.Action != "none" || a.Carried != "plurano/pertica milestone 7" {
		t.Fatalf("A: %+v", a)
	}
	if c := planned(t, res, "C"); c.Kind != "milestone" || c.Action != "create" {
		t.Fatalf("C: %+v", c)
	}
}

// A node whose forge list names issues of two repositories is unplaced: no ref
// and no group fallback picks one; a source that names the repository places it.
func TestPublishMixedRefsUnplaced(t *testing.T) {
	nodes := []map[string]any{
		publishNode("A", "planned", map[string]any{"forge": []string{repoCistula + "#1", repoPertica + "#2"}}),
		publishNode("C", "planned", map[string]any{"forge": []string{repoCistula + "#1", repoPertica + "#2"}, "source": "repo-state:" + repoPertica}),
	}
	res := runPublish(t, nodes, publishSnapshotJSON)
	if !slices.ContainsFunc(res.Summary.Unplaced, func(s string) bool { return strings.HasPrefix(s, "A") }) {
		t.Fatalf("A not unplaced: %+v", res.Summary.Unplaced)
	}
	if c := planned(t, res, "C"); c.Repo != repoPertica {
		t.Fatalf("C: %+v", c)
	}
}
