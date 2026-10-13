// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// The fast paths must decide every input as the decoder does: when a fast
// path accepts, the decoder accepts too and gives the same value.

func fastCases() []string {
	esc := func(hex string) string { return "\\" + "u" + hex }
	return []string{
		`"plain"`, `""`, `"` + string(rune(0xfc)) + ` ` + string(rune(0x2713)) + `"`, `"q \"x\""`, `"tab` + "\\t" + `"`,
		`"` + esc("00fc") + `"`, `"` + esc("d83d") + esc("de00") + `"`, "\"a\x01b\"", "\"\xff\"", `"unterminated`, `x"`,
		`0`, `-0`, `1`, `-17`, `9223372036854775807`, `9223372036854775808`, `-9223372036854775809`, `1.0`, `1.5e3`, `1E5`,
		`-2.5e-7`, `1e400`, `true`, `false`, `null`, `nul`, `[]`, `[ ]`, `["a"]`, `[ "a" , "b" ]`, "[\n  \"N1\",\n  \"N2\"\n ]",
		`["a",]`, `[,"a"]`, `["a" "b"]`, `["a",1]`, `[["a"]]`, `["a"`, `"a"]`, `["` + esc("00fc") + `"]`, `{"a":1}`, `[ ]x`,
		`["a","b"] `, ` "a"`,
		`1.`, `01`, `-`, `1e`, `1e+`, `.5`, `+1`, `0x10`, `1_000`, `Infinity`, `-Inf`, `1.5.2`, `-01`, `1e5.0`,
	}
}

func TestFastValueMatchesTheDecoder(t *testing.T) {
	for _, raw := range fastCases() {
		checkFastValue(t, raw)
	}
}

func checkFastValue(t *testing.T, raw string) {
	t.Helper()
	fast, ok := fastValue([]byte(raw))
	slow, err := decodeValue([]byte(raw))
	if ok && (err != nil || !reflect.DeepEqual(fast, slow)) {
		t.Fatalf("%q: fast path gave %#v, decoder %#v (%v)", raw, fast, slow, err)
	}
	if text, ok := fastText([]byte(raw)); ok {
		var want string
		if err := decodeStrict([]byte(raw), &want); err != nil || want != text {
			t.Fatalf("%q: fastText gave %q, decoder %q (%v)", raw, text, want, err)
		}
	}
	if list, ok := fastTextList([]byte(raw)); ok {
		var want []string
		if err := decodeStrict([]byte(raw), &want); err != nil || !reflect.DeepEqual(list, want) {
			t.Fatalf("%q: fastTextList gave %#v, decoder %#v (%v)", raw, list, want, err)
		}
	}
}

// TestFastValueMatchesTheDecoderOnRandomValues draws 2000 values: text with
// random runes (quotes, backslashes, control characters, non-ASCII), numbers
// and lists, encoded and spaced at random, some of them cut short.
func randomValue(rng *rand.Rand, text func() string) any {
	switch rng.IntN(4) {
	case 0:
		return text()
	case 1:
		return rng.Int64() - rng.Int64()
	case 2:
		return rng.NormFloat64() * 1e6
	}
	list := make([]string, rng.IntN(4))
	for j := range list {
		list[j] = text()
	}
	return list
}

func TestFastValueMatchesTheDecoderOnRandomValues(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 8))
	runes := []rune{'a', 'Z', '0', ' ', '"', '\\', '\t', 0x01, 0xfc, 0x2713, 0x2028, 0x1f600, '<', '&'}
	text := func() string {
		var b strings.Builder
		for range rng.IntN(8) {
			b.WriteRune(runes[rng.IntN(len(runes))])
		}
		return b.String()
	}
	for i := range 2000 {
		v := randomValue(rng, text)
		data, err := json.MarshalIndent(v, strings.Repeat(" ", rng.IntN(2)), strings.Repeat(" ", rng.IntN(3)))
		if err != nil {
			t.Fatal(err)
		}
		if rng.IntN(10) == 0 && len(data) > 1 {
			data = data[:rng.IntN(len(data))]
		}
		t.Run("", func(t *testing.T) { checkFastValue(t, string(data)) })
		if t.Failed() {
			t.Fatalf("case %d", i)
		}
	}
}
