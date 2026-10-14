// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

//go:build race

package main

// raceDetector is true when the tests run under -race, which slows the code by
// several times; wall-clock bounds are measured only without it.
const raceDetector = true
