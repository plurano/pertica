// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func ledgerNode(id, state string, answers []string, extra map[string]any) map[string]any {
	n := map[string]any{"id": id, "group": "g", "kind": "implementation", "state": state, "title": id, "next": "",
		"deps": []string{}, "gain": 3, "effort": 2, "answers": answers}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

// ledgerJSON is a ledger in the controller's shape with the given answer ids.
func ledgerJSON(t *testing.T, ids ...string) []byte {
	t.Helper()
	answers := map[string]any{}
	for _, id := range ids {
		answers[id] = map[string]any{"answer": "text", "at": "2026-10-14T14:40:00"}
	}
	data, err := json.Marshal(map[string]any{"answers": answers})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// ledgerFixture plants one node per rule and a ledger that verifies some of
// their answers, plus one verified answer no node links.
func ledgerFixture(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	nodes := []map[string]any{
		ledgerNode("A", "idea", []string{"a-1", "a-2"}, nil),                     // one of two: done-partial
		ledgerNode("B", "in progress", []string{"b-1", "b-2"}, nil),              // both: done
		ledgerNode("C", "done-partial", []string{"c-1", "c-2"}, nil),             // one missing: stays
		ledgerNode("D", "done", []string{"d-1"}, nil),                            // done never moves
		ledgerNode("E", "idea", []string{"e-1"}, map[string]any{"parked": true}), // parked: skipped
		ledgerNode("GAP3", "idea", []string{"g-1"}, nil),                         // roll-up by id
		ledgerNode("U", "idea", []string{"u-1"}, map[string]any{"units_from_forge": true}),
		ledgerNode("S", "idea", []string{"s-1"}, map[string]any{"source": "forge-no-milestone:lusoris/k8s"}),
		ledgerNode("N", "idea", []string{"n-1"}, nil), // nothing verified: nothing
	}
	dir := t.TempDir()
	ids := []string{"a-1-verified", "b-1-verified", "b-2-verified", "c-1-verified", "d-1-verified",
		"e-1-verified", "g-1-verified", "u-1-verified", "s-1-verified", "n-1", "q-1-verified"}
	if err := writeLedgerFixture(ctx, dir, nodes, ledgerJSON(t, ids...)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// ledgerTextJSON is a ledger in the controller's shape with the given texts.
func ledgerTextJSON(t *testing.T, texts map[string]string) []byte {
	t.Helper()
	answers := map[string]any{}
	for id, text := range texts {
		answers[id] = map[string]any{"answer": text, "at": "2026-12-02T00:23:00"}
	}
	data, err := json.Marshal(map[string]any{"answers": answers})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// writeLedgerFixture writes the graph and its answers under one deadline.
func writeLedgerFixture(ctx context.Context, dir string, nodes []map[string]any, ledger []byte) error {
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		return err
	}
	if err := writeAtomic(ctx, filepath.Join(dir, dagName), data); err != nil {
		return err
	}
	return writeAtomic(ctx, filepath.Join(dir, ledgerName), ledger)
}

// TestLedgerFixtureDeadline checks that expired setup leaves neither file behind.
func TestLedgerFixtureDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	dir := t.TempDir()
	if err := writeLedgerFixture(ctx, dir, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("setup error = %v, want deadline exceeded", err)
	}
	check, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for _, name := range []string{dagName, ledgerName} {
		if _, exists, err := readOptional(check, filepath.Join(dir, name), maxLedgerBytes); err != nil || exists {
			t.Errorf("%s after expired setup: exists=%t, err=%v", name, exists, err)
		}
	}
}

// TestLedgerCloserRows checks that coverage closers and standalone no-work
// rows propose nothing. Mentions in done answers still count, and only real
// work blocked by a dependency appears in deps_open.
func TestLedgerCloserRows(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	nodes := []map[string]any{
		ledgerNode("D1", "planned", []string{}, nil),
		ledgerNode("D2", "idea", []string{"r-1", "r-2"}, map[string]any{"deps": []string{"D1"}}),
		ledgerNode("N", "idea", []string{"n-1"}, nil),
		ledgerNode("C", "idea", []string{"c-1", "c-2", "c-3"}, nil),
		ledgerNode("R", "idea", []string{"ok-1"}, nil),
		ledgerNode("S", "idea", []string{"ok-2"}, nil),
		ledgerNode("W", "idea", []string{"w-1"}, map[string]any{"deps": []string{"D1"}}),
	}
	dir := t.TempDir()
	ledger := ledgerTextJSON(t, map[string]string{
		"r-1-verified":  "verified (class: verification; coverage closer from x-closers): no-work: answer records the act done",
		"r-2-verified":  "verified (class: verification; coverage closer from y-candidates): ledger ruling/fact, no further work",
		"n-1-verified":  "verified (class: verification): no-work: answer records the act done",
		"c-1-verified":  "verified (class: verification; coverage closer from nucleus-coverage-closer-candidates-20261105)",
		"c-2-verified":  "verified (controller 17:15; class: verification; coverage closer for closer-refusals-engine): done R",
		"c-3-verified":  "verified (controller 05:18; class: verification; coverage closer from coverage-closers-10, evidence closers.txt): closed",
		"ok-1-verified": "verified: PR 7 merged to fix no-work detection",
		"ok-2-verified": "verified (class: verification): PR 9 merged to handle coverage closer rows",
		"w-1-verified":  "verified: done, PR 8 merged",
	})
	if err := writeLedgerFixture(ctx, dir, nodes, ledger); err != nil {
		t.Fatal(err)
	}
	res, err := ledgerFolder(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"k":"state","node":"R","state":"done","ev":"ledger ok-1-verified"}`,
		`{"k":"state","node":"S","state":"done","ev":"ledger ok-2-verified"}`,
	}
	if !slices.Equal(res.Events, want) {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(res.Events, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(res.DepsOpen, []string{"W: D1 (planned)"}) {
		t.Fatalf("deps_open %v, want [W: D1 (planned)]", res.DepsOpen)
	}
}

// TestLedgerSameBatch checks that only earlier events satisfy dependencies,
// including done-partial events, just as when appending the batch.
func TestLedgerSameBatch(t *testing.T) {
	a := ledgerNode("A", "planned", []string{"a"}, nil)
	b := ledgerNode("B", "planned", []string{"b"}, map[string]any{"deps": []string{"A"}})
	c := ledgerNode("C", "planned", []string{"b"}, map[string]any{"deps": []string{"B"}})
	partial := ledgerNode("A", "planned", []string{"a", "missing"}, nil)
	const (
		doneA = `{"k":"state","node":"A","state":"done","ev":"ledger a-verified"}`
		doneB = `{"k":"state","node":"B","state":"done","ev":"ledger b-verified"}`
		partA = `{"k":"state","node":"A","state":"done-partial","ev":"ledger a-verified"}`
	)
	for _, tc := range []struct {
		name   string
		nodes  []map[string]any
		events []string
		open   []string
		done   int
	}{
		{"earlier done", []map[string]any{a, b}, []string{doneA, doneB}, nil, 2},
		{"earlier partial", []map[string]any{partial, b}, []string{partA, doneB}, nil, 1},
		{"later done", []map[string]any{b, a}, []string{doneA}, []string{"B: A (planned)"}, 1},
		{"blocked predecessor", []map[string]any{b, c, a}, []string{doneA}, []string{"B: A (planned)", "C: B (planned)"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dir := t.TempDir()
			if err := writeLedgerFixture(ctx, dir, tc.nodes, ledgerJSON(t, "a-verified", "b-verified")); err != nil {
				t.Fatal(err)
			}
			res, err := ledgerFolder(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			if res.Done != tc.done || !slices.Equal(res.Events, tc.events) || !slices.Equal(res.DepsOpen, tc.open) {
				t.Errorf("got %+v, want %d done, events %v, deps_open %v", res, tc.done, tc.events, tc.open)
			}
			if _, err := appendEvents(ctx, dir, tc.events, time.Now()); err != nil {
				t.Fatalf("append expected batch: %v", err)
			}
		})
	}
}

// TestLedgerProposeDone checks that a blocked proposal records every blocker
// in dependency order without changing the count or events of earlier work.
func TestLedgerProposeDone(t *testing.T) {
	var res ledgerResult
	res.proposeDone("A", "ledger a-verified", nil)
	res.proposeDone("B", "ledger b-verified", []string{"Z (planned)", "C (idea)"})
	want := []string{`{"k":"state","node":"A","state":"done","ev":"ledger a-verified"}`}
	if res.Done != 1 || !slices.Equal(res.Events, want) || !slices.Equal(res.DepsOpen, []string{"B: Z (planned), C (idea)"}) {
		t.Fatalf("unexpected done proposals: %+v", res)
	}
}

func TestLedgerProposals(t *testing.T) {
	res, err := ledgerFolder(context.Background(), ledgerFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"k":"state","node":"A","state":"done-partial","ev":"ledger a-1-verified"}`,
		`{"k":"state","node":"B","state":"done","ev":"ledger b-1-verified, b-2-verified"}`,
	}
	if !slices.Equal(res.Events, want) {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(res.Events, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(res.Queued, []string{"q-1-verified"}) {
		t.Fatalf("queued %v, want [q-1-verified]", res.Queued)
	}
	if res.Done != 1 || res.Partial != 1 || res.Already != 1 || res.Parked != 1 || res.RollUps != 3 || res.Kept != 1 {
		t.Fatalf("summary %+v", res)
	}
}

// TestLedgerRollUpForms checks each roll-up mark on its own: none of them moves.
func TestLedgerRollUpForms(t *testing.T) {
	for _, id := range []string{"RP1", "RD12", "FC7", "GAP3"} {
		if !rollUp(id, nil) {
			t.Errorf("%s is a roll-up", id)
		}
	}
	for _, id := range []string{"RPX", "GAP", "W19", "FC7a"} {
		if rollUp(id, map[string]any{"source": "forge: milestone"}) {
			t.Errorf("%s is no roll-up", id)
		}
	}
}

// TestLedgerApplyThenRerunProposesNothing reruns with the applied events
// pending in the log, then again after run has folded them.
func TestLedgerApplyThenRerunProposesNothing(t *testing.T) {
	dir := ledgerFixture(t)
	ledgerDryRunAndApply(t, dir)
	for _, step := range []string{"pending", "folded"} {
		if step == "folded" {
			if code, out, errOut := execOut("run", "--dir", dir); code != 0 {
				t.Fatalf("run: exit %d, out %q, stderr %q", code, out, errOut)
			}
		}
		res, err := ledgerFolder(context.Background(), dir)
		if err != nil || len(res.Events) != 0 || res.Already != 2 || res.Kept != 2 {
			t.Fatalf("%s rerun proposes %v, %v; summary %+v", step, res.Events, err, res)
		}
	}
}

func ledgerDryRunAndApply(t *testing.T, dir string) {
	t.Helper()
	code, out, errOut := execOut("ledger", "--dir", dir)
	if code != 0 || strings.Count(out, "\n") != 3 || !strings.Contains(out, `"queued":["q-1-verified"]`) {
		t.Fatalf("dry run: exit %d, out %q, stderr %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, eventsName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a dry run wrote the event log")
	}
	if code, out, errOut = execOut("ledger", "--dir", dir, "--apply"); code != 0 || !strings.Contains(out, "# 2 event(s) appended") {
		t.Fatalf("apply: exit %d, out %q, stderr %q", code, out, errOut)
	}
	if code, _, _ = execOut("ledger", "--dir", dir, "--force"); code != 2 {
		t.Fatalf("an unknown flag gave exit %d, want 2", code)
	}
}

func TestLedgerRefusesMalformed(t *testing.T) {
	for name, text := range map[string]string{
		"not json":          `{"answers": `,
		"a list":            `[{"id": "a-1-verified"}]`,
		"no answers key":    `{"a-1-verified": {"answer": "t", "at": "x"}}`,
		"another top key":   `{"answers": {}, "more": 1}`,
		"answers a list":    `{"answers": [{"id": "a-1-verified"}]}`,
		"value not object":  `{"answers": {"a-1-verified": "t"}}`,
		"no answer string":  `{"answers": {"a-1-verified": {"at": "x"}}}`,
		"answer not string": `{"answers": {"a-1-verified": {"answer": 1, "at": "x"}}}`,
		"at not string":     `{"answers": {"a-1-verified": {"answer": "t", "at": 5}}}`,
		"no at":             `{"answers": {"a-1-verified": {"answer": "t"}}}`,
		"blank id":          `{"answers": {" ": {"answer": "t", "at": "x"}}}`,
		"trailing data":     `{"answers": {}} {}`,
	} {
		dir := ledgerFixture(t)
		mustWrite(t, filepath.Join(dir, ledgerName), []byte(text))
		if _, err := ledgerFolder(context.Background(), dir); err == nil {
			t.Errorf("%s: %s was accepted", name, text)
		}
	}
	ids, err := ledgerIDs([]byte(`{"answers": {"a-1-verified": {"answer": "t", "at": "2026-10-14T14:40:00"}}}`))
	if err != nil || len(ids) != 1 || !ids["a-1-verified"] {
		t.Fatalf("the controller's shape: %v, %v", ids, err)
	}
}
