// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// File names inside a planning folder, as the reference evaluator names them.
const (
	dagName    = "program-dag.json"
	eventsName = "dag-events.jsonl"
	statusName = "dag-status.json"
)

// Read limits: every file is read whole, so each is bounded.
const (
	maxDagBytes    = 64 << 20
	maxEventsBytes = 256 << 20
	maxStatusBytes = 64 << 20
)

// readBounded reads a regular file of at most limit bytes.
func readBounded(ctx context.Context, path string, limit int64) (data []byte, err error) {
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
	data, err = io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return data, ctx.Err()
}

// readOptional is readBounded for a file that may not exist yet.
func readOptional(ctx context.Context, path string, limit int64) ([]byte, bool, error) {
	data, err := readBounded(ctx, path, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

// writeAtomic writes data to path.new, flushes it and renames it over path, so
// a reader sees the old file or the new one, never a part.
func writeAtomic(ctx context.Context, path string, data []byte) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	tmp := path + ".new"
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	base, tmpBase := filepath.Base(path), filepath.Base(tmp)
	// planning files are the owner's: 0600, and every name stays inside the file's own folder
	file, err := root.OpenFile(tmpBase, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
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
	if err := root.Rename(tmpBase, base); err != nil {
		return fmt.Errorf("rename %s: %w", filepath.Base(tmp), err)
	}
	return ctx.Err()
}
