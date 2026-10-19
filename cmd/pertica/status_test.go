// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/plurano/pertica"
)

// testdata/status holds synthetic graphs (program-dag.json) and what the
// reference computes for them (expected.json): per node in file order, the
// tagged status of dag_sparse.full_status and the reach count of
// program_dag.reach, and the totals. gen_status.py wrote them once.

type expectedStatus struct {
	Nodes []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Reach  int    `json:"reach"`
	} `json:"nodes"`
	Totals map[string]int `json:"totals"`
}

func statusOut(t *testing.T, dir string) statusDoc {
	t.Helper()
	code, out, errOut := execOut("status", "--dir", dir, "--json")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	var doc statusDoc
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return doc
}

func TestStatusClosesCascade(t *testing.T) {
	for _, state := range []string{"idea", "done-partial", "done"} {
		dir := closesFolder(t, state)
		check := unchangedFiles(t, dir)
		doc := statusOut(t, dir)
		for _, n := range doc.Nodes[2:] {
			checkFollowerClosed(t, n, state == "done")
			checkNodeFields(t, n)
		}
		wantReach := 3
		if state == "done" {
			wantReach = 0
		}
		if doc.Nodes[1].Reach != wantReach {
			t.Fatalf("R %s reach %d, want %d", state, doc.Nodes[1].Reach, wantReach)
		}
		check()
	}
}

func checkFollowerClosed(t *testing.T, n nodeStatus, closed bool) {
	t.Helper()
	if !closed {
		if n.Finished || len(n.ClosedBy) != 0 {
			t.Fatalf("open or partial R must not close %s: %+v", n.ID, n)
		}
		return
	}
	if n.Kind != "done" || !n.Finished || !slices.Equal(n.ClosedBy, []string{"R"}) {
		t.Fatalf("closed follower %s: %+v", n.ID, n)
	}
}

func TestRunClosesCascade(t *testing.T) {
	dir := closesFolder(t, "idea")
	log := ""
	for _, state := range []string{"done", "idea"} {
		line := fmt.Sprintf("{\"k\":\"state\",\"node\":\"R\",\"state\":%q}\n", state)
		log += line
		appendFile(t, filepath.Join(dir, eventsName), []byte(line))
		if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
			t.Fatalf("run with R %s: %s", state, errOut)
		}
		if got := string(mustRead(t, filepath.Join(dir, eventsName))); got != log {
			t.Fatalf("derived closure wrote follower events: %s", got)
		}
		f, err := loadFolder(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if f.nodes[2].State != pertica.StateIdea {
			t.Fatalf("closure wrote follower state: %s", f.nodes[2].State)
		}
		st := f.status["F2"]
		if st.Finished != (state == "done") {
			t.Fatalf("stored status failed to derive or reopen F2: %+v", st)
		}
		checkFollowerClosed(t, statusOut(t, dir).Nodes[3], state == "done")
	}
}

// statusCase copies one status fixture's graph into a fresh folder.
func statusCase(t *testing.T, name string) (string, expectedStatus) {
	t.Helper()
	src := filepath.Join("testdata", "status", name)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, dagName), mustRead(t, filepath.Join(src, "program-dag.json")))
	var want expectedStatus
	if err := json.Unmarshal(mustRead(t, filepath.Join(src, "expected.json")), &want); err != nil {
		t.Fatal(err)
	}
	return dir, want
}

func TestStatusParityWithReference(t *testing.T) {
	for _, name := range []string{"parity", "legacy", "random"} {
		t.Run(name, func(t *testing.T) {
			dir, want := statusCase(t, name)
			doc := statusOut(t, dir)
			if len(doc.Nodes) != len(want.Nodes) {
				t.Fatalf("%d nodes, want %d", len(doc.Nodes), len(want.Nodes))
			}
			for i, n := range doc.Nodes {
				w := want.Nodes[i]
				if n.ID != w.ID || n.Status != w.Status || n.Reach != w.Reach {
					t.Fatalf("node %d: got %s %q reach %d, want %s %q reach %d", i, n.ID, n.Status, n.Reach, w.ID, w.Status, w.Reach)
				}
			}
			if !reflect.DeepEqual(doc.Totals, want.Totals) {
				t.Fatalf("totals %v, want %v", doc.Totals, want.Totals)
			}
		})
	}
}

