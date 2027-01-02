// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Put the graph at the end so a short read cannot yield valid JSON.
func padGraph(t *testing.T, path string, size int) {
	t.Helper()
	graph := mustRead(t, path)
	data := bytes.Repeat([]byte{' '}, size)
	copy(data[size-len(graph):], graph)
	mustWrite(t, path, data)
}

// TestRunGraphBounds runs on a graph above the former limit and on one at the
// limit: both give the unpadded result, and only the second one warns.
func TestRunGraphBounds(t *testing.T) {
	base := parityFolder(t)
	code, want, stderr := execOut("run", "--dir", base)
	if code != 0 || stderr != "" {
		t.Fatalf("unpadded run: exit %d, stderr %q", code, stderr)
	}
	status := statusWithoutTime(t, mustRead(t, filepath.Join(base, statusName)))
	for _, tc := range []struct {
		name    string
		size    int
		percent int
	}{
		{"above former limit", (64 << 20) + 1, 0},
		{"at limit", maxDagBytes, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := parityFolder(t)
			path := filepath.Join(dir, dagName)
			padGraph(t, path, tc.size)
			wantErr := ""
			if tc.percent != 0 {
				wantErr = fmt.Sprintf("pertica: warning: %s (%d bytes) is at %d percent of its %d byte limit\n",
					path, tc.size, tc.percent, maxDagBytes)
			}
			code, out, stderr := execOut("run", "--dir", dir)
			if code != 0 || stderr != wantErr || out != want {
				t.Fatalf("run: exit %d, stderr %q, stdout %q, want stdout %q, stderr %q", code, stderr, out, want, wantErr)
			}
			if got := statusWithoutTime(t, mustRead(t, filepath.Join(dir, statusName))); !reflect.DeepEqual(got, status) {
				t.Fatalf("status %v, want %v", got, status)
			}
		})
	}
}

// TestRunGraphOverLimit checks that run refuses a graph one byte above the limit by name.
func TestRunGraphOverLimit(t *testing.T) {
	dir := parityFolder(t)
	path := filepath.Join(dir, dagName)
	if err := os.Truncate(path, maxDagBytes+1); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("pertica: %s (%d bytes) exceeds %d bytes\n", path, maxDagBytes+1, maxDagBytes)
	if code, out, stderr := execOut("run", "--dir", dir); code != 1 || out != "" || stderr != want {
		t.Fatalf("run: exit %d, stdout %q, stderr %q, want %q", code, out, stderr, want)
	}
}

// TestReadBoundedWarning checks each file at 79 percent, without a warning, and
// at 80 percent, with one that a second read does not repeat.
func TestReadBoundedWarning(t *testing.T) {
	const hint = "; run pertica snapshot to archive the folded prefix"
	for _, tc := range []struct {
		name string
		size int
		want string
	}{
		{dagName, 79, ""},
		{dagName, 80, "pertica: warning: %s (80 bytes) is at 80 percent of its 100 byte limit\n"},
		{statusName, 79, ""},
		{statusName, 80, "pertica: warning: %s (80 bytes) is at 80 percent of its 100 byte limit\n"},
		{eventsName, 79, ""},
		{eventsName, 80, "pertica: warning: %s (80 bytes) is at 80 percent of its 100 byte limit" + hint + "\n"},
	} {
		t.Run(fmt.Sprintf("%s at %d", tc.name, tc.size), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.name)
			data := bytes.Repeat([]byte{'x'}, tc.size)
			mustWrite(t, path, data)
			ctx, warnings := withSizeWarnings(t.Context())
			for range 2 {
				got, err := readBounded(ctx, path, 100)
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("got %q, err %v", got, err)
				}
			}
			var stderr bytes.Buffer
			warnings.flush(&stderr)
			if want := strings.ReplaceAll(tc.want, "%s", path); stderr.String() != want {
				t.Fatalf("stderr %q, want %q", stderr.String(), want)
			}
		})
	}
}

// lockProbe is a stderr that takes the folder lock on every write.
type lockProbe struct {
	ctx    context.Context
	dir    string
	writes int
	err    error
}

// Write records whether the folder lock was free and then fails.
func (p *lockProbe) Write([]byte) (int, error) {
	p.writes++
	ctx, cancel := context.WithTimeout(p.ctx, time.Second)
	defer cancel()
	p.err = errors.Join(p.err, withLock(ctx, p.dir, true, func() error { return nil }))
	return 0, errors.New("stderr is gone")
}

// TestRunWarnsAfterUnlock checks that run prints its warning with the folder
// lock released, and that a stderr which refuses it leaves the exit code at 0.
func TestRunWarnsAfterUnlock(t *testing.T) {
	dir := parityFolder(t)
	padGraph(t, filepath.Join(dir, dagName), maxDagBytes)
	probe := &lockProbe{ctx: t.Context(), dir: dir}
	if code := execute([]string{"run", "--dir", dir}, strings.NewReader(""), io.Discard, probe); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if probe.writes != 1 || probe.err != nil {
		t.Fatalf("%d warning writes, lock error %v; want 1 write with the lock free", probe.writes, probe.err)
	}
}

