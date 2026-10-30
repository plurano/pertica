// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"strings"
	"testing"
)

func TestEvClosingStatesAndDoneGuard(t *testing.T) {
	dir := parityFolder(t)
	code, out, errOut := execOut("ev", "--dir", dir, `{"k":"state","node":"A","state":"dropped"}`)
	if code != 0 || out != "1 event(s) appended\n" {
		t.Fatalf("exit %d, out %q, stderr %q", code, out, errOut)
	}

	code, _, errOut = execOut("ev", "--dir", dir, `{"k":"state","node":"B","state":"done"}`)
	if code != 1 || !strings.Contains(errOut, "while dependencies are open: A (dropped)") {
		t.Fatalf("done without override must be refused: exit %d, stderr %q", code, errOut)
	}

	code, out, errOut = execOut("ev", "--dir", dir, `{"k":"state","node":"B","state":"done","override":"A was dropped"}`)
	if code != 0 || out != "1 event(s) appended\n" {
		t.Fatalf("done with override exit %d, out %q, stderr %q", code, out, errOut)
	}
}

func TestEvSupersededValidation(t *testing.T) {
	cases := map[string]string{
		"superseded without successor": `{"k":"state","node":"B","state":"superseded"}`,
		"superseded unknown successor": `{"k":"state","node":"B","state":"superseded","successor":"ZZ"}`,
		"superseded self cycle":        `{"k":"state","node":"B","state":"superseded","successor":"B"}`,
		"idea with successor":          `{"k":"state","node":"B","state":"idea","successor":"A"}`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			dir := parityFolder(t)
			check := unchangedFiles(t, dir)
			if code, _, _ := execOut("ev", "--dir", dir, line); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			check()
		})
	}

	dir := parityFolder(t)
	code, out, errOut := execOut("ev", "--dir", dir, `{"k":"state","node":"B","state":"superseded","successor":"A"}`)
	if code != 0 || out != "1 event(s) appended\n" {
		t.Fatalf("exit %d, out %q, stderr %q", code, out, errOut)
	}
}

func checkDroppedNodeStatus(t *testing.T, n nodeStatus, ok bool) {
	t.Helper()
	if !ok || n.State != "dropped" || n.Kind != "closed" || n.Finished {
		t.Fatalf("dropped node status: %+v", n)
	}
}

func checkSupersededNodeStatus(t *testing.T, n nodeStatus, ok bool, wantSucc string) {
	t.Helper()
	if !ok || n.State != "superseded" || n.Successor != wantSucc || n.Kind != "closed" || n.Finished {
		t.Fatalf("superseded node status: %+v", n)
	}
}

func TestStatusJSONClosingStates(t *testing.T) {
	dir := parityFolder(t)
	if code, _, errOut := execOut("ev", "--dir", dir,
		`{"k":"state","node":"A","state":"dropped"}`,
		`{"k":"state","node":"B","state":"superseded","successor":"C"}`); code != 0 {
		t.Fatal(errOut)
	}
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatal(errOut)
	}
	doc := statusOut(t, dir)
	nodes := make(map[string]nodeStatus, len(doc.Nodes))
	for _, n := range doc.Nodes {
		nodes[n.ID] = n
	}
	nA, okA := nodes["A"]
	checkDroppedNodeStatus(t, nA, okA)
	nB, okB := nodes["B"]
	checkSupersededNodeStatus(t, nB, okB, "C")
	if doc.Totals["closed"] != 2 {
		t.Fatalf("totals[closed] = %d, want 2", doc.Totals["closed"])
	}
}
