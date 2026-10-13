// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

//go:build windows

package main

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// Windows refuses a rename onto a file another process is replacing or
// briefly holds (antivirus, indexer) with access denied or a sharing
// violation; the rename is retried for up to half a second.
const (
	renameAttempts = 100
	renamePause    = 5 * time.Millisecond
)

func renameOver(root *os.Root, from, to string) error {
	var err error
	for i := 0; i < renameAttempts; i++ {
		if err = root.Rename(from, to); err == nil || !transientRename(err) {
			return err
		}
		time.Sleep(renamePause)
	}
	return err
}

func transientRename(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, syscall.Errno(32)) // ERROR_SHARING_VIOLATION
}
