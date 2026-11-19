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
	"time"
	"unicode"
)

// Classes are the rank classes a node may declare.
var Classes = []string{"survival", "continuity", "growth"}

// Goals are the goal labels a node may carry.
var Goals = []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}

// Settable are the fields a set event may replace.
// not_before is the first day work on the node may start, a date as due is.
// merged_into names the node a merged node's work went to; the target lists it
// in its absorbed ref list (pertica.AbsorbedList).
var Settable = []string{"next", "issues", "gain", "effort", "title", "severity", "source", "group", "kind",
	"consumers", "recurs", "units", "units_done", "class", "goal", "due", "parked", "rank_input", "merged_into",
	"maturity", "clones", "reuse", "repo", "not_before", "no_deps"}

// ReuseVerdicts are the reuse-survey decisions a reuse field may carry: adopt a
// maintained package, extend one the fleet owns, or review the fit first.
var ReuseVerdicts = []string{"adopt", "extend", "review"}

// MaxCloneHashes bounds the clone group hashes one clones field lists.
const MaxCloneHashes = 200

// MaxNoDepsBytes bounds the reason a node has no dependencies.
const MaxNoDepsBytes = 240

// MaturityLevels name a repository's maturity, lowest first. The planning
// tools derive the level of a repository's container node from forge facts
// (a release, the engine adoption, the default branch's checks); a maturity
// field carries the level as an index into this list and its name.
var MaturityLevels = []string{"seed", "adopted", "prerelease", "released"}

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

// Scored are the fields the plan score reads. A new event may not set them to
// null: the score of every node would fail on the next fold.
var Scored = []string{"gain", "effort", "consumers", "recurs", "units", "units_done", "due"}

// CheckEntry checks the fields a new event brings, before it enters the log.
// It is Check plus what history may hold but a new event may not: null for a
// scored field, and a due or not_before that is not a date. Folding the
// existing log uses Check, so history written before these rules stays valid.
func CheckEntry(add bool, fields map[string]any) error {
	for _, name := range Scored {
		if value, present := fields[name]; present && value == nil {
			return fmt.Errorf("%s may not be null", name)
		}
	}
	for _, name := range dated {
		if value, present := fields[name]; present && value != nil {
			if err := checkDate(name, value); err != nil {
				return err
			}
		}
	}
	return Check(add, fields)
}

// dated are the fields a new event must give as a date.
var dated = []string{"due", "not_before"}

// checkDate accepts text that starts with a date, YYYY-MM-DD, as the score reads
// a due.
func checkDate(name string, value any) error {
	text, ok := value.(string)
	if !ok {
		return fmt.Errorf("%s must be a date YYYY-MM-DD, got %v", name, value)
	}
	day := []rune(text)
	if len(day) > 10 {
		day = day[:10]
	}
	if _, err := time.Parse(time.DateOnly, string(day)); err != nil {
		return fmt.Errorf("%s must be a date YYYY-MM-DD, got %q", name, text)
	}
	return nil
}

// CheckUnits checks units_done against units on a whole node's fields, so a
// set of units_done is held to the units an earlier event set.
func CheckUnits(fields map[string]any) error {
	done, hasDone := WholeNumber(fields["units_done"])
	units, hasUnits := WholeNumber(fields["units"])
	if hasDone && hasUnits && done > units {
		return fmt.Errorf("units_done %d exceeds units %d", done, units)
	}
	return nil
}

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
	for _, check := range []func(map[string]any) error{checkFlags, checkMaturity, checkClones, checkReuse, checkRepo, checkNoDeps} {
		if err := check(fields); err != nil {
			return err
		}
	}
	return checkCounts(fields)
}

// checkNoDeps accepts an optional, non-blank reason on one line, bounded in bytes.
func checkNoDeps(fields map[string]any) error {
	value, present := fields["no_deps"]
	if !present || value == nil {
		return nil
	}
	text, isText := value.(string)
	if !isText || strings.TrimSpace(text) == "" || len(text) > MaxNoDepsBytes ||
		strings.IndexFunc(text, unicode.IsControl) >= 0 || strings.ContainsAny(text, "\u2028\u2029") {
		return fmt.Errorf("no_deps must be a non-blank, single-line string without control characters, at most %d bytes", MaxNoDepsBytes)
	}
	return nil
}

// checkClones refuses a clones value that is not an object with whole, non-negative
// groups and copies, at least one copy per group (a clone group holds two or more
// locations), and, when present, a list of at most MaxCloneHashes hash texts. The
// planning tools write it from the engine's dedupe scan: the clone groups a node's
// work touches and the copies beyond the first one in each group. Other keys of the
// object (the scanned commit, the scanner) are free.
func checkClones(fields map[string]any) error {
	value, ok := fields["clones"]
	if !ok || value == nil {
		return nil
	}
	object, isObject := value.(map[string]any)
	if !isObject {
		return fmt.Errorf("clones must be an object with groups and copies, got %v", value)
	}
	groups, wholeGroups := WholeNumber(object["groups"])
	copies, wholeCopies := WholeNumber(object["copies"])
	if !wholeGroups || !wholeCopies || groups < 0 || copies < groups {
		return fmt.Errorf("clones groups and copies must be whole numbers with copies >= groups >= 0, got %v and %v",
			object["groups"], object["copies"])
	}
	return checkCloneHashes(object["hashes"])
}

