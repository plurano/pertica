// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// testdata/history holds two synthetic folders with the same plan. legacy
// carries the two history shapes the reference accepted: a need- event with
// a node key, and a node with an empty answers list. clean has neither.

// historyFolder copies one fixture's graph into a fresh folder.
func historyFolder(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, dagName), mustRead(t, filepath.Join("testdata", "history", name, "program-dag.json")))
	return dir
}

// historyRun appends one fixture batch and runs; it returns the report.
func historyRun(t *testing.T, dir, name string, batch int) string {
	t.Helper()
	appendFile(t, filepath.Join(dir, eventsName), mustRead(t, filepath.Join("testdata", "history", name, fmt.Sprintf("events-%d.jsonl", batch))))
	code, out, errOut := execOut("run", "--dir", dir)
	if code != 0 {
		t.Fatalf("%s batch %d: exit %d, stderr %q", name, batch, code, errOut)
	}
	return out
}

// nodesWithout decodes program-dag.json's nodes with one key of one node removed.
func nodesWithout(t *testing.T, dir, id, key string) []map[string]any {
	t.Helper()
	var doc struct {
		Nodes []map[string]any `json:"nodes"`
	}
	if err := json.Unmarshal(mustRead(t, filepath.Join(dir, dagName)), &doc); err != nil {
		t.Fatal(err)
	}
	for _, n := range doc.Nodes {
		if n["id"] == id {
			delete(n, key)
		}
	}
	return doc.Nodes
}

func TestHistoryShapesReachTheCleanResult(t *testing.T) {
	legacy, clean := historyFolder(t, "legacy"), historyFolder(t, "clean")
	for batch := 1; batch <= 2; batch++ {
		got, want := historyRun(t, legacy, "legacy", batch), historyRun(t, clean, "clean", batch)
		if got != want {
			t.Fatalf("batch %d: legacy report\n%s\nclean report\n%s", batch, got, want)
		}
		gotStatus := statusWithoutTime(t, mustRead(t, filepath.Join(legacy, statusName)))
		if wantStatus := statusWithoutTime(t, mustRead(t, filepath.Join(clean, statusName))); !reflect.DeepEqual(gotStatus, wantStatus) {
			t.Fatalf("batch %d: status %v, want %v", batch, gotStatus, wantStatus)
		}
		if !reflect.DeepEqual(nodesWithout(t, legacy, "B", "answers"), nodesWithout(t, clean, "B", "answers")) {
			t.Fatalf("batch %d: graphs differ beyond B's answers", batch)
		}
		if batch == 1 && !strings.Contains(string(mustRead(t, filepath.Join(legacy, dagName))), `"answers": []`) {
			t.Fatal("the empty answers list was not kept on write")
		}
	}
	if code, report, errOut := execOut("run", "--dir", legacy); code != 0 || !strings.HasPrefix(report, "events applied: 0;") {
		t.Fatalf("rerun: exit %d, %q, %q", code, report, errOut)
	}
}

// TestHistoryNeedCloseIgnoresNode checks that a logged need- with a node key
// still closes the need on every node carrying it, as the reference did.
func TestHistoryNeedCloseIgnoresNode(t *testing.T) {
	dir := historyFolder(t, "legacy")
	historyRun(t, dir, "legacy", 1)
	out := historyRun(t, dir, "legacy", 2)
	if !strings.Contains(out, "\n  B ") || !strings.Contains(out, "\n  D ") {
		t.Fatalf("need- must reach B and D:\n%s", out)
	}
}

func TestHistoryAllowListIsNarrow(t *testing.T) {
	cases := map[string]string{
		"need- with another extra key": `{"k":"need-","need":"decision:x","colour":"red"}`,
		"need+ with an extra key":      `{"k":"need+","node":"A","need":"decision:x","other":"B"}`,
		"state with a second node key": `{"k":"state","node":"A","state":"done","node2":"B"}`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			dir := historyFolder(t, "clean")
			appendFile(t, filepath.Join(dir, eventsName), []byte(line+"\n"))
			check := unchangedFiles(t, dir)
			if code, _, errOut := execOut("run", "--dir", dir); code != 1 || !strings.Contains(errOut, "not a key of this event kind") {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			check()
		})
	}
}

func TestEvRefusesNeedCloseWithNode(t *testing.T) {
	dir := historyFolder(t, "legacy")
	historyRun(t, dir, "legacy", 1)
	check := unchangedFiles(t, dir)
	code, _, errOut := execOut("ev", "--dir", dir, `{"k":"need-","node":"B","need":"decision:x","ev":"answered"}`)
	if code != 1 || !strings.Contains(errOut, `key "node": not a key of this event kind`) {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	check()
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"need-","need":"decision:x","ev":"answered"}`); code != 0 {
		t.Fatalf("need- without node: exit %d, stderr %q", code, errOut)
	}
}
