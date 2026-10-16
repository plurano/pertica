// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

// Package plan holds the field rules of the controller's planning graph, the
// rules the reference evaluator (dag_sparse.py) checks where an add or set
// event enters. They are plan rules, not graph rules, so the pertica library
// takes them as configuration: wire Check into pertica.Options.CheckFields and
// Settable into pertica.Options.Settable.
package plan

import (
	"fmt"
	"slices"
	"strings"
)

// Classes are the rank classes a node may declare.
var Classes = []string{"survival", "continuity", "growth"}

// Goals are the goal labels a node may carry.
var Goals = []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}

// Settable are the fields a set event may replace.
var Settable = []string{"next", "issues", "gain", "effort", "title", "severity", "source", "group", "kind",
	"consumers", "recurs", "units", "units_done", "class", "goal", "due", "parked", "rank_input"}

// Required are the fields an added node must carry besides id, state and deps,
// which the library checks itself.
var Required = []string{"group", "kind", "title", "next", "gain", "effort"}

// scale is the closed range a cost value must lie in.
type scale struct {
	name     string
	min, max int64
}

// scales are the ranges the plan score documents.
var scales = []scale{{"gain", 1, 5}, {"effort", 1, 5}, {"recurs", 0, 2}}

// counts are the fields that hold a whole number of 0 or more.
var counts = []string{"consumers", "units", "units_done"}

// Check validates the fields an event brings: add is true for the fields of an
// added node, false for the fields a set event replaces. A field that is
// absent or JSON null is not checked, as in the reference.
func Check(add bool, fields map[string]any) error {
	if add {
		var missing []string
		for _, key := range Required {
			if _, ok := fields[key]; !ok {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("missing fields %s", strings.Join(missing, ", "))
		}
	}
	if err := checkLabel(fields, "class", Classes); err != nil {
		return err
	}
	if err := checkLabel(fields, "goal", Goals); err != nil {
		return err
	}
	if err := checkScales(fields); err != nil {
		return err
	}
	if err := checkFlags(fields); err != nil {
		return err
	}
	return checkCounts(fields)
}

// checkFlags refuses a parked or rank_input value that is not true or false.
func checkFlags(fields map[string]any) error {
	for _, key := range []string{"parked", "rank_input"} {
		if value, ok := fields[key]; ok {
			if _, isBool := value.(bool); !isBool {
				return fmt.Errorf("%s must be true or false, got %v", key, value)
			}
		}
	}
	return nil
}

func checkLabel(fields map[string]any, name string, allowed []string) error {
	value, present := fields[name]
	if !present || value == nil {
		return nil
	}
	if text, ok := value.(string); ok && slices.Contains(allowed, text) {
		return nil
	}
	return fmt.Errorf("%s must be one of %s, got %v", name, strings.Join(allowed, ", "), value)
}

func checkScales(fields map[string]any) error {
	for _, s := range scales {
		value, present := fields[s.name]
		if !present || value == nil {
			continue
		}
		if n, ok := WholeNumber(value); !ok || n < s.min || n > s.max {
			return fmt.Errorf("%s must be a whole number from %d to %d, got %v", s.name, s.min, s.max, value)
		}
	}
	return nil
}

// checkCounts refuses negative counts and units_done above units: progress
// recorded only as notes left the graph looking inert while work landed.
func checkCounts(fields map[string]any) error {
	for _, name := range counts {
		value, present := fields[name]
		if !present || value == nil {
			continue
		}
		if n, ok := WholeNumber(value); !ok || n < 0 {
			return fmt.Errorf("%s must be a whole number of 0 or more, got %v", name, value)
		}
	}
	done, hasDone := WholeNumber(fields["units_done"])
	units, hasUnits := WholeNumber(fields["units"])
	if hasDone && hasUnits && done > units {
		return fmt.Errorf("units_done %d exceeds units %d", done, units)
	}
	return nil
}

// WholeNumber returns v as an integer when it is one: int, int64 (the form
// pertica decodes whole JSON numbers to) or int32. Floats and booleans are not.
func WholeNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	}
	return 0, false
}
