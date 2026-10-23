// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// testdata/parity holds the outputs of the reference dag_sparse.py on a
// synthetic planning folder: the starting graph, two event batches, and per
// step the run report (score column stripped), program-dag.json (LF line
// endings) and dag-status.json (time replaced by "AT").

func execOut(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := execute(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path string, data []byte) {
	t.Helper()
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	mustWrite(t, path, append(existing, data...))
}

// parityFolder copies the reference's starting graph into a fresh folder.
func parityFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, dagName), mustRead(t, filepath.Join("testdata", "parity", "program-dag.json")))
	return dir
}

func statusWithoutTime(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var snap map[string]any
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatal(err)
	}
	snap["at"] = "AT"
	// The reference writes no prefix pin; pertica's own is checked by the lock tests.
	delete(snap, "applied_bytes")
	delete(snap, "applied_sha256")
	return snap
}

func TestParityWithReference(t *testing.T) {
	replayFixture(t, "parity", "batch-%d.jsonl")
}

// TestRealShapeByteIdentity replays testdata/realshape: 605 nodes with the
// field variety of the real planning graph (ref lists, needs, closed needs,
// evidence, floats, nested fields, non-ASCII text, nodes the writer
// normalizes) and two batches of every event kind. Its expected files were
// written by `pertica run` before the I/O rewrite, so the rewrite must
// reproduce them byte for byte.
func TestRealShapeByteIdentity(t *testing.T) {
	replayFixture(t, "realshape", "events-%d.jsonl")
}

// replayFixture runs a fixture folder's steps: step 0 on its program-dag.json,
// then each event batch appended and run, and compares the report, the graph
// file byte for byte and the statuses with the files recorded for each step.
func replayFixture(t *testing.T, name, batchPattern string) {
	t.Helper()
	golden := filepath.Join("testdata", name)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, dagName), mustRead(t, filepath.Join(golden, "program-dag.json")))
	for step := range 3 {
		if step > 0 {
			appendFile(t, filepath.Join(dir, eventsName), mustRead(t, filepath.Join(golden, fmt.Sprintf(batchPattern, step))))
		}
		code, out, errOut := execOut("run", "--dir", dir)
		want := string(mustRead(t, filepath.Join(golden, fmt.Sprintf("run-%d.txt", step))))
		if code != 0 || out != want {
			t.Fatalf("step %d: exit %d, stderr %q\n got:\n%s\nwant:\n%s", step, code, errOut, out, want)
		}
		if got, want := mustRead(t, filepath.Join(dir, dagName)), mustRead(t, filepath.Join(golden, fmt.Sprintf("dag-%d.json", step))); !bytes.Equal(got, want) {
			t.Fatalf("step %d: program-dag.json differs from the reference\n got:\n%s\nwant:\n%s", step, got, want)
		}
		got := statusWithoutTime(t, mustRead(t, filepath.Join(dir, statusName)))
		if want := statusWithoutTime(t, mustRead(t, filepath.Join(golden, fmt.Sprintf("status-%d.json", step)))); !reflect.DeepEqual(got, want) {
			t.Fatalf("step %d: dag-status.json %v, want %v", step, got, want)
		}
	}
}

func TestSelftestCommand(t *testing.T) {
	code, out, errOut := execOut("selftest")
	if code != 0 || !strings.HasPrefix(out, "selftest ok:") {
		t.Fatalf("exit %d, out %q, stderr %q", code, out, errOut)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{
		nil, {"bogus"}, {"run"}, {"run", "--dir"}, {"run", "--dir", "a", "--dir", "b"}, {"run", "--dir", "a", "extra"},
		{"ev", "x"}, {"selftest", "--dir", "a"},
		{"snapshot"}, {"snapshot", "--dir", "a", "extra"},
		{"archive"}, {"archive", "--dir", "a"}, {"archive", "bogus", "--dir", "a"},
	} {
		if code, _, errOut := execOut(args...); code != 2 || !strings.Contains(errOut, "usage") {
			t.Errorf("%q: exit %d, stderr %q", args, code, errOut)
		}
	}
}

// unchangedFiles snapshots the three files of a folder.
func unchangedFiles(t *testing.T, dir string) func() {
	t.Helper()
	before := make(map[string][]byte)
	for _, name := range []string{dagName, eventsName, statusName} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			before[name] = data
		}
	}
	return func() {
		t.Helper()
		for _, name := range []string{dagName, eventsName, statusName} {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err == nil && !bytes.Equal(before[name], data) || err != nil && before[name] != nil {
				t.Fatalf("%s changed", name)
			}
			if left, err := filepath.Glob(filepath.Join(dir, name+".*.new")); err != nil || len(left) > 0 {
				t.Fatalf("temporary file left behind: %v (%v)", left, err)
			}
		}
	}
}

func TestRunMismatchLeavesFilesUnwritten(t *testing.T) {
	dir := parityFolder(t)
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatal(errOut)
	}
	path := filepath.Join(dir, statusName)
	mustWrite(t, path, bytes.Replace(mustRead(t, path), []byte(`"A": "ready"`), []byte(`"A": "done+"`), 1))
	appendFile(t, filepath.Join(dir, eventsName), []byte(`{"k":"note","node":"E","text":"x"}`+"\n"))
	check := unchangedFiles(t, dir)
	code, _, errOut := execOut("run", "--dir", dir)
	if code != 1 || !strings.Contains(errOut, "sparse result differs") || !strings.Contains(errOut, "graph left unwritten") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	check()
}

func TestRunRefusedEventLeavesFilesUnwritten(t *testing.T) {
	dir := parityFolder(t)
	appendFile(t, filepath.Join(dir, eventsName), []byte(`{"k":"state","node":"A","state":"done"}`+"\n"+`{"k":"state","node":"ZZ","state":"done"}`+"\n"))
	check := unchangedFiles(t, dir)
	if code, _, errOut := execOut("run", "--dir", dir); code != 1 || !strings.Contains(errOut, "unknown node") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	check()
}

func TestRunRefusesAppliedBeyondLog(t *testing.T) {
	dir := parityFolder(t)
	mustWrite(t, filepath.Join(dir, statusName), []byte(`{"applied": 3, "at": "x", "status": {}}`))
	if code, _, errOut := execOut("run", "--dir", dir); code != 1 || !strings.Contains(errOut, "3 events applied") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
}

func TestRunRefusesBadFiles(t *testing.T) {
	cases := map[string][2]string{
		"dag without nodes":       {dagName, `{"id": "x"}`},
		"dag with duplicate id":   {dagName, `{"nodes": [{"id": "A", "state": "idea", "deps": []}, {"id": "A", "state": "idea", "deps": []}]}`},
		"dag with trailing data":  {dagName, `{"nodes": []} {}`},
		"status with unknown key": {statusName, `{"applied": 0, "at": "x", "status": {}, "extra": 1}`},
		"status with bad text":    {statusName, `{"applied": 0, "at": "x", "status": {"A": "finished"}}`},
		"event log with bad line": {eventsName, `{"k":"state","node":"A","state":"done","colour":"red"}`},
	}
	for name, file := range cases {
		t.Run(name, func(t *testing.T) {
			dir := parityFolder(t)
			mustWrite(t, filepath.Join(dir, file[0]), []byte(file[1]))
			if code, _, errOut := execOut("run", "--dir", dir); code != 1 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
		})
	}
}
