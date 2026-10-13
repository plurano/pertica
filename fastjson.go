// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"bytes"
	"strconv"
	"unicode/utf8"
)

// Decoder-free paths for the JSON shapes a planning graph is made of: text
// without escapes, numbers, true, false, null and arrays of such text. Each
// returns ok false for anything else, and the caller then takes the decoder,
// so a fast path never decides a case differently from it.

// fastText decodes a JSON string without escapes or control characters.
// Invalid UTF-8 is left to the decoder, which replaces it.
func fastText(raw []byte) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	body := raw[1 : len(raw)-1]
	for _, c := range body {
		if c == '\\' || c == '"' || c < 0x20 {
			return "", false
		}
	}
	if !utf8.Valid(body) {
		return "", false
	}
	return string(body), true
}

// fastScalar decodes text, a number (int64 when whole, else float64, as
// normalizeNumbers does), true, false or null.
func fastScalar(raw []byte) (any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	switch c := raw[0]; {
	case c == '"':
		return fastText(raw)
	case c == '-' || (c >= '0' && c <= '9'):
		return fastNumber(raw)
	case bytes.Equal(raw, []byte("true")):
		return true, true
	case bytes.Equal(raw, []byte("false")):
		return false, true
	case bytes.Equal(raw, []byte("null")):
		return nil, true
	}
	return nil, false
}

// fastNumber decodes a JSON number: int64 when whole, else float64.
func fastNumber(raw []byte) (any, bool) {
	if !jsonNumber(raw) {
		return nil, false
	}
	if i, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return i, true
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	return f, err == nil
}

// jsonNumber reports whether raw is a number in JSON's grammar:
// -? (0 | [1-9][0-9]*) (. [0-9]+)? ([eE] [+-]? [0-9]+)?. strconv alone also
// takes forms JSON does not ("1.", "1_0", "0x1p3", "Inf").
func jsonNumber(raw []byte) bool {
	i, ok := integerPart(raw)
	if ok {
		i, ok = fractionPart(raw, i)
	}
	if ok {
		i, ok = exponentPart(raw, i)
	}
	return ok && i == len(raw)
}

func integerPart(raw []byte) (int, bool) {
	i := 0
	if i < len(raw) && raw[i] == '-' {
		i++
	}
	switch {
	case i < len(raw) && raw[i] == '0':
		return i + 1, true
	case i < len(raw) && raw[i] >= '1' && raw[i] <= '9':
		return skipDigits(raw, i), true
	}
	return i, false
}

func fractionPart(raw []byte, i int) (int, bool) {
	if i >= len(raw) || raw[i] != '.' {
		return i, true
	}
	j := skipDigits(raw, i+1)
	return j, j > i+1
}

func exponentPart(raw []byte, i int) (int, bool) {
	if i >= len(raw) || (raw[i] != 'e' && raw[i] != 'E') {
		return i, true
	}
	i++
	if i < len(raw) && (raw[i] == '+' || raw[i] == '-') {
		i++
	}
	j := skipDigits(raw, i)
	return j, j > i
}

func skipDigits(raw []byte, i int) int {
	for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
		i++
	}
	return i
}

// fastTextList decodes an array of strings without escapes, whitespace
// between the elements allowed. An empty array gives an empty, non-nil list.
func fastTextList(raw []byte) ([]string, bool) {
	rest := bytes.TrimSpace(raw)
	if len(rest) < 2 || rest[0] != '[' || rest[len(rest)-1] != ']' {
		return nil, false
	}
	rest = bytes.TrimSpace(rest[1 : len(rest)-1])
	items := []string{}
	for steps := 0; len(rest) > 0 && steps <= len(raw); steps++ {
		text, after, ok := nextListText(rest)
		if !ok {
			return nil, false
		}
		items, rest = append(items, text), after
	}
	return items, len(rest) == 0
}

// nextListText takes one plain string off the front of a list's inside, with
// the comma after it; a trailing comma is refused.
func nextListText(rest []byte) (string, []byte, bool) {
	end := bytes.IndexByte(rest[min(1, len(rest)):], '"')
	if rest[0] != '"' || end < 0 {
		return "", nil, false
	}
	text, ok := fastText(rest[:end+2])
	if !ok {
		return "", nil, false
	}
	rest = bytes.TrimSpace(rest[end+2:])
	if len(rest) == 0 {
		return text, rest, true
	}
	if rest[0] != ',' {
		return "", nil, false
	}
	rest = bytes.TrimSpace(rest[1:])
	return text, rest, len(rest) > 0
}

// fastValue decodes a field value: a scalar, or an array of plain strings as
// []any. Everything else goes to the decoder.
func fastValue(raw []byte) (any, bool) {
	if v, ok := fastScalar(raw); ok {
		return v, true
	}
	list, ok := fastTextList(raw)
	if !ok {
		return nil, false
	}
	out := make([]any, len(list))
	for i := range list {
		out[i] = list[i]
	}
	return out, true
}
