// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/plurano/pertica"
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
}

func TestParseDag(t *testing.T) {
	for _, bad := range []string{`{"nodes": []} []`, `{"id": "x"}`, `{"nodes": [1]}`, `{"nodes": {}}`, `{"nodes": [], "nodes": []}`,
		`{"nodes": [{"id": "A", "id": "B"}]}`} {
		if _, _, err := parseDag([]byte(bad)); err == nil {
			t.Errorf("parseDag accepted %q", bad)
		}
	}
	top, nodes, err := parseDag([]byte(`{"b": [1, 2], "nodes": [{"id": "A", "x": {"y": 1}}, {}], "a": 1}`))
	if err != nil || !slices.Equal(top.keys, []string{"b", "nodes", "a"}) || len(nodes) != 2 || string(nodes[0].vals["x"]) != `{"y": 1}` {
		t.Fatalf("parseDag: %v %v %d", err, top.keys, len(nodes))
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

// TestEncoderFastPathsMatchTheEncoder checks that the direct paths of
// valueEncoder write what the encoder itself writes, for every kind of text.
func TestEncoderFastPathsMatchTheEncoder(t *testing.T) {
	special := []string{"", "plain", "<&>", `q"x`, `b\s`, "tab\tx", "nl\nx", string(rune(0xfc)), string(rune(0x2713)),
		string(rune(0x2028)), string(rune(0x2029)), string(rune(0x1f600)), "\xff", "a\x01b"}
	values := []any{nil, true, false, int64(0), int64(-42), int64(9223372036854775807), pertica.StateInProgress,
		[]string{}, []string{"a", "b"}, special, []string{"ok", "\xff"}}
	for _, s := range special {
		values = append(values, s)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	ve := newValueEncoder()
	for _, v := range values {
		buf.Reset()
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
		got, err := ve.encode(v)
		if want := bytes.TrimRight(buf.Bytes(), "\n"); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%#v: got %s, encoder %s (%v)", v, got, want, err)
		}
	}
}

func TestWriteCompactMatchesJSONCompact(t *testing.T) {
	docs := []string{`{"a": [1, 2, {"b": "x y"}], "c": "q \" ` + "\\\\" + ` x", "d": [ ]}`, "[\n 1,\n \"two words\",\n {\n  \"k\": null\n }\n]",
		`"text with  spaces"`, `  42  `, "{\r\n\t\"a\" : true\r\n}"}
	for _, doc := range docs {
		var want, got bytes.Buffer
		if err := json.Compact(&want, []byte(doc)); err != nil {
			t.Fatal(err)
		}
		writeCompact(&got, []byte(doc))
		if got.String() != want.String() {
			t.Errorf("%q: got %q, json.Compact %q", doc, got.String(), want.String())
		}
		if !sameText([]byte(doc), want.Bytes()) {
			t.Errorf("%q: sameText must see the compact form as the same text", doc)
		}
	}
	for _, pair := range [][2]string{{`"a b"`, `"ab"`}, {`[1, 2]`, `[1,2,3]`}, {`[1,2]`, `[1,2`}, {`"x"`, `"y"`}} {
		if sameText([]byte(pair[0]), []byte(pair[1])) {
			t.Errorf("sameText(%q, %q) must be false", pair[0], pair[1])
		}
	}
}
