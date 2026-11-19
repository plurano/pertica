// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package plan

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/plurano/pertica"
)

func full(extra map[string]any) map[string]any {
	fields := map[string]any{"group": "g", "kind": "k", "title": "t", "next": "", "gain": int64(3), "effort": int64(2)}
	for k, v := range extra {
		fields[k] = v
	}
	return fields
}

func TestCheckAccepts(t *testing.T) {
	cases := map[string]map[string]any{
		"plain node":          full(nil),
		"scale minimum":       full(map[string]any{"gain": int64(1), "effort": 1, "recurs": int64(0)}),
		"scale maximum":       full(map[string]any{"gain": int64(5), "effort": int32(5), "recurs": int64(2)}),
		"units_done at units": full(map[string]any{"units": int64(3), "units_done": int64(3), "consumers": int64(0)}),
		"class and goal":      full(map[string]any{"class": "survival", "goal": "J"}),
		"null class and goal": full(map[string]any{"class": nil, "goal": nil, "recurs": nil}),
		"lowest maturity":     full(map[string]any{"maturity": map[string]any{"level": int64(0), "name": "seed", "release": nil}}),
		"highest maturity":    full(map[string]any{"maturity": map[string]any{"level": int64(3), "name": "released"}}),
		"no clones":           full(map[string]any{"clones": map[string]any{"groups": int64(0), "copies": int64(0)}}),
		"clones with hashes": full(map[string]any{"clones": map[string]any{"groups": int64(2), "copies": int64(3),
			"hashes": []any{"a1", "b2"}, "commit": "599d55c"}}),
		"reuse adopt": full(map[string]any{"reuse": map[string]any{"verdict": "adopt", "candidate": "github.com/cenkalti/backoff/v5",
			"loc_replaced": int64(110), "consumers": int64(3), "licence": "MIT"}}),
		"reuse review unmeasured": full(map[string]any{"reuse": map[string]any{"verdict": "review", "candidate": "lexopt"}}),
		"clones at hash cap": full(map[string]any{"clones": map[string]any{"groups": int64(1), "copies": int64(1),
			"hashes": hashes(MaxCloneHashes)}}),
		"repo on add":            full(map[string]any{"repo": "lusoris/k8s"}),
		"repo 100 char boundary": full(map[string]any{"repo": strings.Repeat("a", 100) + "/" + strings.Repeat("b", 100)}),
		"repo punctuation":       full(map[string]any{"repo": "a.b_c-d/e.f_g-h"}),
	}
	for name, fields := range cases {
		if err := Check(true, fields); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Check(false, map[string]any{"next": "x"}); err != nil {
		t.Errorf("set of one field: %v", err)
	}
	for _, repo := range []string{"lusoris/k8s", "cordanaLLM/praetor"} {
		if err := Check(false, map[string]any{"repo": repo}); err != nil {
			t.Errorf("set repo %q: %v", repo, err)
		}
	}
}

func TestCheckRefuses(t *testing.T) {
	cases := map[string]map[string]any{
		"gain above scale":       {"gain": int64(6)},
		"gain below scale":       {"gain": int64(0)},
		"effort as float":        {"effort": 2.0},
		"recurs above scale":     {"recurs": int64(3)},
		"gain as bool":           {"gain": true},
		"negative consumers":     {"consumers": int64(-1)},
		"units as text":          {"units": "3"},
		"units_done > units":     {"units": int64(3), "units_done": int64(4)},
		"unknown class":          {"class": "luxury"},
		"class as number":        {"class": int64(1)},
		"unknown goal":           {"goal": "K"},
		"parked as text":         {"parked": "yes"},
		"rank_input as text":     {"rank_input": "yes"},
		"merged_into empty":      {"merged_into": ""},
		"merged_into list":       {"merged_into": []any{"D8"}},
		"merged_into two ids":    {"merged_into": "D8,D9"},
		"maturity as text":       {"maturity": "released"},
		"maturity level high":    {"maturity": map[string]any{"level": int64(4), "name": "released"}},
		"maturity level <0":      {"maturity": map[string]any{"level": int64(-1), "name": "seed"}},
		"maturity name wrong":    {"maturity": map[string]any{"level": int64(0), "name": "released"}},
		"maturity no level":      {"maturity": map[string]any{"name": "seed"}},
		"clones as number":       {"clones": int64(3)},
		"clones no copies":       {"clones": map[string]any{"groups": int64(1)}},
		"clones copies < groups": {"clones": map[string]any{"groups": int64(2), "copies": int64(1)}},
		"clones negative":        {"clones": map[string]any{"groups": int64(-1), "copies": int64(-1)}},
		"clones hash text":       {"clones": map[string]any{"groups": int64(1), "copies": int64(1), "hashes": "a1"}},
		"clones empty hash":      {"clones": map[string]any{"groups": int64(1), "copies": int64(1), "hashes": []any{""}}},
		"reuse as text":          {"reuse": "adopt"},
		"reuse verdict keep":     {"reuse": map[string]any{"verdict": "keep", "candidate": "x"}},
		"reuse no candidate":     {"reuse": map[string]any{"verdict": "adopt"}},
		"reuse blank candidate":  {"reuse": map[string]any{"verdict": "adopt", "candidate": " "}},
		"reuse negative loc":     {"reuse": map[string]any{"verdict": "adopt", "candidate": "x", "loc_replaced": int64(-1)}},
		"reuse consumers text":   {"reuse": map[string]any{"verdict": "adopt", "candidate": "x", "consumers": "3"}},
		"clones over hash cap":   {"clones": map[string]any{"groups": int64(1), "copies": int64(1), "hashes": hashes(MaxCloneHashes + 1)}},
		"repo no slash":          {"repo": "k8s"},
		"repo two slashes":       {"repo": "a/b/c"},
		"repo with space":        {"repo": "own er/x"},
		"repo empty name":        {"repo": "x/"},
		"repo empty owner":       {"repo": "/x"},
		"repo as number":         {"repo": 42},
		"repo owner 101 chars":   {"repo": strings.Repeat("a", 101) + "/x"},
		"repo name 101 chars":    {"repo": "x/" + strings.Repeat("b", 101)},
	}
	for name, fields := range cases {
		if err := Check(false, fields); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := Check(true, map[string]any{"group": "g"}); err == nil {
		t.Error("add without the required fields was accepted")
	}
}

// TestCheckNoDepsAccepts: a non-blank one-line reason up to 240 bytes, in ASCII or UTF-8, and null pass every check mode.
func TestCheckNoDepsAccepts(t *testing.T) {
	cases := map[string]any{
		"reason":             "first step of its goal",
		"surrounding spaces": " independent research ",
		"one byte":           "x",
		"240 bytes":          strings.Repeat("a", 240),
		"240 UTF-8 bytes":    strings.Repeat("é", 120),
		"null":               nil,
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) { checkNoDepsValue(t, value, false) })
	}
}

