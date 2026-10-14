// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

//go:build !race

package main

// raceDetector is false without -race (race_on_test.go).
const raceDetector = false
