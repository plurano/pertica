// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

//go:build !windows

package main

import "os"

// renameOver replaces to with from inside root; rename(2) is atomic here.
func renameOver(root *os.Root, from, to string) error { return root.Rename(from, to) }
