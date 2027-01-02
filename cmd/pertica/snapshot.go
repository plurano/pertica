// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/plurano/pertica"
)

// snapshotCrashAfterSecondWrite stops rotation right before the third write,
// so tests can exercise crash recovery after segment + log tail are written.
var snapshotCrashAfterSecondWrite bool

var segmentNamePattern = regexp.MustCompile(`^\d{6}\.jsonl$`)

type snapshotResult struct {
	segment archiveSegment
	wrote   bool
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func snapshotCommand(ctx context.Context, dir string, _ []string, _ io.Reader, stdout io.Writer) error {
	res, err := snapshotFolder(ctx, dir, time.Now())
	if err != nil {
		return err
	}
	if !res.wrote {
		_, err = io.WriteString(stdout, "snapshot: nothing folded\n")
		return err
	}
	_, err = fmt.Fprintf(stdout, "snapshot: archived %d events (%d bytes) to %s/%s\n",
		res.segment.Events, res.segment.Bytes, archiveDirName, res.segment.Name)
	return err
}

func snapshotFolder(ctx context.Context, dir string, now time.Time) (res snapshotResult, err error) {
	err = withLock(ctx, dir, true, func() error {
		res, err = snapshotLocked(ctx, dir, now)
		return err
	})
	return res, err
}

func snapshotLocked(ctx context.Context, dir string, now time.Time) (snapshotResult, error) {
	f := &folder{dir: dir}
	if err := f.loadDag(ctx); err != nil {
		return snapshotResult{}, err
	}
	if err := f.loadStatus(ctx); err != nil {
		return snapshotResult{}, err
	}
	if err := f.loadEvents(ctx); err != nil {
		return snapshotResult{}, err
	}
	if err := f.checkPrefix(); err != nil {
		return recoverSnapshot(ctx, f, now, err)
	}
	if f.applied == 0 {
		return snapshotResult{}, nil
	}
	return rotateSnapshot(ctx, f, now)
}

// recoverSnapshot completes an interrupted rotation when the newest segment in
// dag-events.archive matches the status file's folded prefix pin (sha256 and
// byte length). Otherwise it returns the original checkPrefix error.
func recoverSnapshot(ctx context.Context, f *folder, now time.Time, prefixErr error) (snapshotResult, error) {
	seg, ok := matchingInterruptedSegment(ctx, f)
	if !ok {
		return snapshotResult{}, prefixErr
	}
	statusBytes, err := rotatedStatusBytes(f, seg, now, maxStatusBytes)
	if err != nil {
		return snapshotResult{}, err
	}
	if err := writeAtomic(ctx, f.path(statusName), statusBytes); err != nil {
		return snapshotResult{}, err
	}
	return snapshotResult{segment: seg, wrote: true}, nil
}

func matchingInterruptedSegment(ctx context.Context, f *folder) (archiveSegment, bool) {
	if !hasFoldedPin(f) {
		return archiveSegment{}, false
	}
	name, err := nextSegmentName(f.archive)
	if err != nil || !isNewestSegment(f.dir, name) {
		return archiveSegment{}, false
	}
	data, ok, err := readOptional(ctx, filepath.Join(f.dir, archiveDirName, name), maxEventsBytes)
	if err != nil || !ok || len(data) != *f.prefixBytes || sha256Hex(data) != f.prefixHash {
		return archiveSegment{}, false
	}
	return archiveSegment{Name: name, Events: f.applied, Bytes: *f.prefixBytes, SHA256: f.prefixHash}, true
}

func hasFoldedPin(f *folder) bool {
	return f.applied > 0 && f.prefixBytes != nil && *f.prefixBytes > 0 && f.prefixHash != ""
}

func isNewestSegment(dir, want string) bool {
	entries, err := os.ReadDir(filepath.Join(dir, archiveDirName))
	if err != nil {
		return false
	}
	newest := ""
	for _, e := range entries {
		if segmentNamePattern.MatchString(e.Name()) && e.Name() > newest {
			newest = e.Name()
		}
	}
	return newest == want
}

// rotateSnapshot moves the folded prefix of the event log into a new archive
// segment. It writes the segment, then the shorter log, then the status, and
// writes nothing when the new status exceeds its limit.
func rotateSnapshot(ctx context.Context, f *folder, now time.Time) (snapshotResult, error) {
	if f.applied > len(f.events) {
		return snapshotResult{}, fmt.Errorf("%s says %d events applied, but %s holds %d", statusName, f.applied, eventsName, len(f.events))
	}
	end := f.events[f.applied-1].end
	if f.prefixBytes != nil {
		end = *f.prefixBytes
	}
	prefix, tail := f.logBytes[:end], f.logBytes[end:]
	name, err := nextSegmentName(f.archive)
	if err != nil {
		return snapshotResult{}, err
	}
	seg := archiveSegment{Name: name, Events: f.applied, Bytes: len(prefix), SHA256: sha256Hex(prefix)}
	statusBytes, err := rotatedStatusBytes(f, seg, now, maxStatusBytes)
	if err != nil {
		return snapshotResult{}, err
	}
	if err := writeSegment(ctx, f.dir, seg.Name, prefix); err != nil {
		return snapshotResult{}, err
	}
	if err := writeAtomic(ctx, f.path(eventsName), tail); err != nil {
		return snapshotResult{}, err
	}
	if snapshotCrashAfterSecondWrite {
		return snapshotResult{}, errors.New("simulated crash after second write")
	}
	if err := writeAtomic(ctx, f.path(statusName), statusBytes); err != nil {
		return snapshotResult{}, err
	}
	return snapshotResult{segment: seg, wrote: true}, nil
}

// rotatedStatusBytes renders the status that follows the rotation into seg. It
// evaluates the graph in full when the folder has no stored statuses.
func rotatedStatusBytes(f *folder, seg archiveSegment, now time.Time, limit int64) ([]byte, error) {
	snap := f.status
	if len(snap) == 0 {
		g, err := pertica.New(f.nodes, options())
		if err != nil {
			return nil, err
		}
		snap = g.Snapshot()
	}
	return f.renderRotation(seg, now, f.order(nil), snap, limit)
}

// renderRotation renders a status with seg added to the archive and no event of
// the live log applied, and refuses one above limit.
func (f *folder) renderRotation(seg archiveSegment, now time.Time, ids []string, snap map[string]pertica.Status, limit int64) ([]byte, error) {
	archive := append(slices.Clone(f.archive), seg)
	data, err := renderStatus(0, 0, sha256Hex(nil), now.Format(timeFormat), ids, snap, archive)
	if err != nil {
		return nil, fmt.Errorf("render %s: %w", statusName, err)
	}
	if int64(len(data)) > limit {
		return nil, boundError(f.path(statusName), int64(len(data)), limit)
	}
	return data, nil
}

func nextSegmentName(archive []archiveSegment) (string, error) {
	next := len(archive) + 1
	if len(archive) > 0 {
		last := archive[len(archive)-1].Name
		if !segmentNamePattern.MatchString(last) {
			return "", fmt.Errorf("invalid archive segment name %q", last)
		}
		n, err := strconv.Atoi(strings.TrimSuffix(last, ".jsonl"))
		if err != nil {
			return "", err
		}
		next = max(next, n+1)
	}
	if next > 999999 {
		return "", errors.New("archive segment number exceeds 999999")
	}
	return fmt.Sprintf("%06d.jsonl", next), nil
}

func writeSegment(ctx context.Context, dir, name string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	err = root.MkdirAll(archiveDirName, 0o700)
	if closeErr := root.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return writeAtomic(ctx, filepath.Join(dir, archiveDirName, name), data)
}

func archiveCommand(ctx context.Context, dir string, _ []string, _ io.Reader, stdout io.Writer) error {
	events, totalBytes, err := verifyArchive(ctx, dir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "archive verify: %d events, %d bytes ok\n", events, totalBytes)
	return err
}

func verifyArchive(ctx context.Context, dir string) (events, totalBytes int, err error) {
	err = withLock(ctx, dir, false, func() error {
		events, totalBytes, err = verifyArchiveLocked(ctx, dir)
		return err
	})
	return events, totalBytes, err
}

func verifyArchiveLocked(ctx context.Context, dir string) (int, int, error) {
	f, err := loadFolder(ctx, dir)
	if err != nil {
		return 0, 0, err
	}
	for _, seg := range f.archive {
		if err := verifySegment(ctx, dir, seg); err != nil {
			return 0, 0, err
		}
	}
	if err := checkUnexpectedSegments(dir, f.archive); err != nil {
		return 0, 0, err
	}
	events, totalBytes := f.archiveTotals()
	return events, totalBytes, nil
}

func verifySegment(ctx context.Context, dir string, seg archiveSegment) error {
	if !segmentNamePattern.MatchString(seg.Name) {
		return fmt.Errorf("%s/%s: invalid segment name", archiveDirName, seg.Name)
	}
	data, err := readBounded(ctx, filepath.Join(dir, archiveDirName, seg.Name), maxEventsBytes)
	if err != nil {
		return fmt.Errorf("%s/%s: %w", archiveDirName, seg.Name, err)
	}
	if len(data) != seg.Bytes {
		return fmt.Errorf("%s/%s: size %d bytes, want %d", archiveDirName, seg.Name, len(data), seg.Bytes)
	}
	if got := sha256Hex(data); got != seg.SHA256 {
		return fmt.Errorf("%s/%s: sha256 %s, want %s", archiveDirName, seg.Name, got, seg.SHA256)
	}
	return nil
}

func checkUnexpectedSegments(dir string, archive []archiveSegment) error {
	entries, err := os.ReadDir(filepath.Join(dir, archiveDirName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", archiveDirName, err)
	}
	known := make(map[string]bool, len(archive))
	for _, seg := range archive {
		known[seg.Name] = true
	}
	for _, e := range entries {
		if !known[e.Name()] {
			return fmt.Errorf("%s/%s: unrecorded segment", archiveDirName, e.Name())
		}
	}
	return nil
}
