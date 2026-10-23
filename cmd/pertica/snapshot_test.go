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

// TestSnapshotEquivalence (planted case 1): twin folders from the same fixture;
// the first runs, snapshots, appends more events with ev and runs again; the
// second does the same without snapshot. Both reach the exact same
// program-dag.json bytes and status map.
func TestSnapshotEquivalence(t *testing.T) {
	dir1, dir2 := parityFolder(t), parityFolder(t)
	batch1 := mustRead(t, filepath.Join("testdata", "parity", "batch-1.jsonl"))
	for _, d := range []string{dir1, dir2} {
		appendFile(t, filepath.Join(d, eventsName), batch1)
		if code, _, errOut := execOut("run", "--dir", d); code != 0 {
			t.Fatalf("first run: exit %d, stderr %q", code, errOut)
		}
	}
	if code, _, errOut := execOut("snapshot", "--dir", dir1); code != 0 {
		t.Fatalf("dir1 snapshot: exit %d, stderr %q", code, errOut)
	}
	more := []string{
		`{"k":"note","node":"A","text":"after snapshot","ts":"2026-10-23T12:00:00"}`,
		`{"k":"state","node":"B","state":"in progress","ts":"2026-10-23T12:01:00"}`,
		`{"k":"set","node":"C","fields":{"gain":4},"ts":"2026-10-23T12:02:00"}`,
	}
	for _, d := range []string{dir1, dir2} {
		if code, _, errOut := execOut(append([]string{"ev", "--dir", d}, more...)...); code != 0 {
			t.Fatalf("ev: exit %d, stderr %q", code, errOut)
		}
		if code, _, errOut := execOut("run", "--dir", d); code != 0 {
			t.Fatalf("second run: exit %d, stderr %q", code, errOut)
		}
	}
	checkEquivalentFolders(t, dir1, dir2, len(batch1))
}

func checkEquivalentFolders(t *testing.T, dir1, dir2 string, wantArchivedBytes int) {
	t.Helper()
	if !bytes.Equal(mustRead(t, filepath.Join(dir1, dagName)), mustRead(t, filepath.Join(dir2, dagName))) {
		t.Fatal("program-dag.json differs after snapshot")
	}
	var st1, st2 statusFile
	if err := json.Unmarshal(mustRead(t, filepath.Join(dir1, statusName)), &st1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(mustRead(t, filepath.Join(dir2, statusName)), &st2); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(st1.Status, st2.Status) {
		t.Fatalf("status map differs: got %v, want %v", st1.Status, st2.Status)
	}
	doc1, doc2 := statusOut(t, dir1), statusOut(t, dir2)
	if !reflect.DeepEqual(doc1.Nodes, doc2.Nodes) || !reflect.DeepEqual(doc1.Totals, doc2.Totals) {
		t.Fatalf("status --json nodes or totals differ: %+v vs %+v", doc1, doc2)
	}
	if doc1.Archived != 5 || doc1.ArchivedBytes != wantArchivedBytes || doc1.Applied != 3 {
		t.Fatalf("status --json archive totals: applied=%d archived=%d archived_bytes=%d, want 3, 5, %d",
			doc1.Applied, doc1.Archived, doc1.ArchivedBytes, wantArchivedBytes)
	}
}

func mustRun(t *testing.T, dir string) {
	t.Helper()
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatalf("run: exit %d, stderr %q", code, errOut)
	}
}

func mustSnapshot(t *testing.T, dir string) string {
	t.Helper()
	code, out, errOut := execOut("snapshot", "--dir", dir)
	if code != 0 {
		t.Fatalf("snapshot: exit %d, stderr %q", code, errOut)
	}
	return out
}

