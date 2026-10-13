// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

//go:build windows

package main

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2
	errorLockViolation      = syscall.Errno(33)
)

// tryLock takes an exclusive LockFileEx lock on the first byte without
// waiting; false when another handle holds it.
func tryLock(file *os.File) (bool, error) {
	var overlapped syscall.Overlapped
	// SAFETY: overlapped lives on this stack frame for the whole call; os.OpenFile opens the handle without
	// FILE_FLAG_OVERLAPPED, so LockFileEx and UnlockFileEx complete synchronously and keep no reference to it
	// after they return.
	r1, _, err := procLockFileEx.Call(file.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0,
		uintptr(unsafe.Pointer(&overlapped)))
	if r1 != 0 {
		return true, nil
	}
	if errors.Is(err, errorLockViolation) {
		return false, nil
	}
	return false, err
}

func unlock(file *os.File) error {
	var overlapped syscall.Overlapped
	// SAFETY: overlapped lives on this stack frame for the whole call; os.OpenFile opens the handle without
	// FILE_FLAG_OVERLAPPED, so LockFileEx and UnlockFileEx complete synchronously and keep no reference to it
	// after they return.
	r1, _, err := procUnlockFileEx.Call(file.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if r1 == 0 {
		return err
	}
	return nil
}
