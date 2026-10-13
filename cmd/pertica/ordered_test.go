// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// esc builds a JSON \uXXXX escape without writing one in the source.
func esc(hex string) string { return "\\" + "u" + hex }

func TestParseObject(t *testing.T) {
	o, err := parseObject([]byte(`{"b": 1, "a": {"y": 2, "x": 3}, "c": []}`))
	if err != nil || !slices.Equal(o.keys, []string{"b", "a", "c"}) || string(o.vals["a"]) != `{"y": 2, "x": 3}` {
		t.Fatalf("%v %q", o.keys, o.vals["a"])
	}
	for _, bad := range []string{``, `[]`, `{"a": 1, "a": 2}`, `{"a": 1} x`, `{"a" 1}`, `{1: 2}`} {
		if _, err := parseObject([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := parseArray([]byte(`[1, 2] [3]`)); err == nil {
		t.Error("array with trailing data accepted")
	}
}

func TestMergeKeepsOrderAndBytes(t *testing.T) {
	orig, err := parseObject([]byte(`{"z": 1.0, "a": "keep", "gone": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := parseObject([]byte(`{"a": "keep", "n2": 2, "n1": 1, "z": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	out := merge(orig, fresh, []string{"n1"})
	if !slices.Equal(out.keys, []string{"z", "a", "n1", "n2"}) || string(out.vals["z"]) != "1.0" {
		t.Fatalf("keys %v, z %q", out.keys, out.vals["z"])
	}
	buf.WriteString(string(out.vals["n2"]))
	if buf.String() != "2" {
		t.Fatalf("n2 %q", buf.String())
	}
}

func TestAsciiEscape(t *testing.T) {
	got := string(asciiEscape([]byte(`{"t": "aü😀"}`)))
	if want := `{"t": "a` + esc("00fc") + esc("d83d") + esc("de00") + `"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestPySeparators(t *testing.T) {
	got := string(pySeparators([]byte(`{"a":[1,2],"b":"x, y: \"z\\"}`)))
	if want := `{"a": [1, 2], "b": "x, y: \"z\\"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestUnescapeHTML(t *testing.T) {
	in := `"` + esc("003c") + `b` + esc("003e") + ` ` + esc("0026") + ` \\` + `u003c ` + esc("00fc") + `"`
	want := `"<b> & \\` + `u003c ` + esc("00fc") + `"`
	if got := string(unescapeHTML([]byte(in))); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestPadCut(t *testing.T) {
	if got := pad("ü", 3); got != "ü  " {
		t.Fatalf("pad %q", got)
	}
	if got := pad("longer", 3); got != "longer" {
		t.Fatalf("pad of a long text %q", got)
	}
	if got := cut("äöü", 2); got != "äö" {
		t.Fatalf("cut %q", got)
	}
}

func TestReadBounded(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	mustWrite(t, path, []byte("12345"))
	if data, err := readBounded(ctx, path, 5); err != nil || string(data) != "12345" {
		t.Fatalf("at the limit: %q, %v", data, err)
	}
	if _, err := readBounded(ctx, path, 4); err == nil {
		t.Fatal("a file over the limit was read")
	}
	if _, err := readBounded(ctx, dir, 5); err == nil {
		t.Fatal("a directory was read")
	}
	if _, ok, err := readOptional(ctx, filepath.Join(dir, "missing"), 5); ok || err != nil {
		t.Fatalf("missing file: %v, %v", ok, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := readBounded(cancelled, path, 5); err == nil {
		t.Fatal("read after cancel")
	}
}

func TestWriteAtomic(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	mustWrite(t, path, []byte("old"))
	if err := writeAtomic(ctx, path, []byte("new")); err != nil || string(mustRead(t, path)) != "new" {
		t.Fatalf("replace: %v", err)
	}
	if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
		t.Fatal(".new left behind")
	}
	if err := writeAtomic(ctx, filepath.Join(dir, "no", "such", "f"), []byte("x")); err == nil {
		t.Fatal("write into a missing folder succeeded")
	}
}