// TestSnapshotConcatenationEqualsOriginalLog (planted case 2): non-monotonic
// event timestamps stay in exact file order and bytes; concatenating all
// archive segments plus the live log reproduces the original log bytes.
func TestSnapshotConcatenationEqualsOriginalLog(t *testing.T) {
	dir := parityFolder(t)
	if out := mustSnapshot(t, dir); !strings.Contains(out, "nothing") {
		t.Fatalf("empty snapshot: out %q", out)
	}
	checkEvAccepted(t, dir,
		`{"k":"note","node":"A","text":"first","ts":"2026-10-25T15:00:00"}`,
		`{"k":"note","node":"B","text":"second","ts":"2026-10-20T08:00:00"}`,
	)
	mustRun(t, dir)
	checkEvAccepted(t, dir, `{"k":"note","node":"C","text":"third","ts":"2026-10-23T09:00:00"}`)
	wantLog := mustRead(t, filepath.Join(dir, eventsName))
	mustSnapshot(t, dir)
	mustRun(t, dir)

	beforeMore := mustRead(t, filepath.Join(dir, eventsName))
	checkEvAccepted(t, dir, `{"k":"note","node":"D","text":"fourth","ts":"2026-10-19T01:00:00"}`)
	mustRun(t, dir)
	checkEvAccepted(t, dir, `{"k":"note","node":"E","text":"fifth","ts":"2026-10-29T22:00:00"}`)
	wantLog = append(wantLog, mustRead(t, filepath.Join(dir, eventsName))[len(beforeMore):]...)
	mustSnapshot(t, dir)
	if out := mustSnapshot(t, dir); !strings.Contains(out, "nothing") {
		t.Fatalf("snapshot with nothing folded: out %q", out)
	}
	var combined []byte
	for _, seg := range []string{"000001.jsonl", "000002.jsonl"} {
		combined = append(combined, mustRead(t, filepath.Join(dir, archiveDirName, seg))...)
	}
	combined = append(combined, mustRead(t, filepath.Join(dir, eventsName))...)
	if !bytes.Equal(combined, wantLog) {
		t.Fatalf("concatenated archive + live log differs:\ngot:\n%s\nwant:\n%s", combined, wantLog)
	}
	if code, _, errOut := execOut("archive", "verify", "--dir", dir); code != 0 {
		t.Fatalf("archive verify: exit %d, stderr %q", code, errOut)
	}
}

// TestArchiveVerifyTamperedSegment (planted case 3): flipping a byte in an
// archived segment makes `pertica archive verify` exit 1 naming the segment.
func TestArchiveVerifyTamperedSegment(t *testing.T) {
	dir := parityFolder(t)
	appendFile(t, filepath.Join(dir, eventsName), mustRead(t, filepath.Join("testdata", "parity", "batch-1.jsonl")))
	mustRun(t, dir)
	mustSnapshot(t, dir)
	if code, _, errOut := execOut("archive", "verify", "--dir", dir); code != 0 {
		t.Fatalf("archive verify before tamper: exit %d, stderr %q", code, errOut)
	}

	segPath := filepath.Join(dir, archiveDirName, "000001.jsonl")
	orig := mustRead(t, segPath)
	tampered := bytes.Clone(orig)
	tampered[len(tampered)/2] ^= 0x01
	mustWrite(t, segPath, tampered)
	if code, _, errOut := execOut("archive", "verify", "--dir", dir); code != 1 || !strings.Contains(errOut, "000001.jsonl") {
		t.Fatalf("archive verify on tampered byte: exit %d, stderr %q", code, errOut)
	}

	// Truncated segment (size mismatch) also fails naming the segment.
	mustWrite(t, segPath, orig[:len(orig)-1])
	if code, _, errOut := execOut("archive", "verify", "--dir", dir); code != 1 || !strings.Contains(errOut, "000001.jsonl") {
		t.Fatalf("archive verify on truncated segment: exit %d, stderr %q", code, errOut)
	}

	// Restoring the original segment passes again.
	mustWrite(t, segPath, orig)
	if code, _, errOut := execOut("archive", "verify", "--dir", dir); code != 0 {
		t.Fatalf("archive verify after restore: exit %d, stderr %q", code, errOut)
	}
}

