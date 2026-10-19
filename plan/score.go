// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package plan

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The plan score of the reference (program_dag.score, cost, urgency, tier):
// gain over effort, with saturating reach, reuse and deadline terms and no
// caps. Every function reads a node's fields the way the reference reads its
// dict: an absent field takes the reference default, a field of the wrong type
// is an error where the reference would raise.

// Score is program_dag.score: (gain + log2(1 + reach) + reuse + urgency + risk)
// / cost, rounded to two decimals as Python's round does. reach is the number
// of open nodes the node unblocks or closes (Graph.Reach); today is the date
// the deadline term counts from.
func Score(fields map[string]any, reach int, today time.Time) (float64, error) {
	return ScoreLifted(fields, reach, today, false, 0)
}

// ScoreLifted is Score plus the structural lift of a graph-truth node: the value
// per cost term, then RankLift beside it (not under the cost), as program_dag.score.
func ScoreLifted(fields map[string]any, reach int, today time.Time, done bool, openCount int) (float64, error) {
	gain, err := number(fields, "gain", 3)
	if err != nil {
		return 0, err
	}
	reuse, err := Reuse(fields)
	if err != nil {
		return 0, err
	}
	urgency, err := Urgency(fields, today)
	if err != nil {
		return 0, err
	}
	risk, err := Risk(fields)
	if err != nil {
		return 0, err
	}
	cost, err := Cost(fields)
	if err != nil {
		return 0, err
	}
	return Round2((gain+math.Log2(1+float64(reach))+reuse+urgency+risk)/cost + RankLift(fields, done, openCount)), nil
}

// severityPoints and labelPoints are program_dag's risk rule: severity
// points, and the forge labels that mark a security or bug fix.
var (
	severityPoints = map[string]float64{"P0": 3, "P1": 2, "P2": 1}
	labelPoints    = map[string]float64{"security": 2, "bug": 1}
)

// Risk is program_dag.risk: severity points (P0 3, P1 2, P2 1, any other or
// none 0), plus 2 for a "security" label and 1 for a "bug" label (labels, a
// list of strings, each label counted once), plus 1 when the node's
// repository has a red main (maturity.main_red above 0). A missing or empty
// field adds nothing; a field of the wrong type is an error, as the reference
// raises (ledger engine-ranking-v2-risk-term-home).
func Risk(fields map[string]any) (float64, error) {
	labels, err := stringList("labels", fields["labels"])
	if err != nil {
		return 0, err
	}
	risk, err := mainRed(fields["maturity"])
	if err != nil {
		return 0, err
	}
	if severity, ok := fields["severity"].(string); ok {
		risk += severityPoints[severity]
	}
	seen := make(map[string]bool, len(labels))
	for _, label := range labels {
		if !seen[label] {
			seen[label] = true
			risk += labelPoints[label]
		}
	}
	return risk, nil
}

// stringList reads a list of strings in either decoded form; a value Python
// reads as false (absent, null, empty) is an empty list.
func stringList(name string, v any) ([]string, error) {
	if !truthy(v) {
		return nil, nil
	}
	switch x := v.(type) {
	case []string:
		return x, nil
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("field %s: want a list of strings, got %T", name, item)
			}
			out = append(out, text)
		}
		return out, nil
	}
	return nil, fmt.Errorf("field %s: want a list of strings, got %T", name, v)
}

// mainRed is 1 when a repository's maturity record counts a red main, else 0.
func mainRed(v any) (float64, error) {
	if !truthy(v) {
		return 0, nil
	}
	record, ok := v.(map[string]any)
	if !ok {
		return 0, fmt.Errorf("field maturity: want a mapping, got %T", v)
	}
	if !truthy(record["main_red"]) {
		return 0, nil
	}
	red, err := toFloat("maturity.main_red", record["main_red"])
	if err != nil || red <= 0 {
		return 0, err
	}
	return 1, nil
}

// RankLift is the lift of a graph-truth node (field rank_input): the rank of every
// open node reads it, so it counts each as a consumer, log2(1 + open nodes), derived
// at compute time and never stored. A done or parked node lifts nothing.
func RankLift(fields map[string]any, done bool, openCount int) float64 {
	input, isBool := fields["rank_input"].(bool)
	parked, parkedBool := fields["parked"].(bool)
	if !isBool || !input || (parkedBool && parked) || done || openCount <= 0 {
		return 0
	}
	return math.Log2(1 + float64(openCount))
}

// Reuse is the reuse term: log2(1 + max(consumers - 1, 0) * (1 + recurs)). A
// node whose output several repositories consume removes work each of them
// would repeat; reach cannot see that. consumers is NamedConsumers: the bare
// consumers number is display only and leaves the score.
func Reuse(fields map[string]any) (float64, error) {
	consumers, err := NamedConsumers(fields)
	if err != nil {
		return 0, err
	}
	recurs, err := number(fields, "recurs", 0)
	if err != nil {
		return 0, err
	}
	return math.Log2(1 + math.Max(consumers-1, 0)*(1+recurs)), nil
}

// Cost is program_dag.cost: max(effort, 1); for a forge milestone
// (units_from_forge) scaled by 1 + log2(max(units left, 1)), so a milestone of
// many open issues weighs more than one of a single issue. Units left are
// units minus units_done: a milestone that records its closed issues as
// units_done (units = all its issues) costs what is still open, not what it
// ever held.
func Cost(fields map[string]any) (float64, error) {
	effort, err := number(fields, "effort", 3)
	if err != nil {
		return 0, err
	}
	effort = math.Max(effort, 1)
	if !truthy(fields["units_from_forge"]) {
		return effort, nil
	}
	units, err := countField(fields, "units", 1)
	if err != nil {
		return 0, err
	}
	done, err := countField(fields, "units_done", 0)
	if err != nil {
		return 0, err
	}
	return effort * (1 + math.Log2(math.Max(units-done, 1))), nil
}