// TestRunWarningOnceOnRotation checks that a run which reads the graph again to
// rotate the log warns once.
func TestRunWarningOnceOnRotation(t *testing.T) {
	orig := snapshotAt
	t.Cleanup(func() { snapshotAt = orig })
	dir := parityFolder(t)
	batch := mustRead(t, filepath.Join("testdata", "parity", "batch-1.jsonl"))
	mustWrite(t, filepath.Join(dir, eventsName), batch)
	snapshotAt = int64(len(batch))
	if code, _, stderr := execOut("run", "--dir", dir); code != 0 || stderr != "" {
		t.Fatalf("fold: exit %d, stderr %q", code, stderr)
	}
	code, want, stderr := execOut("run", "--dir", dir)
	if code != 0 || stderr != "" {
		t.Fatalf("unpadded run: exit %d, stderr %q", code, stderr)
	}

	// No fresh events, so the graph stays padded when snapshot reads it again.
	snapshotAt--
	path := filepath.Join(dir, dagName)
	const size = (maxDagBytes*4 + 4) / 5
	padGraph(t, path, size)
	wantErr := fmt.Sprintf("pertica: warning: %s (%d bytes) is at 80 percent of its %d byte limit\n", path, size, maxDagBytes)
	code, out, stderr := execOut("run", "--dir", dir)
	if code != 0 || out != want || stderr != wantErr {
		t.Fatalf("rotation: exit %d, stdout %q, stderr %q, want stdout %q, stderr %q", code, out, stderr, want, wantErr)
	}
	if !bytes.Equal(mustRead(t, filepath.Join(dir, archiveDirName, "000001.jsonl")), batch) {
		t.Fatal("rotation did not archive the folded batch")
	}
}

// TestWriteRunFilesBounds checks that one oversize render leaves both files
// unchanged, and that renders at their limits are written.
func TestWriteRunFilesBounds(t *testing.T) {
	dag, status := []byte("graph"), []byte("status")
	for _, tc := range []struct {
		name                  string
		dagLimit, statusLimit int64
		refused               string
		size                  int64
	}{
		{"oversize graph", 4, 6, dagName, 5},
		{"oversize status", 5, 5, statusName, 6},
		{"both at limit", 5, 6, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &folder{dir: parityFolder(t)}
			mustWrite(t, f.path(statusName), []byte("old status"))
			wantDag, wantStatus := dag, status
			var wantErr error
			if tc.refused != "" {
				wantDag, wantStatus = mustRead(t, f.path(dagName)), mustRead(t, f.path(statusName))
				wantErr = boundError(f.path(tc.refused), tc.size, tc.size-1)
			}
			err := writeRunFiles(t.Context(), f, dag, status, tc.dagLimit, tc.statusLimit)
			if fmt.Sprint(err) != fmt.Sprint(wantErr) {
				t.Errorf("write error %v, want %v", err, wantErr)
			}
			if !bytes.Equal(mustRead(t, f.path(dagName)), wantDag) || !bytes.Equal(mustRead(t, f.path(statusName)), wantStatus) {
				t.Fatal("unexpected graph or status contents after write")
			}
		})
	}
}

// TestRotatedStatusBound checks that a rotated status one byte above its limit is refused.
func TestRotatedStatusBound(t *testing.T) {
	f, err := loadFolder(t.Context(), parityFolder(t))
	if err != nil {
		t.Fatal(err)
	}
	seg := archiveSegment{Name: "000001.jsonl", Events: 1}
	data, err := rotatedStatusBytes(f, seg, time.Time{}, maxStatusBytes)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(len(data))
	want := boundError(f.path(statusName), size, size-1)
	if _, err := rotatedStatusBytes(f, seg, time.Time{}, size-1); err == nil || err.Error() != want.Error() {
		t.Fatalf("rotated status error %v, want %v", err, want)
	}
}

// The unrotated status fits exactly, but adding the segment would put it over.
func TestRunRotationPreflight(t *testing.T) {
	orig := snapshotAt
	t.Cleanup(func() { snapshotAt = orig })
	dir := parityFolder(t)
	batch := mustRead(t, filepath.Join("testdata", "parity", "batch-1.jsonl"))
	mustWrite(t, filepath.Join(dir, eventsName), batch)
	f, err := loadFolder(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	g, err := baseline(f, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Step(eventsOf(f.events)...); err != nil {
		t.Fatal(err)
	}
	now := time.Time{}
	end, hash := f.prefixOf()
	status, err := renderStatus(len(f.events), end, hash, now.Format(timeFormat), f.order(f.events), g.Snapshot(), nil)
	if err != nil {
		t.Fatal(err)
	}
	before := mustRead(t, f.path(dagName))
	snapshotAt = int64(len(batch) - 1)
	if err := writeRun(t.Context(), f, g, f.events, now, maxDagBytes, int64(len(status))); err == nil {
		t.Error("accepted an oversized rotated status")
	}
	if !bytes.Equal(mustRead(t, f.path(dagName)), before) {
		t.Error("graph was replaced")
	}
	if _, err := os.Stat(f.path(statusName)); !os.IsNotExist(err) {
		t.Errorf("status should be absent, stat error %v", err)
	}
}
