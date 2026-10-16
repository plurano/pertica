// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/plurano/pertica"
)

// The reference evaluator writes its files with Python's json module, which
// keeps the key order of every object. These helpers keep it too: an object is
// read as its keys in order and their raw values, and written back the same way.

// maxObjectKeys bounds the keys of one object and the elements of one array.
const maxObjectKeys = 1 << 20

// object is a JSON object with its key order.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

func (o *object) set(key string, value json.RawMessage) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

// parseObject reads one JSON object; duplicate keys and trailing data are refused.
func parseObject(data []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	o, err := readObject(dec)
	if err != nil {
		return object{}, err
	}
	return o, expectEnd(dec)
}

// parseDag reads program-dag.json in one pass: the top-level object with its
// key order and raw values, and the nodes array as one ordered object per
// node. The value of "nodes" itself is not kept; the writer renders it anew.
func parseDag(data []byte) (object, []object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := expectDelim(dec, '{'); err != nil {
		return object{}, nil, err
	}
	top := object{vals: make(map[string]json.RawMessage)}
	var nodes []object
	for i := 0; dec.More(); i++ {
		if i >= maxObjectKeys {
			return object{}, nil, fmt.Errorf("object has more than %d keys", maxObjectKeys)
		}
		key, err := readKey(dec)
		if err != nil {
			return object{}, nil, err
		}
		if _, dup := top.vals[key]; dup {
			return object{}, nil, fmt.Errorf("duplicate key %q", key)
		}
		raw, list, err := readTopValue(dec, key)
		if err != nil {
			return object{}, nil, err
		}
		if key == "nodes" {
			nodes = list
		}
		top.set(key, raw)
	}
	if err := expectDelim(dec, '}'); err != nil {
		return object{}, nil, err
	}
	if _, ok := top.vals["nodes"]; !ok {
		return object{}, nil, errors.New("no nodes list")
	}
	return top, nodes, expectEnd(dec)
}

// readTopValue reads the value of one top-level key: the nodes as objects,
// any other value raw.
func readTopValue(dec *json.Decoder, key string) (json.RawMessage, []object, error) {
	if key == "nodes" {
		nodes, err := readObjects(dec)
		if err != nil {
			return nil, nil, fmt.Errorf("nodes: %w", err)
		}
		return nil, nodes, nil
	}
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, nil, fmt.Errorf("value of %q: %w", key, err)
	}
	return raw, nil, nil
}

// readObjects reads a JSON array of objects from the decoder.
func readObjects(dec *json.Decoder) ([]object, error) {
	if err := expectDelim(dec, '['); err != nil {
		return nil, err
	}
	var out []object
	for i := 0; dec.More(); i++ {
		if i >= maxObjectKeys {
			return nil, fmt.Errorf("array has more than %d elements", maxObjectKeys)
		}
		o, err := readObject(dec)
		if err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		out = append(out, o)
	}
	return out, expectDelim(dec, ']')
}

// readObject reads one JSON object from the decoder; duplicate keys are refused.
func readObject(dec *json.Decoder) (object, error) {
	if err := expectDelim(dec, '{'); err != nil {
		return object{}, err
	}
	o := object{keys: make([]string, 0, 16), vals: make(map[string]json.RawMessage, 16)}
	for i := 0; dec.More(); i++ {
		if i >= maxObjectKeys {
			return object{}, fmt.Errorf("object has more than %d keys", maxObjectKeys)
		}
		key, err := readKey(dec)
		if err != nil {
			return object{}, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return object{}, fmt.Errorf("value of %q: %w", key, err)
		}
		if _, dup := o.vals[key]; dup {
			return object{}, fmt.Errorf("duplicate key %q", key)
		}
		o.set(key, raw)
	}
	return o, expectDelim(dec, '}')
}

func readKey(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("read key: %w", err)
	}
	key, ok := tok.(string)
	if !ok {
		return "", fmt.Errorf("want a key, got %v", tok)
	}
	return key, nil
}

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("want %q: %w", want, err)
	}
	if got, ok := tok.(json.Delim); !ok || got != want {
		return fmt.Errorf("want %q, got %v", want, tok)
	}
	return nil
}

func expectEnd(dec *json.Decoder) error {
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

// compact writes the object as compact JSON, values compacted.
func (o object) compact(buf *bytes.Buffer) error {
	buf.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		quoted, err := encodePlain(key)
		if err != nil {
			return fmt.Errorf("key %q: %w", key, err)
		}
		buf.Write(quoted)
		buf.WriteByte(':')
		writeCompact(buf, o.vals[key])
	}
	buf.WriteByte('}')
	return nil
}

// merge lays fresh over the original: original keys that remain keep their
// place, new keys follow in the order of hint (the order events introduced
// them), then in fresh's order; a value that did not change keeps its bytes.
func merge(orig, fresh object, hint []string) object {
	out := object{vals: make(map[string]json.RawMessage, len(fresh.keys))}
	for _, key := range orig.keys {
		if value, ok := fresh.vals[key]; ok {
			out.set(key, keepIfSame(orig.vals[key], value))
		}
	}
	for _, keys := range [][]string{hint, fresh.keys} {
		for _, key := range keys {
			value, inFresh := fresh.vals[key]
			if _, done := out.vals[key]; inFresh && !done {
				out.set(key, value)
			}
		}
	}
	return out
}

