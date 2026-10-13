// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"
)

// planSettable and planCheck reproduce the plan rules of the reference
// evaluator (dag_sparse.py SETTABLE, check_event for add, check_scales). They
// live in the tests: the library takes them as caller configuration.
var planSettable = []string{"next", "issues", "gain", "effort", "title", "severity", "source", "group", "kind",
	"consumers", "recurs", "units", "units_done", "class", "goal", "due"}

var planScales = map[string][2]int64{"gain": {1, 5}, "effort": {1, 5}, "recurs": {0, 2}}

func planOptions() Options {
	return Options{Settable: planSettable, CheckFields: planCheck}
}

func planCheck(kind EventKind, fields map[string]any) error {
	if kind == EventAdd {
		for _, key := range []string{"group", "kind", "title", "next", "gain", "effort"} {
			if _, ok := fields[key]; !ok {
				return fmt.Errorf("missing field %s", key)
			}
		}
	}
	for name, scale := range planScales {
		if v, present := fields[name]; present {
			if i, ok := asInt(v); !ok || i < scale[0] || i > scale[1] {
				return fmt.Errorf("%s must be a whole number from %d to %d, got %v", name, scale[0], scale[1], v)
			}
		}
	}
	return checkCounts(fields)
}

func checkCounts(fields map[string]any) error {
	for _, name := range []string{"consumers", "units", "units_done"} {
		if v, present := fields[name]; present {
			if i, ok := asInt(v); !ok || i < 0 {
				return fmt.Errorf("%s must be a whole number of 0 or more, got %v", name, v)
			}
		}
	}
	done, hasDone := asInt(fields["units_done"])
	units, hasUnits := asInt(fields["units"])
	if hasDone && hasUnits && done > units {
		return fmt.Errorf("units_done %d exceeds units %d", done, units)
	}
	return nil
}

func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	}
	return 0, false
}

// mk builds a reference test node: idea state, plan fields filled in.
func mk(id string, deps ...string) Node {
	return Node{ID: id, State: StateIdea, Deps: deps, Fields: map[string]any{
		"group": "g", "kind": "implementation", "title": id, "next": "", "gain": int64(3), "effort": int64(2),
	}}
}

// referenceGraph is the five-node graph of the reference self-test.
func referenceGraph(t *testing.T, opts Options) *Graph {
	t.Helper()
	g, err := New([]Node{mk("A"), mk("B", "A"), mk("C", "B"), mk("D", "A"), mk("E")}, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g
}

// step parses events in their JSON form and applies them as one batch.
func step(g *Graph, lines ...string) (Result, error) {
	events := make([]Event, 0, len(lines))
	for _, line := range lines {
		ev, err := ParseEvent([]byte(line))
		if err != nil {
			return Result{}, err
		}
		events = append(events, ev)
	}
	return g.Step(events...)
}

func mustStep(t *testing.T, g *Graph, lines ...string) Result {
	t.Helper()
	res, err := step(g, lines...)
	if err != nil {
		t.Fatalf("step %v: %v", lines, err)
	}
	return res
}

// statusText returns the reference text form of one node's status.
func statusText(t *testing.T, g *Graph, id string) string {
	t.Helper()
	st, ok := g.Status(id)
	if !ok {
		t.Fatalf("no status for %s", id)
	}
	return st.String()
}

// sameSnapshot reports whether two snapshots hold equal statuses for the same IDs.
func sameSnapshot(a, b map[string]Status) bool {
	return maps.EqualFunc(a, b, Status.Equal)
}

// expectRefused checks that a batch is refused with want and leaves the graph unchanged.
func expectRefused(t *testing.T, g *Graph, want error, what string, lines ...string) {
	t.Helper()
	nodes, snap := g.Nodes(), g.Snapshot()
	_, err := step(g, lines...)
	if err == nil {
		t.Fatalf("%s was accepted", what)
	}
	if !errors.Is(err, want) {
		t.Fatalf("%s: got %v, want %v", what, err, want)
	}
	if !reflect.DeepEqual(nodes, g.Nodes()) || !sameSnapshot(snap, g.Snapshot()) {
		t.Fatalf("%s: refused batch changed the graph", what)
	}
}

func changedIDs(res Result) []string {
	ids := make([]string, 0, len(res.Changes))
	for _, c := range res.Changes {
		ids = append(ids, c.ID)
	}
	return ids
}