// TestSnapshotInterruptedRotation (planted case 4): when rotation stops after
// writing the segment and the log tail (before updating dag-status.json), run
// refuses the folder; running snapshot again detects the segment matching the
// status pin and completes the rotation; run then folds the tail.
func TestSnapshotInterruptedRotation(t *testing.T) {
	dir, clean := parityFolder(t), parityFolder(t)
	batch1 := mustRead(t, filepath.Join("testdata", "parity", "batch-1.jsonl"))
	batch2 := mustRead(t, filepath.Join("testdata", "parity", "batch-2.jsonl"))
	for _, d := range []string{dir, clean} {
		appendFile(t, filepath.Join(d, eventsName), batch1)
		if code, _, errOut := execOut("run", "--dir", d); code != 0 {
			t.Fatal(errOut)
		}
		appendFile(t, filepath.Join(d, eventsName), batch2)
	}
	if code, _, errOut := execOut("run", "--dir", clean); code != 0 {
		t.Fatal(errOut)
	}

	snapshotCrashAfterSecondWrite = true
	t.Cleanup(func() { snapshotCrashAfterSecondWrite = false })
	if code, _, _ := execOut("snapshot", "--dir", dir); code == 0 {
		t.Fatal("interrupted snapshot unexpectedly exited 0")
	}
	snapshotCrashAfterSecondWrite = false

	// With segment + tail written and status still holding the old prefix pin,
	// run must refuse via checkPrefix (never double-apply from event 0).
	if code, _, errOut := execOut("run", "--dir", dir); code != 1 || !strings.Contains(errOut, "refused") {
		t.Fatalf("run after interrupted rotation: exit %d, stderr %q, want exit 1 with checkPrefix refusal", code, errOut)
	}

	// Re-running snapshot detects the newest segment matching the status pin and completes rotation.
	if code, _, errOut := execOut("snapshot", "--dir", dir); code != 0 {
		t.Fatalf("snapshot recovery: exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatalf("run after recovery: exit %d, stderr %q", code, errOut)
	}
	if !bytes.Equal(mustRead(t, filepath.Join(dir, dagName)), mustRead(t, filepath.Join(clean, dagName))) {
		t.Fatal("program-dag.json after recovery differs from clean run")
	}
}

// TestSnapshotMaxEventsBytesBound (planted case 5): a log of maxEventsBytes+1
// bytes is refused with a message naming the file, size, bound and a
// `pertica snapshot` hint; a log of exactly maxEventsBytes is accepted.
func TestSnapshotMaxEventsBytesBound(t *testing.T) {
	dir := parityFolder(t)
	logPath := filepath.Join(dir, eventsName)

	head := []byte(`{"k":"note","node":"A","text":"bound"}` + "\n")
	buf := bytes.Repeat([]byte{' '}, maxEventsBytes+1)
	copy(buf, head)
	mustWrite(t, logPath, buf)

	code, _, errOut := execOut("run", "--dir", dir)
	if code != 1 ||
		!strings.Contains(errOut, eventsName) ||
		!strings.Contains(errOut, fmt.Sprint(maxEventsBytes+1)) ||
		!strings.Contains(errOut, fmt.Sprint(maxEventsBytes)) ||
		!strings.Contains(errOut, "pertica snapshot") {
		t.Fatalf("maxEventsBytes+1: exit %d, stderr %q", code, errOut)
	}

	if err := os.Truncate(logPath, maxEventsBytes); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatalf("exactly maxEventsBytes: exit %d, stderr %q", code, errOut)
	}
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
}

// TestSnapshotAutoTriggerOnRun (planted case 6): `run` rotates after a
// successful write when the live log exceeds snapshotAt, and writes no segment
// when the live log is at or under snapshotAt.
func TestSnapshotAutoTriggerOnRun(t *testing.T) {
	orig := snapshotAt
	t.Cleanup(func() { snapshotAt = orig })

	batch1 := mustRead(t, filepath.Join("testdata", "parity", "batch-1.jsonl"))

	// At threshold: no rotation.
	dirUnder := parityFolder(t)
	appendFile(t, filepath.Join(dirUnder, eventsName), batch1)
	snapshotAt = int64(len(batch1))
	if code, _, errOut := execOut("run", "--dir", dirUnder); code != 0 {
		t.Fatalf("run at threshold: exit %d, stderr %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dirUnder, archiveDirName)); !os.IsNotExist(err) {
		t.Fatalf("archive created at threshold: %v", err)
	}

	// Above threshold: run rotates automatically.
	dirOver := parityFolder(t)
	appendFile(t, filepath.Join(dirOver, eventsName), batch1)
	snapshotAt = int64(len(batch1) - 1)
	if code, _, errOut := execOut("run", "--dir", dirOver); code != 0 {
		t.Fatalf("run over threshold: exit %d, stderr %q", code, errOut)
	}
	seg := mustRead(t, filepath.Join(dirOver, archiveDirName, "000001.jsonl"))
	if !bytes.Equal(seg, batch1) {
		t.Fatalf("archived segment differs from batch-1")
	}
	if live := mustRead(t, filepath.Join(dirOver, eventsName)); len(live) != 0 {
		t.Fatalf("live log after auto-snapshot holds %d bytes, want 0", len(live))
	}
	if doc := statusOut(t, dirOver); doc.Applied != 0 || doc.Archived != 5 || doc.ArchivedBytes != len(batch1) {
		t.Fatalf("status after auto-snapshot: %+v", doc)
	}
}