func keepIfSame(orig, fresh json.RawMessage) json.RawMessage {
	// The same text means the same value; only a textual difference needs a
	// decode. The file holds non-ASCII text escaped, fresh text holds it raw.
	if sameText(orig, fresh) || (!isASCII(fresh) && sameText(orig, asciiEscape(fresh))) {
		return orig
	}
	var a, b any
	if json.Unmarshal(orig, &a) == nil && json.Unmarshal(fresh, &b) == nil && reflect.DeepEqual(a, b) {
		return orig
	}
	return fresh
}

// isJSONSpace reports the four whitespace bytes JSON allows between tokens.
func isJSONSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\r' || c == '\t' }

// textScan follows a JSON text byte by byte, so whitespace inside strings is
// told from the whitespace between tokens.
type textScan struct{ inString, escaped bool }

// between takes the next byte and reports whether it is whitespace between tokens.
func (s *textScan) between(c byte) bool {
	switch {
	case s.inString && s.escaped:
		s.escaped = false
	case s.inString && c == '\\':
		s.escaped = true
	case c == '"':
		s.inString = !s.inString
	case !s.inString && isJSONSpace(c):
		return true
	}
	return false
}

// writeCompact appends a valid JSON value without the whitespace between its
// tokens, as json.Compact does; text inside strings is copied as it is.
func writeCompact(buf *bytes.Buffer, raw []byte) {
	var scan textScan
	for _, c := range raw {
		if !scan.between(c) {
			buf.WriteByte(c)
		}
	}
}

// sameText reports whether orig, without the whitespace between its tokens,
// is byte for byte the compact value fresh.
func sameText(orig, fresh []byte) bool {
	var scan textScan
	j := 0
	for _, c := range orig {
		if scan.between(c) {
			continue
		}
		if j >= len(fresh) || fresh[j] != c {
			return false
		}
		j++
	}
	return j == len(fresh)
}

func isASCII(data []byte) bool {
	for _, c := range data {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// valueEncoder writes values as encodePlain does, reusing one encoder, and
// writes plain text, whole numbers, booleans, null and lists of plain text
// directly.
type valueEncoder struct {
	buf bytes.Buffer
	enc *json.Encoder
}

func newValueEncoder() *valueEncoder {
	e := &valueEncoder{}
	e.enc = json.NewEncoder(&e.buf)
	e.enc.SetEscapeHTML(false)
	return e
}

func (e *valueEncoder) encode(v any) (json.RawMessage, error) {
	if raw, ok := plainJSON(v); ok {
		return raw, nil
	}
	e.buf.Reset()
	if err := e.enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.Clone(bytes.TrimRight(e.buf.Bytes(), "\n")), nil
}

// plainJSON encodes the values that need no escaping exactly as the encoder
// writes them; ok is false for every other value.
func plainJSON(v any) (json.RawMessage, bool) {
	switch x := v.(type) {
	case string:
		return quotePlain(x)
	case pertica.State:
		return quotePlain(string(x))
	case int64:
		return strconv.AppendInt(nil, x, 10), true
	case bool:
		return strconv.AppendBool(nil, x), true
	case nil:
		return json.RawMessage("null"), true
	case []string:
		return plainList(x)
	}
	return nil, false
}

// quotePlain quotes text the encoder (without HTML escaping) writes unchanged:
// valid UTF-8 without control characters, quotes, backslashes, U+2028 or U+2029.
func quotePlain(s string) (json.RawMessage, bool) {
	for _, r := range s {
		if r < 0x20 || r == '"' || r == '\\' || r == utf8.RuneError || r == 0x2028 || r == 0x2029 {
			return nil, false
		}
	}
	out := make([]byte, 0, len(s)+2)
	out = append(out, '"')
	out = append(out, s...)
	return append(out, '"'), true
}

func plainList(items []string) (json.RawMessage, bool) {
	out := []byte{'['}
	for i, item := range items {
		quoted, ok := quotePlain(item)
		if !ok {
			return nil, false
		}
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, quoted...)
	}
	return append(out, ']'), true
}

// encodePlain marshals v without HTML escaping, as Python's json module writes.
func encodePlain(v any) (json.RawMessage, error) {
	if raw, ok := plainJSON(v); ok {
		return raw, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// asciiEscape writes every non-ASCII character as \uXXXX (surrogate pairs above
// U+FFFF), the form of Python's json.dumps with ensure_ascii. In valid JSON,
// non-ASCII bytes occur only inside strings, so the scan needs no parser.
func asciiEscape(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		if data[i] < utf8.RuneSelf {
			out = append(out, data[i])
			i++
			continue
		}
		r, size := utf8.DecodeRune(data[i:])
		i += size
		if r > 0xFFFF {
			hi, lo := utf16.EncodeRune(r)
			out = fmt.Appendf(out, `\u%04x\u%04x`, hi, lo)
			continue
		}
		out = fmt.Appendf(out, `\u%04x`, r)
	}
	return out
}

// pySeparators spaces compact JSON the way Python's json.dumps does by default:
// ", " between items and ": " after keys. Strings are copied untouched.
func pySeparators(compact []byte) []byte {
	out := make([]byte, 0, len(compact)+len(compact)/8)
	inString, escaped := false, false
	for _, c := range compact {
		out = append(out, c)
		switch {
		case inString && escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case !inString && (c == ',' || c == ':'):
			out = append(out, ' ')
		}
	}
	return out
}
