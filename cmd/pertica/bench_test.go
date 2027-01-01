// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// BenchmarkRunFolder times one `pertica run` on a benchmark folder written by
// the library's TestWriteBenchFolders (PERTICA_BENCH_DIR): a baseline is
// taken once, then every iteration restores the two files, appends one batch
// and runs. Skipped when the variable is unset.
// Set PERTICA_BENCH_200K=1 for both the writer and benchmark to include n200000.
func BenchmarkRunFolder(b *testing.B) {
	root := os.Getenv("PERTICA_BENCH_DIR")
	if root == "" {
		b.Skip("PERTICA_BENCH_DIR not set")
	}
	sizes := []string{"n1000", "n10000", "n50000"}
	if os.Getenv("PERTICA_BENCH_200K") == "1" {
		sizes = append(sizes, "n200000")
	}
	for _, size := range sizes {
		for _, batch := range []string{"1", "100"} {
			b.Run(size+"/batch="+batch, func(b *testing.B) {
				benchRun(b, filepath.Join(root, size), filepath.Join(root, size, "batches", "batch-"+batch+"-0.jsonl"))
			})
		}
	}
}

func benchRun(b *testing.B, src, batch string) {
	ctx, dir := context.Background(), b.TempDir()
	copyFile(b, filepath.Join(src, dagName), filepath.Join(dir, dagName))
	if _, err := runFolder(ctx, dir, time.Now()); err != nil {
		b.Fatal(err)
	}
	dag, status := readAll(b, filepath.Join(dir, dagName)), readAll(b, filepath.Join(dir, statusName))
	events := readAll(b, batch)
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		writeAll(b, filepath.Join(dir, dagName), dag)
		writeAll(b, filepath.Join(dir, statusName), status)
		writeAll(b, filepath.Join(dir, eventsName), events)
		b.StartTimer()
		if _, err := runFolder(ctx, dir, time.Now()); err != nil {
			b.Fatal(err)
		}
	}
}

func copyFile(b *testing.B, from, to string) { writeAll(b, to, readAll(b, from)) }

func readAll(b *testing.B, path string) []byte {
	b.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	return data
}

func writeAll(b *testing.B, path string, data []byte) {
	b.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		b.Fatal(err)
	}
}