// checkReuse refuses a reuse value that is not an object with a verdict of
// ReuseVerdicts and a non-empty candidate, or whose loc_replaced or consumers,
// when present, is not a whole non-negative number. The planning tools write it
// from the fleet's reuse survey: the package a node would adopt and the lines it
// replaces. Other keys (registry, version, licence, the check date) are free.
func checkReuse(fields map[string]any) error {
	value, ok := fields["reuse"]
	if !ok || value == nil {
		return nil
	}
	object, isObject := value.(map[string]any)
	if !isObject {
		return fmt.Errorf("reuse must be an object with verdict and candidate, got %v", value)
	}
	if err := checkReuseNames(object); err != nil {
		return err
	}
	return checkReuseCounts(object)
}

// checkReuseNames refuses a verdict outside ReuseVerdicts and a missing or blank candidate.
func checkReuseNames(object map[string]any) error {
	if verdict, isText := object["verdict"].(string); !isText || !slices.Contains(ReuseVerdicts, verdict) {
		return fmt.Errorf("reuse verdict must be one of %s, got %v", strings.Join(ReuseVerdicts, ", "), object["verdict"])
	}
	if candidate, isText := object["candidate"].(string); !isText || strings.TrimSpace(candidate) == "" {
		return fmt.Errorf("reuse candidate must be a non-empty text, got %v", object["candidate"])
	}
	return nil
}

// checkReuseCounts refuses a loc_replaced or consumers that is present but not a whole
// number >= 0; an absent count is unmeasured, never zero.
func checkReuseCounts(object map[string]any) error {
	for _, key := range []string{"loc_replaced", "consumers"} {
		raw, present := object[key]
		if !present || raw == nil {
			continue
		}
		if n, whole := WholeNumber(raw); !whole || n < 0 {
			return fmt.Errorf("reuse %s must be a whole number >= 0, got %v", key, raw)
		}
	}
	return nil
}

// checkRepo refuses a repo value that is not a string of the form owner/name
// with each side 1 to 100 characters from an allow-list: A-Z, a-z, 0-9, ., _, -.
func checkRepo(fields map[string]any) error {
	value, ok := fields["repo"]
	if !ok || value == nil {
		return nil
	}
	text, isText := value.(string)
	if !isText || !validRepo(text) {
		return fmt.Errorf("repo must be owner/name, got %v", value)
	}
	return nil
}

// validRepo checks if a string is of the form owner/name with each side
// 1 to 100 characters from A-Z, a-z, 0-9, ., _, -.
func validRepo(text string) bool {
	slash := strings.IndexByte(text, '/')
	if slash < 0 || slash != strings.LastIndexByte(text, '/') {
		return false
	}
	return validRepoPart(text[:slash]) && validRepoPart(text[slash+1:])
}

// validRepoPart checks that a part is 1 to 100 characters from the allow-list.
func validRepoPart(part string) bool {
	if len(part) < 1 || len(part) > 100 {
		return false
	}
	for i := 0; i < len(part); i++ {
		if !isRepoChar(part[i]) {
			return false
		}
	}
	return true
}

// isRepoChar reports whether c is an allowed character: A-Z, a-z, 0-9, ., _, -.
func isRepoChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
}

// checkCloneHashes refuses a hashes value that is not a list of texts or that lists
// more than MaxCloneHashes of them; an absent list is fine.
func checkCloneHashes(value any) error {
	if value == nil {
		return nil
	}
	list, isList := value.([]any)
	if !isList || len(list) > MaxCloneHashes {
		return fmt.Errorf("clones hashes must be a list of at most %d texts, got %v", MaxCloneHashes, value)
	}
	for i := range list {
		if text, isText := list[i].(string); !isText || text == "" {
			return fmt.Errorf("clones hashes must be non-empty texts, got %v", list[i])
		}
	}
	return nil
}

// checkMaturity refuses a maturity value that is not an object whose level is
// an index of MaturityLevels and whose name is that level's name.
func checkMaturity(fields map[string]any) error {
	value, ok := fields["maturity"]
	if !ok || value == nil {
		return nil
	}
	object, isObject := value.(map[string]any)
	if !isObject {
		return fmt.Errorf("maturity must be an object with level and name, got %v", value)
	}
	level, whole := WholeNumber(object["level"])
	if !whole || level < 0 || level >= int64(len(MaturityLevels)) {
		return fmt.Errorf("maturity level must be 0 to %d, got %v", len(MaturityLevels)-1, object["level"])
	}
	if name, isText := object["name"].(string); !isText || name != MaturityLevels[level] {
		return fmt.Errorf("maturity name must be %q for level %d, got %v", MaturityLevels[level], level, object["name"])
	}
	return nil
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
	return checkMergedInto(fields)
}

// checkMergedInto refuses a merged_into value that is not one node id: text
// without whitespace, comma or plus, the form the status text carries.
func checkMergedInto(fields map[string]any) error {
	value, ok := fields["merged_into"]
	if !ok || value == nil {
		return nil
	}
	text, isText := value.(string)
	if !isText || text == "" || strings.ContainsAny(text, " \t\n,+") {
		return fmt.Errorf("merged_into must be one node id, got %v", value)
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
	return CheckUnits(fields)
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
