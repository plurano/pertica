// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package plan

import (
	"math"
	"testing"
	"time"
)

var day = time.Date(2026, 10, 13, 15, 30, 0, 0, time.Local)

func TestRound2LikePython(t *testing.T) {
	// round(x, 2) in Python: the exact binary value, correctly rounded, ties to even.
	cases := map[float64]float64{2.675: 2.67, 0.125: 0.12, 0.375: 0.38, 1.005: 1, 2.5: 2.5, -0.004: 0, 1.0 / 3: 0.33}
	for in, want := range cases {
		if got := Round2(in); got != want {
			t.Errorf("Round2(%v) = %v, want %v", in, got, want)
		}
	}
	if got := Round2(-0.004); !math.Signbit(got) {
		t.Error("Round2(-0.004) must keep the sign, as Python's -0.0")
	}
}

func TestRepr(t *testing.T) {
	cases := map[string]any{
		"3.0": 3.0, "2.66": 2.66, "1e-05": 0.00001, "0.0001": 0.0001, "1.5e+16": 1.5e16, "-0.0": math.Copysign(0, -1),
		"inf": math.Inf(1), "nan": math.NaN(), "None": nil, "True": true, "False": false, "7": int64(7), "-2": -2, "text": "text",
	}
	for want, in := range cases {
		if got := Repr(in); got != want {
			t.Errorf("Repr(%#v) = %q, want %q", in, got, want)
		}
	}
}

func TestTier(t *testing.T) {
	for want, fields := range map[int]map[string]any{
		0: {"class": "survival"}, 1: {"class": "continuity"}, 2: {"class": "growth"},
	} {
		if got, err := Tier(fields); err != nil || got != want {
			t.Errorf("%v: %d, %v", fields, got, err)
		}
	}
	for _, fields := range []map[string]any{{}, {"class": ""}, {"class": nil}} {
		if got, err := Tier(fields); err != nil || got != 2 {
			t.Errorf("%v must count as growth: %d, %v", fields, got, err)
		}
	}
	for _, fields := range []map[string]any{{"class": "luxury"}, {"class": int64(1)}, {"class": true}} {
		if _, err := Tier(fields); err == nil {
			t.Errorf("%v was accepted", fields)
		}
	}
}

func TestCost(t *testing.T) {
	cases := []struct {
		fields map[string]any
		want   float64
	}{
		{map[string]any{}, 3},
		{map[string]any{"effort": int64(0)}, 1},
		{map[string]any{"effort": int64(2), "units": int64(19)}, 2},
		{map[string]any{"effort": int64(2), "units_from_forge": true, "units": int64(4)}, 2 * 3},
		{map[string]any{"effort": int64(2), "units_from_forge": true, "units": int64(0)}, 2},
		{map[string]any{"effort": int64(2), "units_from_forge": true, "units": nil}, 2},
		{map[string]any{"effort": int64(2), "units_from_forge": true}, 2},
		{map[string]any{"effort": int64(2), "units_from_forge": false, "units": int64(4)}, 2},
		// a milestone of 20 issues, 16 closed: it costs its 4 open issues
		{map[string]any{"effort": int64(2), "units_from_forge": true, "units": int64(20), "units_done": int64(16)}, 2 * 3},
		{map[string]any{"effort": int64(2), "units_from_forge": true, "units": int64(5), "units_done": int64(5)}, 2},
		{map[string]any{"effort": int64(2), "units_from_forge": true, "units": int64(4), "units_done": nil}, 2 * 3},
	}
	for _, c := range cases {
		if got, err := Cost(c.fields); err != nil || got != c.want {
			t.Errorf("Cost(%v) = %v, %v; want %v", c.fields, got, err, c.want)
		}
	}
	if _, err := Cost(map[string]any{"effort": "2"}); err == nil {
		t.Error("effort as text was accepted")
	}
	if _, err := Cost(map[string]any{"effort": int64(2), "units_from_forge": true, "units": int64(4), "units_done": "1"}); err == nil {
		t.Error("units_done as text was accepted")
	}
}

