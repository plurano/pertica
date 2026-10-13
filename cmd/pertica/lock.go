// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Every writer of a planning folder takes an exclusive lock on
// <dir>/dag-events.jsonl.lock around its read-check-write: ev and
// forge --apply around read, check and append, run around fold and write,
// status around its read. On Unix the lock is flock(2), the lock Python's
// fcntl.flock and flock(1) take, so pertica and the controller's scripts
// exclude each other. On Windows it is LockFileEx on the same file.

const lockName = eventsName + ".lock"

// lockTimeout bounds the wait for the lock; lockPoll is the retry interval.
var (
	lockTimeout = 300 * time.Second
	lockPoll    = 50 * time.Millisecond
)

// errLocked marks a lock another writer held for the whole wait.
var errLocked = errors.New("lock held by another writer")

// lockFolder takes the folder's lock, waiting at most lockTimeout. The
// returned release unlocks and closes it. A reader (create false) creates no
// lock file: where none exists, no writer that locks has run, and it reads
// without one.
func lockFolder(ctx context.Context, dir string, create bool) (func() error, error) {
	path := filepath.Join(dir, lockName)
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	file, err := os.OpenFile(path, flags, 0o644)
	if !create && errors.Is(err, os.ErrNotExist) {
		return func() error { return nil }, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", lockName, err)
	}
	attempts := int(lockTimeout/lockPoll) + 1
	for i := 0; i < attempts; i++ {
		ok, err := tryLock(file)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("lock %s: %w", lockName, err), file.Close())
		}
		if ok {
			return func() error { return errors.Join(unlock(file), file.Close()) }, nil
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), file.Close())
		case <-time.After(lockPoll):
		}
	}
	return nil, errors.Join(fmt.Errorf("%w: %s still locked after %s; nothing written", errLocked, lockName, lockTimeout), file.Close())
}

// withLock runs fn while holding the folder's lock; a writer creates the lock
// file when it is missing.
func withLock(ctx context.Context, dir string, writer bool, fn func() error) (err error) {
	release, err := lockFolder(ctx, dir, writer)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	return fn()
}
