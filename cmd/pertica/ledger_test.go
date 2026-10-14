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
)

func ledgerNode(id, state string, answers []string, extra map[string]any) map[string]any {
	n := map[string]any{"id": id, "group": "g", "kind": "implementation", "state": state, "title": id, "next": "",
		"deps": []string{}, "gain": 3, "effort": 2, "answers": answers}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

// ledgerFixture plants one node per rule and a ledger that verifies some of
// their answers, plus one verified answer no node links.
func ledgerFixture(t *testing.T) string {
	t.Helper()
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
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)
	mustWrite(t, filepath.Join(dir, ledgerName), []byte(`{
  "a-1-verified": {}, "b-1-verified": {}, "b-2-verified": {}, "c-1-verified": {}, "d-1-verified": {},
  "e-1-verified": {}, "g-1-verified": {}, "u-1-verified": {}, "s-1-verified": {}, "n-1": {},
  "q-1-verified": {}
}`))
	return dir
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
		"not json":       `{"a-1-verified": `,
		"a number":       `7`,
		"a list of ints": `[1, 2]`,
		"id not text":    `{"answers": [{"id": 3}]}`,
		"entry no id":    `[{"answer": "a-1-verified"}]`,
		"blank id":       `{" ": {}}`,
		"trailing data":  `{} {}`,
	} {
		dir := ledgerFixture(t)
		mustWrite(t, filepath.Join(dir, ledgerName), []byte(text))
		if _, err := ledgerFolder(context.Background(), dir); err == nil {
			t.Errorf("%s: %s was accepted", name, text)
		}
	}
	for name, text := range map[string]string{
		"object by id":    `{"a-1-verified": {"at": "x"}}`,
		"list of entries": `[{"id": "a-1-verified"}]`,
		"wrapped entries": `{"answers": [{"id": "a-1-verified", "by": "c"}]}`,
		"empty":           `{}`,
	} {
		ids, err := ledgerIDs([]byte(text))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if name != "empty" && !ids["a-1-verified"] {
			t.Errorf("%s: ids %v", name, ids)
		}
	}
}