// TestStatusFieldsAgree checks that kind, finished and open say what the
// status text says, for every node of the random graph.
func TestStatusFieldsAgree(t *testing.T) {
	dir, _ := statusCase(t, "random")
	doc := statusOut(t, dir)
	for _, n := range doc.Nodes {
		checkNodeFields(t, n)
	}
	sum := 0
	for _, count := range doc.Totals {
		sum += count
	}
	if sum != len(doc.Nodes) || doc.Applied != 0 || doc.Pending != 0 {
		t.Fatalf("totals sum %d of %d nodes, applied %d, pending %d", sum, len(doc.Nodes), doc.Applied, doc.Pending)
	}
}

func checkNodeFields(t *testing.T, n nodeStatus) {
	t.Helper()
	st, err := pertica.ParseStatus(n.Status)
	if err != nil {
		t.Fatal(err)
	}
	if n.Kind != st.Kind.String() || n.Finished != st.Finished || !slices.Equal(n.Open, append([]string{}, st.Open...)) {
		t.Fatalf("%s: fields %q %v %v disagree with %q", n.ID, n.Kind, n.Finished, n.Open, n.Status)
	}
	if !slices.Equal(n.ClosedBy, st.ClosedBy) {
		t.Fatalf("%s: closed_by %v disagrees with %q", n.ID, n.ClosedBy, n.Status)
	}
	if n.Open == nil {
		t.Fatalf("%s: open must be a list, never null", n.ID)
	}
}

// TestStatusIsReadOnly runs status on a folder with a stored snapshot and
// pending events: nothing changes, and the statuses are those of the graph
// file, without the pending events.
func TestStatusIsReadOnly(t *testing.T) {
	dir := historyFolder(t, "legacy")
	historyRun(t, dir, "legacy", 1)
	appendFile(t, filepath.Join(dir, eventsName), mustRead(t, filepath.Join("testdata", "history", "legacy", "events-2.jsonl")))
	check := unchangedFiles(t, dir)
	doc := statusOut(t, dir)
	check()
	if doc.Applied != 3 || doc.Pending != 3 {
		t.Fatalf("applied %d, pending %d, want 3 and 3", doc.Applied, doc.Pending)
	}
	if n := doc.Nodes[1]; n.ID != "B" || n.Status != "waiting:decision:x" || !slices.Equal(n.Open, []string{"decision:x"}) {
		t.Fatalf("B before the pending need-: %+v", n)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 4 {
		t.Fatalf("folder holds %d entries (%v), want the three files and the lock file run made", len(entries), err)
	}
}

func TestStatusBoundaries(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, dagName), []byte(`{"nodes": []}`))
	doc := statusOut(t, dir)
	if doc.Nodes == nil || len(doc.Nodes) != 0 || len(doc.Totals) != 0 {
		t.Fatalf("empty graph: %+v", doc)
	}
	if _, err := os.Stat(filepath.Join(dir, statusName)); !os.IsNotExist(err) {
		t.Fatal("status wrote dag-status.json")
	}
	if _, err := os.Stat(filepath.Join(dir, lockName)); !os.IsNotExist(err) {
		t.Fatal("status created the lock file")
	}
	mustWrite(t, filepath.Join(dir, dagName), []byte(`{"nodes": [{"id": "A", "state": "done-partial", "deps": [], "needs": {"external:x": "t"}}]}`))
	if n := statusOut(t, dir).Nodes[0]; n.Status != "waiting:external:x+" || !n.Finished || n.Reach != 0 {
		t.Fatalf("done-partial with a need: %+v", n)
	}
}

func TestStatusRefuses(t *testing.T) {
	cases := map[string][2]string{
		"cycle":              {dagName, `{"nodes": [{"id": "A", "state": "idea", "deps": ["B"]}, {"id": "B", "state": "idea", "deps": ["A"]}]}`},
		"unknown dependency": {dagName, `{"nodes": [{"id": "A", "state": "idea", "deps": ["Z"]}]}`},
		"bad log line":       {eventsName, `{"k":"need+","node":"A","need":"decision:x","other":"B"}`},
		"applied beyond log": {statusName, `{"applied": 9, "at": "x", "status": {}}`},
	}
	for name, file := range cases {
		t.Run(name, func(t *testing.T) {
			dir := parityFolder(t)
			mustWrite(t, filepath.Join(dir, file[0]), []byte(file[1]))
			if code, out, _ := execOut("status", "--dir", dir, "--json"); code != 1 || out != "" {
				t.Fatalf("exit %d, out %q", code, out)
			}
		})
	}
	if code, _, _ := execOut("status", "--dir", t.TempDir(), "--json"); code != 1 {
		t.Fatalf("folder without a graph: exit %d", code)
	}
	for _, args := range [][]string{{"status", "--dir", "x"}, {"status", "--json"}, {"status", "--dir", "x", "--json", "--json"}, {"status", "--dir", "x", "--text"}} {
		if code, _, _ := execOut(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
