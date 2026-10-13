// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"errors"
	"maps"
	"reflect"
	"testing"

	"github.com/plurano/pertica/plan"
)

// planOptions wires the plan rules of the reference evaluator (package plan)
// into the library, as the planning command does.
func planOptions() Options {
	return Options{
		Settable:    plan.Settable,
		CheckFields: func(kind EventKind, fields map[string]any) error { return plan.Check(kind == EventAdd, fields) },
	}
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
