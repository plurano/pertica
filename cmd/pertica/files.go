// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// File names inside a planning folder, as the reference evaluator names them.
const (
	dagName        = "program-dag.json"
	eventsName     = "dag-events.jsonl"
	statusName     = "dag-status.json"
	archiveDirName = "dag-events.archive"
)

// Read limits: every file is read whole, so each is bounded.
const (
	maxDagBytes       = 256 << 20
	maxEventsBytes    = 256 << 20
	maxStatusBytes    = 64 << 20
	warnAtPercent     = 80
	defaultSnapshotAt = maxEventsBytes / 2
)

// snapshotAt is the live event-log byte threshold above which run rotates the
// folded prefix into dag-events.archive. Tests lower it to exercise rotation.
var snapshotAt int64 = defaultSnapshotAt

// readBounded reads a file of at most limit bytes. At warnAtPercent of the limit
// or above it also queues a warning, one per path and command.
func readBounded(ctx context.Context, path string, limit int64) ([]byte, error) {
	data, err := readLimitedFile(ctx, path, limit)
	if err != nil || limit <= 0 {
		return data, err
	}
	size := int64(len(data))
	percent := size * 100 / limit
	if percent < warnAtPercent {
		return data, nil
	}
	if w, ok := ctx.Value(sizeWarningsKey{}).(*sizeWarnings); ok {
		w.add(path, fmt.Sprintf("pertica: warning: %s (%d bytes) is at %d percent of its %d byte limit%s\n",
			path, size, percent, limit, snapshotHint(path)))
	}
	return data, nil
}

// sizeWarnings holds the size warnings of one command until it has released the
// folder lock, so that a stalled stderr cannot keep the lock.
type sizeWarnings struct {
	seen  map[string]bool
	lines []string
}

// add queues line unless path already has a warning.
func (w *sizeWarnings) add(path, line string) {
	if !w.seen[path] {
		w.seen[path] = true
		w.lines = append(w.lines, line)
	}
}

// flush writes the queued lines to out. It stops at a failed write and reports
// nothing: a warning must not change the command's exit code.
func (w *sizeWarnings) flush(out io.Writer) {
	for _, line := range w.lines {
		if _, err := io.WriteString(out, line); err != nil {
			break
		}
	}
	w.lines = nil
}

// readLimitedFile reads a regular file of at most limit bytes.
func readLimitedFile(ctx context.Context, path string, limit int64) (data []byte, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, err := root.Open(filepath.Base(path)) // confined to the file's own folder: no traversal through the name
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > limit {
		return nil, boundError(path, info.Size(), limit)
	}
	data, err = io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return nil, boundError(path, int64(len(data)), limit)
	}
	return data, ctx.Err()
}

// boundError names a file above its read limit, its size and that limit.
func boundError(path string, size, limit int64) error {
	return fmt.Errorf("%s (%d bytes) exceeds %d bytes%s", path, size, limit, snapshotHint(path))
}

// snapshotHint returns the way to shrink the event log, or nothing for a file
// that no command shrinks.
func snapshotHint(path string) string {
	if filepath.Base(path) == eventsName {
		return "; run pertica snapshot to archive the folded prefix"
	}
	return ""
}

// readOptional is readBounded for a file that may not exist yet.
func readOptional(ctx context.Context, path string, limit int64) ([]byte, bool, error) {
	data, err := readBounded(ctx, path, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

// openInFolder opens the file at path through an os.Root of its folder, so the
// name cannot leave that folder, with the owner's 0600 when it creates it, as
// writeAtomic does for the files it replaces.
func openInFolder(path string, flag int) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	file, err := root.OpenFile(filepath.Base(path), flag, 0o600)
	if closeErr := root.Close(); closeErr != nil {
		if file != nil {
			closeErr = errors.Join(closeErr, file.Close())
		}
		return nil, errors.Join(err, closeErr)
	}
	return file, err
}

// appendLog appends lines to the event log with O_APPEND in one write, after a
// newline when the log does not end with one. Earlier bytes are never
// rewritten, so a reader holding the file keeps seeing the same prefix.
func appendLog(ctx context.Context, path string, needsNewline bool, lines []byte) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := openInFolder(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE)
	if err != nil {
		return fmt.Errorf("open %s: %w", filepath.Base(path), err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	data := lines
	if needsNewline {
		data = append([]byte{'\n'}, lines...)
	}
	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("append to %s: %w", filepath.Base(path), err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", filepath.Base(path), err)
	}
	return ctx.Err()
}

// writeAtomic writes data to a temporary file of this process in the same
// folder (<name>.<random>.new), flushes it and renames it over path, so a
// reader sees the old file or the new one, never a part, and two writers
// never share a temporary file.
func writeAtomic(ctx context.Context, path string, data []byte) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open the folder of %s: %w", filepath.Base(path), err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Errorf("name a temporary file for %s: %w", filepath.Base(path), err)
	}
	base := filepath.Base(path)
	tmpBase := base + "." + hex.EncodeToString(suffix) + ".new"
	// planning files are the owner's: 0600, every name stays inside the file's own folder, and O_EXCL keeps
	// two writers off one temporary file
	file, err := root.OpenFile(tmpBase, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create a temporary file for %s: %w", filepath.Base(path), err)
	}
	tmp := filepath.Join(filepath.Dir(path), tmpBase)
	defer func() {
		if err != nil {
			err = errors.Join(err, root.Remove(tmpBase))
		}
	}()
	if _, err := file.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", tmp, err), file.Close())
	}
	if err := file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync %s: %w", tmp, err), file.Close())
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := renameOver(root, tmpBase, base); err != nil {
		return fmt.Errorf("rename %s: %w", filepath.Base(tmp), err)
	}
	return ctx.Err()
}
