// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// GA-15: closed is not done. An issue counts as done when closed as
// completed (or closed before GitHub recorded reasons), a pull request when
// merged; not_planned, duplicate and unmerged get their own count and a note.
// A done node whose issue is reopened gets a note. F02: the forge proposes no
// done that ev would refuse.

func stateFixture(t *testing.T) (string, repoMap) {
	t.Helper()
	deps := func(ids ...string) map[string]any { return map[string]any{"deps": ids} }
	nodes := []map[string]any{
		forgeNode("P1", "idea", "#1 #2", nil),
		forgeNode("P2", "idea", "#3 #4", nil),
		forgeNode("P3", "idea", "#5", nil),
		forgeNode("P4", "idea", "#6", nil),
		forgeNode("P5", "idea", "#7", nil),
		forgeNode("P6", "done", "#8", nil),
		forgeNode("P7", "done", "#9", nil),
		forgeNode("P8", "idea", "#1", deps("P3")),
		forgeNode("P9", "idea", "#1", deps("P1")),
	}
	dir := t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)
	return dir, repoMap{Default: "o/r"}
}

func stateForge(t *testing.T) (*fakeForge, githubSource) {
	t.Helper()
	fake, source := newFakeForge(t)
	fake.issues = map[string]map[int]string{"o/r": {1: "closed", 2: "merged", 3: "closed", 4: "not_planned",
		5: "duplicate", 6: "unmerged", 7: "closed-no-reason", 8: "reopened", 9: "open"}}
	return fake, source
}

func TestForgeClosedIsNotDone(t *testing.T) {
	dir, repos := stateFixture(t)
	_, source := stateForge(t)
	res, err := forgeFolder(context.Background(), dir, repos, source)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"k":"state","node":"P1","state":"done","ev":"forge: closed o/r#1, o/r#2"}`,
		`{"k":"note","node":"P2","text":"forge: closed, not done: o/r#4 (not_planned)"}`,
		`{"k":"set","node":"P2","fields":{"units":2,"units_done":1}}`,
		`{"k":"note","node":"P3","text":"forge: closed, not done: o/r#5 (duplicate)"}`,
		`{"k":"note","node":"P4","text":"forge: closed, not done: o/r#6 (unmerged)"}`,
		`{"k":"state","node":"P5","state":"done","ev":"forge: closed o/r#7"}`,
		`{"k":"note","node":"P6","text":"forge: reopened on a done node: o/r#8"}`,
		`{"k":"note","node":"P8","text":"forge: all 1 issues done, dependencies open: P3"}`,
		`{"k":"state","node":"P9","state":"done","ev":"forge: closed o/r#1"}`,
	}
	if !slices.Equal(res.Events, want) {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(res.Events, "\n"), strings.Join(want, "\n"))
	}
	wantNotDone := map[string]int{"not_planned": 1, "duplicate": 1, "unmerged": 1}
	if !maps.Equal(res.ClosedNotDone, wantNotDone) || res.Reopened != 1 || res.Held != 1 || res.Already != 2 ||
		res.Done != 3 || res.Partial != 1 || res.Notes != 5 {
		t.Fatalf("summary %+v", res)
	}
}

// TestForgeApplyPassesEntryChecks applies the proposals through ev: none is
// refused, and a second run proposes nothing.
func TestForgeApplyPassesEntryChecks(t *testing.T) {
	dir, _ := stateFixture(t)
	_, source := stateForge(t)
	t.Setenv("PERTICA_GITHUB_API", source.base)
	t.Setenv("GITHUB_TOKEN", source.token)
	reposFile := filepath.Join(t.TempDir(), "repos.json")
	mustWrite(t, reposFile, []byte(`{"default": "o/r"}`))
	if code, out, errOut := execOut("forge", "--dir", dir, "--repos", reposFile, "--apply"); code != 0 || !strings.Contains(out, "# 9 event(s) appended") {
		t.Fatalf("apply: exit %d, out %q, stderr %q", code, out, errOut)
	}
	if code, out, errOut := execOut("run", "--dir", dir); code != 0 || !strings.HasPrefix(out, "events applied: 9;") {
		t.Fatalf("run: exit %d, %q, %q", code, out, errOut)
	}
	if code, out, _ := execOut("forge", "--dir", dir, "--repos", reposFile); code != 0 || strings.Count(out, "\n") != 1 {
		t.Fatalf("second run must propose nothing: exit %d, out %q", code, out)
	}
}

func TestForgeRefusesUnknownCloseReason(t *testing.T) {
	dir, repos := stateFixture(t)
	fake, source := stateForge(t)
	fake.issues["o/r"][4] = "abandoned"
	if _, err := forgeFolder(context.Background(), dir, repos, source); err == nil || !strings.Contains(err.Error(), `issue 4: closed with reason "abandoned"`) {
		t.Fatalf("an unknown reason must fail the read: %v", err)
	}
}
