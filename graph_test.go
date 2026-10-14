// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestNewRefuses(t *testing.T) {
	cyclic := []Node{{ID: "A", State: StateIdea, Deps: []string{"B"}}, {ID: "B", State: StateIdea, Deps: []string{"A"}}}
	tooMany := Node{ID: "X", State: StateIdea, Deps: make([]string, MaxDeps+1)}
	cases := []struct {
		name  string
		nodes []Node
		want  error
	}{
		{"duplicate id", []Node{mk("A"), mk("A")}, ErrInvalidNode},
		{"empty id", []Node{mk("")}, ErrInvalidNode},
		{"id with comma", []Node{mk("A,B")}, ErrInvalidNode},
		{"id with plus", []Node{mk("A+")}, ErrInvalidNode},
		{"id with space", []Node{mk("A B")}, ErrInvalidNode},
		{"id over the limit", []Node{mk(strings.Repeat("a", MaxIDBytes+1))}, ErrInvalidNode},
		{"bad state", []Node{{ID: "A", State: "finished"}}, ErrInvalidNode},
		{"unknown dependency", []Node{mk("A", "Z")}, ErrUnknownNode},
		{"self dependency", []Node{mk("A", "A")}, ErrCycle},
		{"duplicate dependency", []Node{mk("A"), mk("B", "A", "A")}, ErrInvalidNode},
		{"cycle", cyclic, ErrCycle},
		{"reserved field", []Node{{ID: "A", State: StateIdea, Fields: map[string]any{"deps": "x"}}}, ErrInvalidNode},
		{"need of unknown kind", []Node{{ID: "A", State: StateIdea, Needs: map[string]string{"maybe:x": ""}}}, ErrInvalidNode},
		{"need with comma", []Node{{ID: "A", State: StateIdea, Needs: map[string]string{"decision:x,y": ""}}}, ErrInvalidNode},
		{"need kind without name", []Node{{ID: "A", State: StateIdea, Needs: map[string]string{"decision:": ""}}}, ErrInvalidNode},
		{"ref list not strings", []Node{{ID: "A", State: StateIdea, Fields: map[string]any{"answers": []any{1}}}}, ErrInvalidNode},
		{"ref list with a blank id", []Node{{ID: "A", State: StateIdea, Fields: map[string]any{"answers": []any{" "}}}}, ErrInvalidNode},
		{"too many dependencies", []Node{tooMany}, ErrInvalidNode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.nodes, Options{}); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestNewBoundaries(t *testing.T) {
	g, err := New(nil, Options{})
	if err != nil || g.Len() != 0 {
		t.Fatalf("empty graph: %v, len %d", err, g.Len())
	}
	res, err := g.Step()
	if err != nil || res.Evaluated != 0 || res.Total != 0 || len(res.Changes) != 0 {
		t.Fatalf("empty step: %+v, %v", res, err)
	}
}

func TestNewAtTheLimits(t *testing.T) {
	deps := make([]string, 0, MaxDeps)
	nodes := make([]Node, 0, MaxDeps+1)
	for i := range MaxDeps {
		id := fmt.Sprintf("D%d", i)
		deps = append(deps, id)
		nodes = append(nodes, Node{ID: id, State: StateDone})
	}
	nodes = append(nodes, Node{ID: "X", State: StateIdea, Deps: deps}, mk(strings.Repeat("a", MaxIDBytes)))
	g, err := New(nodes, Options{})
	if err != nil {
		t.Fatalf("node with exactly MaxDeps dependencies: %v", err)
	}
	if got := statusText(t, g, "X"); got != "ready" {
		t.Fatalf("X = %s, want ready", got)
	}
}

// TestNewKeepsEmptyRefList accepts a node with an empty ref list, a shape the
// reference evaluator left behind in real graphs, and keeps it on output; a
// ref event may still not bring an empty list.
func TestNewKeepsEmptyRefList(t *testing.T) {
	for _, empty := range []any{[]any{}, []string{}, []string(nil)} {
		g, err := New([]Node{{ID: "A", State: StateIdea, Fields: map[string]any{"answers": empty}}}, Options{})
		if err != nil {
			t.Fatalf("%#v: %v", empty, err)
		}
		list, ok := g.Nodes()[0].Fields["answers"].([]string)
		if !ok || list == nil || len(list) != 0 {
			t.Fatalf("%#v kept as %#v", empty, g.Nodes()[0].Fields["answers"])
		}
		expectRefused(t, g, ErrInvalidEvent, "ref with an empty list", `{"k":"ref","node":"A","answers":[]}`)
		mustStep(t, g, `{"k":"ref","node":"A","answers":["x-1"]}`)
		mustStep(t, g, `{"k":"ref","node":"A","drop":{"answers":["x-1"]}}`)
		if _, kept := g.Nodes()[0].Fields["answers"]; kept {
			t.Fatal("a list a drop emptied must be removed, as in the reference")
		}
	}
}

func TestNewRefListFromJSONShape(t *testing.T) {
	g, err := New([]Node{{ID: "A", State: StateIdea, Fields: map[string]any{"answers": []any{"b", "a", "b"}}}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	list, ok := g.Nodes()[0].Fields["answers"].([]string)
	if !ok || !slices.Equal(list, []string{"a", "b"}) {
		t.Fatalf("ref list from []any must become a sorted set of strings: %#v", g.Nodes()[0].Fields["answers"])
	}
}

func TestStatusKinds(t *testing.T) {
	nodes := []Node{
		{ID: "done", State: StateDone},
		{ID: "partial", State: StateDonePartial},
		{ID: "open", State: StateIdea},
		{ID: "ready", State: StatePlanned, Deps: []string{"done", "partial"}},
		{ID: "blocked", State: StateIdea, Deps: []string{"open", "done"}},
		{ID: "waiting", State: StateIdea, Needs: map[string]string{"operator:b": "", "decision:a": ""}},
		{ID: "active", State: StateInProgress},
		{ID: "ahead", State: StateInProgress, Deps: []string{"open"}},
		{ID: "partwait", State: StateDonePartial, Needs: map[string]string{"external:x": ""}},
	}
	g, err := New(nodes, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"done": "done+", "partial": "active partial+", "open": "ready", "ready": "ready", "blocked": "blocked:open",
		"waiting": "waiting:decision:a,operator:b", "active": "active", "ahead": "active ahead:open",
		"partwait": "waiting:external:x+",
	}
	for id, text := range want {
		if got := statusText(t, g, id); got != text {
			t.Errorf("%s = %q, want %q", id, got, text)
		}
	}
}

func TestStepAtomic(t *testing.T) {
	g := referenceGraph(t, planOptions())
	expectRefused(t, g, ErrUnknownNode, "batch with a bad last event",
		`{"k":"state","node":"A","state":"done"}`,
		`{"k":"add","node":{"id":"N1","group":"g","kind":"k","state":"idea","title":"t","next":"","deps":["A"],"gain":2,"effort":2}}`,
		`{"k":"need+","node":"B","need":"decision:x"}`,
		`{"k":"edge","node":"N1","add":["B"]}`,
		`{"k":"state","node":"ZZ","state":"done"}`)
	if _, ok := g.Status("N1"); ok {
		t.Fatal("node of a refused batch kept its status")
	}
	// The graph still works after a rollback: the same batch without the bad event lands.
	mustStep(t, g, `{"k":"state","node":"A","state":"done"}`, `{"k":"need+","node":"B","need":"decision:x"}`)
	if got := statusText(t, g, "B"); got != "waiting:decision:x" {
		t.Fatalf("B = %q after rollback and retry", got)
	}
}

func TestStepEventLimit(t *testing.T) {
	g := referenceGraph(t, Options{})
	toggle := func(n int) []Event {
		events := make([]Event, n)
		for i := range events {
			events[i] = Event{Kind: EventState, Node: "A", State: []State{StateDone, StateIdea}[i%2]}
		}
		return events
	}
	if _, err := g.Step(toggle(MaxEventsPerStep + 1)...); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("MaxEventsPerStep+1 events: got %v", err)
	}
	res, err := g.Step(toggle(MaxEventsPerStep)...)
	if err != nil || res.Evaluated != 1 || len(res.Changes) != 0 {
		t.Fatalf("MaxEventsPerStep events ending where they began: %+v, %v", res, err)
	}
}

func TestEventRefusals(t *testing.T) {
	cases := []struct {
		name  string
		want  error
		event string
	}{
		{"add of an existing node", ErrInvalidNode, `{"k":"add","node":{"id":"A","group":"g","kind":"k","state":"idea","title":"t","next":"","deps":[],"gain":2,"effort":2}}`},
		{"add with an unknown dependency", ErrUnknownNode, `{"k":"add","node":{"id":"N","group":"g","kind":"k","state":"idea","title":"t","next":"","deps":["Z"],"gain":2,"effort":2}}`},
		{"add missing a plan field", ErrInvalidEvent, `{"k":"add","node":{"id":"N","state":"idea","deps":[]}}`},
		{"edge to an unknown node", ErrUnknownNode, `{"k":"edge","node":"A","add":["Z"]}`},
		{"edge to itself", ErrCycle, `{"k":"edge","node":"A","add":["A"]}`},
		{"set of a reserved field", ErrInvalidEvent, `{"k":"set","node":"A","fields":{"state":"done"}}`},
		{"set of a ref list", ErrInvalidEvent, `{"k":"set","node":"A","fields":{"answers":["x"]}}`},
		{"set of a field outside Settable", ErrInvalidEvent, `{"k":"set","node":"A","fields":{"colour":"red"}}`},
		{"note with empty text", ErrInvalidEvent, `{"k":"note","node":"A","text":"  "}`},
		{"need- of an unknown kind", ErrInvalidEvent, `{"k":"need-","need":"maybe:x"}`},
		{"ref with a blank id", ErrInvalidEvent, `{"k":"ref","node":"A","answers":[" "]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectRefused(t, referenceGraph(t, planOptions()), tc.want, tc.name, tc.event)
		})
	}
	g := referenceGraph(t, planOptions())
	if _, err := g.Step(Event{Kind: "rename", Node: "A"}); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("unknown kind: %v", err)
	}
	if _, err := g.Step(Event{Kind: EventAdd}); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("add without a node: %v", err)
	}
}

func TestNoteAppends(t *testing.T) {
	g := referenceGraph(t, Options{})
	mustStep(t, g, `{"k":"note","node":"A","text":"first"}`, `{"k":"note","node":"A","text":"second"}`)
	if got := g.Nodes()[0].Fields[NoteField]; got != "first | second" {
		t.Fatalf("next = %q, want %q", got, "first | second")
	}
	mustStep(t, g, `{"k":"set","node":"B","fields":{"next":7}}`)
	expectRefused(t, g, ErrInvalidEvent, "note on a field that is not text", `{"k":"note","node":"B","text":"x"}`)
	h, err := New([]Node{{ID: "A", State: StateIdea}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	mustStep(t, h, `{"k":"note","node":"A","text":"only"}`)
	if got := h.Nodes()[0].Fields[NoteField]; got != "only" {
		t.Fatalf("note on a node without next = %q", got)
	}
}

func TestNeedCloseOnEveryHolder(t *testing.T) {
	g := referenceGraph(t, Options{})
	mustStep(t, g, `{"k":"need+","node":"A","need":"decision:x","text":"pick A"}`,
		`{"k":"need+","node":"E","need":"decision:x","text":"pick E"}`)
	res := mustStep(t, g, `{"k":"need-","need":"decision:x","ev":"answered"}`)
	if !slices.Equal(changedIDs(res), []string{"A", "E"}) {
		t.Fatalf("moves %v, want [A E]", changedIDs(res))
	}
	closed := g.Nodes()[4].NeedsClosed
	if len(closed) != 1 || closed[0] != (ClosedNeed{Need: "decision:x", Text: "pick E", Evidence: "answered"}) {
		t.Fatalf("E closed needs %+v", closed)
	}
	res = mustStep(t, g, `{"k":"need-","need":"decision:x"}`)
	if res.Evaluated != 0 || len(res.Changes) != 0 {
		t.Fatalf("closing a need nobody carries: %+v", res)
	}
}

func TestEdgeDrop(t *testing.T) {
	g := referenceGraph(t, Options{})
	res := mustStep(t, g, `{"k":"edge","node":"C","drop":["B"]}`)
	if statusText(t, g, "C") != "ready" || !slices.Equal(changedIDs(res), []string{"C"}) {
		t.Fatalf("C = %q, moves %v", statusText(t, g, "C"), changedIDs(res))
	}
	mustStep(t, g, `{"k":"edge","node":"C","drop":["E"],"add":["A","A"]}`)
	if deps := g.Nodes()[2].Deps; !slices.Equal(deps, []string{"A"}) {
		t.Fatalf("C deps %v, want [A]", deps)
	}
}

func TestResumeRefuses(t *testing.T) {
	nodes := []Node{mk("A"), mk("B", "A")}
	cases := map[string]map[string]Status{
		"missing status":  {"A": {Kind: Ready}},
		"unknown node":    {"A": {Kind: Ready}, "Z": {Kind: Ready}},
		"done unfinished": {"A": {Kind: Done}, "B": {Kind: Ready}},
		"blocked no list": {"A": {Kind: Ready}, "B": {Kind: Blocked}},
	}
	for name, snap := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Resume(nodes, snap, Options{}); !errors.Is(err, ErrInvalidSnapshot) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// TestSkipVerifyTrustsSnapshot documents the trade-off of SkipVerify: a wrong
// snapshot status outside the change is not caught.
func TestSkipVerifyTrustsSnapshot(t *testing.T) {
	g, err := Resume([]Node{mk("A"), mk("E")}, map[string]Status{"A": {Kind: Done, Finished: true}, "E": {Kind: Ready}},
		Options{SkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	res := mustStep(t, g, `{"k":"note","node":"E","text":"x"}`)
	if res.Evaluated != 1 || statusText(t, g, "A") != "done+" {
		t.Fatalf("unverified step: %+v, A %q", res, statusText(t, g, "A"))
	}
}