func TestUrgency(t *testing.T) {
	cases := map[string]float64{"": 0, "2026-10-13": 2, "2026-09-01": 2 + 42.0/49, "2026-10-20": 1, "2026-10-20T23:59:00": 1, "2026-11-17": 2.0 / 6}
	for due, want := range cases {
		fields := map[string]any{}
		if due != "" {
			fields["due"] = due
		}
		if got, err := Urgency(fields, day); err != nil || math.Abs(got-want) > 1e-12 {
			t.Errorf("due %q: %v, %v; want %v", due, got, err, want)
		}
	}
	for _, due := range []any{"next week", "2026-13-01", int64(20261013)} {
		if _, err := Urgency(map[string]any{"due": due}, day); err == nil {
			t.Errorf("due %v was accepted", due)
		}
	}
}

// Equal nodes rank by their due date: overdue first, then due today, near, far
// and none. Scores are rounded, so the dates sit far enough apart to differ.
func TestScoreRanksDueDates(t *testing.T) {
	order := []struct{ name, due string }{
		{"overdue", "2026-10-06"}, {"today", "2026-10-13"}, {"near", "2026-10-15"}, {"far", "2026-12-31"}, {"none", ""},
	}
	var last float64
	for i, c := range order {
		fields := map[string]any{"gain": int64(3), "effort": int64(2)}
		if c.due != "" {
			fields["due"] = c.due
		}
		got, err := Score(fields, 0, day)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		t.Logf("%-7s due %-10s score %v", c.name, c.due, got)
		if i > 0 && got >= last {
			t.Errorf("%s scores %v, not below %s at %v", c.name, got, order[i-1].name, last)
		}
		last = got
	}
}