// TestCheckNoDepsRefuses: blank, multi-line, control-character, line-separator, non-string and over-long reasons fail every check mode.
func TestCheckNoDepsRefuses(t *testing.T) {
	cases := map[string]any{
		"empty":               "",
		"spaces":              "   ",
		"Unicode whitespace":  "\u2003\u00a0",
		"newline":             "first step\nnext line",
		"carriage return":     "first step\rnext line",
		"tab":                 "independent\tresearch",
		"NUL":                 "reason\x00",
		"DEL":                 "reason\x7f",
		"C1 control":          "reason\u0085",
		"line separator":      "first step\u2028next line",
		"paragraph separator": "first step\u2029next line",
		"241 bytes":           strings.Repeat("a", 241),
		"241 UTF-8 bytes":     strings.Repeat("a", 239) + "é",
		"number":              int64(1),
		"boolean":             true,
		"list":                []any{"independent research"},
		"object":              map[string]any{"reason": "independent research"},
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) { checkNoDepsValue(t, value, true) })
	}
}

// checkNoDepsValue runs one no_deps value through Check and CheckEntry for add and set and wants an error or none.
func checkNoDepsValue(t *testing.T, value any, wantError bool) {
	t.Helper()
	for _, mode := range []struct {
		name  string
		add   bool
		check func(bool, map[string]any) error
	}{
		{"fold add", true, Check}, {"fold set", false, Check},
		{"entry add", true, CheckEntry}, {"entry set", false, CheckEntry},
	} {
		t.Run(mode.name, func(t *testing.T) {
			fields := map[string]any{"no_deps": value}
			if mode.add {
				fields = full(fields)
			}
			err := mode.check(mode.add, fields)
			if wantError {
				if err == nil || !strings.HasPrefix(err.Error(), "no_deps ") {
					t.Fatalf("got %v, want an error naming no_deps", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("no_deps %v: %v", value, err)
			}
		})
	}
}

// TestRepoThroughGraph checks that a set event with a valid repo is applied
// and one with an invalid repo is refused as an invalid event, when wired
// with plan.Settable and plan.Check as cmd/pertica/folder.go does.
func TestRepoThroughGraph(t *testing.T) {
	opts := pertica.Options{
		Settable: Settable,
		CheckFields: func(kind pertica.EventKind, fields map[string]any) error {
			return Check(kind == pertica.EventAdd, fields)
		},
	}
	node := pertica.Node{
		ID:     "A",
		State:  pertica.StateIdea,
		Fields: full(nil),
	}
	g, err := pertica.New([]pertica.Node{node}, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, repo := range []string{"lusoris/k8s", "cordanaLLM/praetor"} {
		ev := pertica.Event{
			Kind:   pertica.EventSet,
			Node:   "A",
			Fields: map[string]any{"repo": repo},
		}
		if _, err := g.Step(ev); err != nil {
			t.Fatalf("set repo %q: %v", repo, err)
		}
		if got := g.Nodes()[0].Fields["repo"]; got != repo {
			t.Fatalf("repo field after set: got %v, want %q", got, repo)
		}
	}

	invalidEv := pertica.Event{
		Kind:   pertica.EventSet,
		Node:   "A",
		Fields: map[string]any{"repo": "k8s"},
	}
	_, err = g.Step(invalidEv)
	if !errors.Is(err, pertica.ErrInvalidEvent) {
		t.Fatalf("set invalid repo: got %v, want %v", err, pertica.ErrInvalidEvent)
	}
}

// TestCheckEntryNotBefore holds a not_before to the date rule a due follows:
// a date, or text that starts with one, passes, including a leap day and the
// last day of a year; a non-date, an impossible day, a number and empty text
// are refused with the field's name; null passes, so a set can clear it.
func TestCheckEntryNotBefore(t *testing.T) {
	for _, day := range []any{"2026-11-01", "2026-11-01T09:00", "2028-02-29", "2026-12-31", "0001-01-01", nil} {
		if err := CheckEntry(false, map[string]any{"not_before": day}); err != nil {
			t.Errorf("not_before %v: %v", day, err)
		}
	}
	for _, day := range []any{"next week", "2026-13-01", "2027-02-29", "2026-11-1", "", int64(20261101), []any{"2026-11-01"}} {
		err := CheckEntry(false, map[string]any{"not_before": day})
		if err == nil || !strings.HasPrefix(err.Error(), "not_before must be a date") {
			t.Errorf("not_before %v: got %v, want a not_before date error", day, err)
		}
	}
	err := CheckEntry(false, map[string]any{"due": "soon"})
	if err == nil || !strings.HasPrefix(err.Error(), "due must be a date") {
		t.Errorf("due soon: got %v, want a due date error", err)
	}
}

// TestNotBeforeThroughGraph checks that a set event may carry not_before when
// wired with plan.Settable as cmd/pertica/folder.go does.
func TestNotBeforeThroughGraph(t *testing.T) {
	opts := pertica.Options{Settable: Settable}
	g, err := pertica.New([]pertica.Node{{ID: "A", State: pertica.StateIdea, Fields: full(nil)}}, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ev := pertica.Event{Kind: pertica.EventSet, Node: "A", Fields: map[string]any{"not_before": "2026-11-01"}}
	if _, err := g.Step(ev); err != nil {
		t.Fatalf("set not_before: %v", err)
	}
	if got := g.Nodes()[0].Fields["not_before"]; got != "2026-11-01" {
		t.Fatalf("not_before after set: got %v, want 2026-11-01", got)
	}
}

func TestWholeNumber(t *testing.T) {
	for _, v := range []any{1, int64(1), int32(1)} {
		if n, ok := WholeNumber(v); !ok || n != 1 {
			t.Errorf("%T: %d, %v", v, n, ok)
		}
	}
	for _, v := range []any{1.0, "1", nil, true} {
		if _, ok := WholeNumber(v); ok {
			t.Errorf("%T %v counted as a whole number", v, v)
		}
	}
}

// hashes returns n distinct hash texts.
func hashes(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = fmt.Sprintf("h%d", i)
	}
	return out
}