// countField reads an optional count; an absent or null field is fallback.
func countField(fields map[string]any, name string, fallback float64) (float64, error) {
	value := fields[name]
	if !truthy(value) {
		return fallback, nil
	}
	return toFloat(name, value)
}

// UrgencyBound is the ceiling the deadline term approaches as a node stays
// overdue; it never reaches it.
const UrgencyBound = 3

// Urgency is the deadline term, 0 for a node without a due date. Before the
// date it is 2 / (1 + days left / 7): a week left adds 1, due today 2. Past it
// the term keeps rising, 2 + days late / (days late + 7), so a node a week late
// adds 2.5 and none reaches UrgencyBound. The term falls with every day left
// and stays within [0, UrgencyBound).
func Urgency(fields map[string]any, today time.Time) (float64, error) {
	due := fields["due"]
	if !truthy(due) {
		return 0, nil
	}
	text := []rune(Repr(due))
	if len(text) > 10 {
		text = text[:10]
	}
	day, err := time.Parse(time.DateOnly, string(text))
	if err != nil {
		return 0, fmt.Errorf("due %q is not a date: %w", string(text), err)
	}
	from := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	left := int(math.Round(day.Sub(from).Hours() / 24))
	if left < 0 {
		late := float64(-left)
		return 2 + (UrgencyBound-2)*late/(late+7), nil
	}
	return 2 / (1 + float64(left)/7), nil
}

// Tier is program_dag.tier: the index of the node's class in Classes. No class
// (or an empty one) counts as growth; an unknown class is an error, so a typing
// error never ranks silently as growth.
func Tier(fields map[string]any) (int, error) {
	own, err := classTier(fields["class"])
	if err != nil {
		return 0, err
	}
	if parked, ok := fields["parked"].(bool); ok && parked {
		return ParkedTier, nil
	}
	if floor, ok := severityFloor[fmt.Sprint(fields["severity"])]; ok && floor < own {
		return floor, nil
	}
	return own, nil
}

// ParkedTier ranks a node of a parked repository after every class: it keeps its
// data, the rank and the wave pick skip it (dag_sparse.py, program_dag.tier).
var ParkedTier = len(Classes)

// severityFloor lifts a P0 defect to survival work and a P1 defect to
// continuity work whatever its class says; P2 and P3 leave the class alone.
var severityFloor = map[string]int{"P0": 0, "P1": 1}

// classTier is the index of the class, growth when none is set.
func classTier(value any) (int, error) {
	if !truthy(value) {
		return slices.Index(Classes, "growth"), nil
	}
	if name, ok := value.(string); ok {
		if i := slices.Index(Classes, name); i >= 0 {
			return i, nil
		}
	}
	return 0, fmt.Errorf("class must be one of %s, got %v", strings.Join(Classes, ", "), value)
}

// Round2 rounds to two decimals the way Python's round(x, 2) does: the exact
// binary value, correctly rounded, ties to even.
func Round2(x float64) float64 {
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	if err != nil {
		return x
	}
	return rounded
}

// Repr formats a JSON value as Python's str() does for the scalar types:
// None, True and False, whole numbers as digits, floats as repr (3.0, 1e-05),
// text as itself.
func Repr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case float64:
		return floatRepr(x)
	}
	if n, ok := WholeNumber(v); ok {
		return strconv.FormatInt(n, 10)
	}
	return fmt.Sprint(v)
}

// floatRepr is Python's repr of a float: the shortest text that reads back to
// the same value, scientific below 1e-4 and from 1e16 on, ".0" on whole values.
func floatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	if abs := math.Abs(f); abs != 0 && (abs < 1e-4 || abs >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// number reads a numeric field; an absent field takes the default.
func number(fields map[string]any, name string, fallback float64) (float64, error) {
	value, present := fields[name]
	if !present {
		return fallback, nil
	}
	return toFloat(name, value)
}

func toFloat(name string, value any) (float64, error) {
	switch x := value.(type) {
	case float64:
		return x, nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	}
	if n, ok := WholeNumber(value); ok {
		return float64(n), nil
	}
	return 0, fmt.Errorf("%s must be a number, got %v", name, value)
}

// NamedConsumers is program_dag.named_consumers: the measured consumers
// (owner/repo) plus the planned ones (node ids that name the need), recorded
// apart in the ref lists consumers_measured and consumers_planned.
func NamedConsumers(fields map[string]any) (float64, error) {
	total := 0
	for _, name := range []string{"consumers_measured", "consumers_planned"} {
		n, err := listLen(name, fields[name])
		if err != nil {
			return 0, err
		}
		total += n
	}
	return float64(total), nil
}

// listLen is the length of a ref list in either form: []any as decoded from
// JSON, []string as a loaded graph holds it; an absent field is empty.
func listLen(name string, v any) (int, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case []any:
		return len(x), nil
	case []string:
		return len(x), nil
	}
	return 0, fmt.Errorf("field %s: want a list, got %T", name, v)
}

// truthy is Python's truth value of a JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	if n, ok := WholeNumber(v); ok {
		return n != 0
	}
	return true
}
