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

	"github.com/gofrs/flock"
)

// Every writer of a planning folder takes an exclusive lock on
// <dir>/dag-events.jsonl.lock around its read-check-write: ev and
// forge --apply around read, check and append, run around fold and write,
// status around its read. The lock is gofrs/flock's: flock(2) on Unix, the
// lock Python's fcntl.flock and flock(1) take, so pertica and the controller's
// scripts exclude each other; LockFileEx on the first byte on Windows.

const lockName = eventsName + ".lock"

// lockTimeout bounds the wait for the lock; lockPoll is the retry interval.
var (
	lockTimeout = 300 * time.Second
	lockPoll    = 50 * time.Millisecond
)

// errLocked marks a lock another writer held for the whole wait. The
// controller's dag_sparse.py reads this text in the binary to learn that
// pertica locks the folder itself, and then holds no lock around the call
// (PERTICA_LOCK_MARK there): changing it makes every ev and run of the
// controller wait the full lockTimeout on its own lock.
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
	// The file is made, or found, through the folder's os.Root, so the name
	// cannot leave the folder; flock then opens it by path, without O_CREATE.
	file, err := openInFolder(path, flags)
	if !create && errors.Is(err, os.ErrNotExist) {
		return func() error { return nil }, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", lockName, err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("open %s: %w", lockName, err)
	}
	lock := flock.New(path, flock.SetFlag(os.O_RDWR), flock.SetPermissions(0o600))
	wait, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	ok, err := lock.TryLockContext(wait, lockPoll)
	switch {
	case ok:
		return lock.Unlock, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return nil, fmt.Errorf("%w: %s still locked after %s; nothing written", errLocked, lockName, lockTimeout)
	default:
		return nil, fmt.Errorf("lock %s: %w", lockName, err)
	}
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