// The term is monotone through the due date itself: a day before it scores less
// than the day, a day after it more, and no overdue node passes the bound.
func TestUrgencyAtTheDueDate(t *testing.T) {
	at := func(due string) float64 {
		t.Helper()
		got, err := Urgency(map[string]any{"due": due}, day)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before, on, after := at("2026-10-14"), at("2026-10-13"), at("2026-10-12")
	t.Logf("due tomorrow %v, today %v, yesterday %v", before, on, after)
	if on != 2 || before >= on || after <= on {
		t.Errorf("want tomorrow < today = 2 < yesterday, got %v, %v, %v", before, on, after)
	}
	if far := at("1970-01-01"); far >= UrgencyBound || far <= after {
		t.Errorf("56 years overdue: %v, want above %v and below %v", far, after, UrgencyBound)
	}
}

func TestScore(t *testing.T) {
	// (gain 2 + log2(1+3) + reuse log2(1 + 3*3) + 0) / effort 2 = (2 + 2 + 3.3219...) / 2
	named := map[string]any{"gain": int64(2), "effort": int64(2), "recurs": int64(2),
		"consumers_measured": []any{"o/a", "o/b"}, "consumers_planned": []string{"N1", "N2"}}
	got, err := Score(named, 3, day)
	if err != nil || got != 3.66 {
		t.Fatalf("score %v, %v; want 3.66", got, err)
	}
	if got, err := Score(map[string]any{}, 0, day); err != nil || got != 1 {
		t.Fatalf("defaults: %v, %v; want gain 3 / effort 3 = 1", got, err)
	}
	for _, fields := range []map[string]any{{"gain": "high"}, {"gain": nil}, {"consumers_measured": "many"}, {"consumers_planned": 4}, {"due": "soon"}, {"effort": []any{1}},
		{"labels": "security"}, {"maturity": "red"}} {
		if _, err := Score(fields, 0, day); err == nil {
			t.Errorf("%v was accepted", fields)
		}
	}
}

// NamedConsumers counts both ref lists in either decoded form; the bare
// consumers number leaves the score (ledger graph-rank-consumers-named-20261014).
func TestNamedConsumers(t *testing.T) {
	cases := []struct {
		name   string
		fields map[string]any
		want   float64
	}{
		{"none", map[string]any{}, 0},
		{"bare number only", map[string]any{"consumers": int64(37)}, 0},
		{"measured from JSON", map[string]any{"consumers_measured": []any{"o/a", "o/b", "o/c"}}, 3},
		{"loaded graph form", map[string]any{"consumers_measured": []string{"o/a"}, "consumers_planned": []string{"N1"}}, 2},
		{"empty lists", map[string]any{"consumers_measured": []any{}, "consumers_planned": []string{}}, 0},
	}
	for _, c := range cases {
		got, err := NamedConsumers(c.fields)
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	bare, err := Reuse(map[string]any{"consumers": int64(37), "recurs": int64(2)})
	if err != nil || bare != 0 {
		t.Errorf("bare consumers moved the reuse term: %v, %v", bare, err)
	}
}

// Severity floors the class (P0 survival, P1 continuity, P2 and P3 leave it), and a
// parked node ranks after every class whatever its class or severity says.
func TestTierSeverityAndParked(t *testing.T) {
	cases := []struct {
		fields map[string]any
		want   int
	}{
		{map[string]any{"severity": "P0"}, 0},
		{map[string]any{"severity": "P1"}, 1},
		{map[string]any{"severity": "P1", "class": "survival"}, 0},
		{map[string]any{"severity": "P2"}, 2},
		{map[string]any{"severity": "P3", "class": "continuity"}, 1},
		{map[string]any{"parked": true, "severity": "P0", "class": "survival"}, ParkedTier},
		{map[string]any{"parked": false, "severity": "P0"}, 0},
	}
	for _, c := range cases {
		got, err := Tier(c.fields)
		if err != nil || got != c.want {
			t.Errorf("Tier(%v) = %d, %v; want %d", c.fields, got, err, c.want)
		}
	}
}

// RankLift: log2(1 + open nodes) for an open, unparked graph-truth node; nothing
// for a done, parked or plain node, or without open nodes.
func TestRankLift(t *testing.T) {
	gt := map[string]any{"rank_input": true}
	if got := RankLift(gt, false, 63); got != 6 {
		t.Errorf("lift %v, want 6", got)
	}
	for name, c := range map[string]struct {
		fields map[string]any
		done   bool
		open   int
	}{
		"done":     {gt, true, 63},
		"parked":   {map[string]any{"rank_input": true, "parked": true}, false, 63},
		"plain":    {map[string]any{}, false, 63},
		"false":    {map[string]any{"rank_input": false}, false, 63},
		"no nodes": {gt, false, 0},
	} {
		if got := RankLift(c.fields, c.done, c.open); got != 0 {
			t.Errorf("%s: lift %v, want 0", name, got)
		}
	}
	plain, errPlain := ScoreLifted(map[string]any{"gain": int64(3), "effort": int64(2)}, 0, day, false, 63)
	lifted, errLifted := ScoreLifted(map[string]any{"gain": int64(3), "effort": int64(2), "rank_input": true}, 0, day, false, 63)
	if errPlain != nil || errLifted != nil || lifted != plain+6 {
		t.Errorf("lift beside the cost term: %v vs %v", lifted, plain)
	}
}

// Risk is program_dag.risk (ledger engine-ranking-v2-risk-term-home): severity
// points, a security or bug label, a red main; a wrong type is an error.
func TestRisk(t *testing.T) {
	cases := []struct {
		name   string
		fields map[string]any
		want   float64
	}{
		{"no fields", map[string]any{}, 0},
		{"P0", map[string]any{"severity": "P0"}, 3},
		{"P1", map[string]any{"severity": "P1"}, 2},
		{"P2", map[string]any{"severity": "P2"}, 1},
		{"P3", map[string]any{"severity": "P3"}, 0},
		{"security label", map[string]any{"labels": []any{"security"}}, 2},
		{"bug label", map[string]any{"labels": []string{"bug"}}, 1},
		{"both labels, one counted once", map[string]any{"labels": []any{"security", "bug", "security"}}, 3},
		{"empty labels", map[string]any{"labels": []any{}}, 0},
		{"red main", map[string]any{"maturity": map[string]any{"main_red": int64(2)}}, 1},
		{"green main", map[string]any{"maturity": map[string]any{"main_red": int64(0)}}, 0},
		{"P1 and security", map[string]any{"severity": "P1", "labels": []any{"security"}}, 4},
	}
	for _, c := range cases {
		if got, err := Risk(c.fields); err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	for _, fields := range []map[string]any{{"labels": "security"}, {"labels": []any{1}}, {"maturity": "red"}, {"maturity": map[string]any{"main_red": "yes"}}} {
		if _, err := Risk(fields); err == nil {
			t.Errorf("%v was accepted", fields)
		}
	}
}

// A security fix outranks a chore of the same cost (planted case of the order).
func TestScoreRanksSecurityFixAboveChore(t *testing.T) {
	chore := map[string]any{"gain": int64(3), "effort": int64(2)}
	fix := map[string]any{"gain": int64(3), "effort": int64(2), "labels": []any{"security"}}
	a, errA := Score(chore, 0, day)
	b, errB := Score(fix, 0, day)
	if errA != nil || errB != nil || b <= a {
		t.Fatalf("security fix %v (%v) not above chore %v (%v)", b, errB, a, errA)
	}
}
