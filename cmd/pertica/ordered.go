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
	"unicode/utf16"
	"unicode/utf8"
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
	if err := expectDelim(dec, '{'); err != nil {
		return object{}, err
	}
	o := object{vals: make(map[string]json.RawMessage)}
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
	if err := expectDelim(dec, '}'); err != nil {
		return object{}, err
	}
	return o, expectEnd(dec)
}

// parseArray reads one JSON array into its raw elements.
func parseArray(data []byte) ([]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := expectDelim(dec, '['); err != nil {
		return nil, err
	}
	var items []json.RawMessage
	for i := 0; dec.More(); i++ {
		if i >= maxObjectKeys {
			return nil, fmt.Errorf("array has more than %d elements", maxObjectKeys)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		items = append(items, raw)
	}
	if err := expectDelim(dec, ']'); err != nil {
		return nil, err
	}
	return items, expectEnd(dec)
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
		if err := json.Compact(buf, o.vals[key]); err != nil {
			return fmt.Errorf("value of %q: %w", key, err)
		}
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

// htmlEscapes are the escapes of <, > and & that encoding/json writes and Python's json module does not.
var htmlEscapes = map[string]byte{"\\" + "u003c": '<', "\\" + "u003e": '>', "\\" + "u0026": '&'}

// unescapeHTML turns the escaped <, > and & that encoding/json writes back
// into <, > and &, as Python writes them. It walks escape sequences, so an
// escaped backslash followed by "u003c" stays as it is.
func unescapeHTML(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		if data[i] != '\\' || i+1 >= len(data) {
			out = append(out, data[i])
			i++
			continue
		}
		if i+6 <= len(data) {
			if c, ok := htmlEscapes[string(data[i:i+6])]; ok {
				out = append(out, c)
				i += 6
				continue
			}
		}
		out = append(out, data[i], data[i+1])
		i += 2
	}
	return out
}

func keepIfSame(orig, fresh json.RawMessage) json.RawMessage {
	var a, b any
	if json.Unmarshal(orig, &a) == nil && json.Unmarshal(fresh, &b) == nil && reflect.DeepEqual(a, b) {
		return orig
	}
	return fresh
}

// encodePlain marshals v without HTML escaping, as Python's json module writes.
func encodePlain(v any) (json.RawMessage, error) {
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
