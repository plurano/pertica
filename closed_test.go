// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"errors"
	"slices"
	"testing"
)

func checkClosedStatus(t *testing.T, st Status, ok bool) {
	t.Helper()
	if !ok || st.Kind != Closed || st.Finished || st.String() != "closed" {
		t.Fatalf("status %+v (ok=%v), want closed, not finished", st, ok)
	}
}

func checkFrontier(t *testing.T, front []string, excludes, includes string) {
	t.Helper()
	if slices.Contains(front, excludes) || !slices.Contains(front, includes) {
		t.Fatalf("frontier %v must not contain %s and must contain %s", front, excludes, includes)
	}
}

func TestStateDroppedStatusAndDependant(t *testing.T) {
	g, err := New([]Node{mk("A"), mk("B", "A"), mk("C", "B"), mk("D")}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := statusText(t, g, "B"); got != "blocked:A" {
		t.Fatalf("B status = %s, want blocked:A", got)
	}

	mustStep(t, g, `{"k":"state","node":"A","state":"dropped"}`)
	stA, okA := g.Status("A")
	checkClosedStatus(t, stA, okA)

	if got := statusText(t, g, "B"); got != "ready" {
		t.Fatalf("B unblocked status = %s, want ready", got)
	}
	front, err := g.Frontier(nil)
	if err != nil {
		t.Fatal(err)
	}
	checkFrontier(t, front, "A", "B")
}

func TestStateSupersededStatusAndDependant(t *testing.T) {
	g, err := New([]Node{mk("A"), mk("B", "A"), mk("C", "B"), mk("D")}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	mustStep(t, g, `{"k":"state","node":"A","state":"dropped"}`,
		`{"k":"state","node":"B","state":"superseded","successor":"D"}`)

	stB, okB := g.Status("B")
	checkClosedStatus(t, stB, okB)

	nodeB, _ := g.Node("B")
	if nodeB.Successor != "D" {
		t.Fatalf("B successor = %q, want D", nodeB.Successor)
	}
	if got := statusText(t, g, "C"); got != "ready" {
		t.Fatalf("C unblocked status = %s, want ready", got)
	}
	front, err := g.Frontier(nil)
	if err != nil {
		t.Fatal(err)
	}
	checkFrontier(t, front, "B", "C")
}

func TestSupersededSuccessorValidation(t *testing.T) {
	g, err := New([]Node{mk("A"), mk("B"), mk("C")}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	expectRefused(t, g, ErrInvalidEvent, "superseded without successor",
		`{"k":"state","node":"A","state":"superseded"}`)
	expectRefused(t, g, ErrUnknownNode, "superseded with unknown successor",
		`{"k":"state","node":"A","state":"superseded","successor":"unknown"}`)
	expectRefused(t, g, ErrInvalidEvent, "successor on idea",
		`{"k":"state","node":"A","state":"idea","successor":"B"}`)
	expectRefused(t, g, ErrInvalidEvent, "successor on done",
		`{"k":"state","node":"A","state":"done","successor":"B"}`)
	expectRefused(t, g, ErrInvalidEvent, "successor on dropped",
		`{"k":"state","node":"A","state":"dropped","successor":"B"}`)
}

func TestSupersededSuccessorCycles(t *testing.T) {
	g, err := New([]Node{mk("A"), mk("B"), mk("C")}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	expectRefused(t, g, ErrCycle, "self successor cycle",
		`{"k":"state","node":"A","state":"superseded","successor":"A"}`)

	mustStep(t, g, `{"k":"state","node":"A","state":"superseded","successor":"B"}`)
	expectRefused(t, g, ErrCycle, "mutual successor cycle",
		`{"k":"state","node":"B","state":"superseded","successor":"A"}`)

	mustStep(t, g, `{"k":"state","node":"B","state":"superseded","successor":"C"}`)
	expectRefused(t, g, ErrCycle, "3-hop successor cycle",
		`{"k":"state","node":"C","state":"superseded","successor":"A"}`)
}

func TestNewWithClosingStates(t *testing.T) {
	valid := []Node{
		{ID: "A", State: StateDropped},
		{ID: "B", State: StateSuperseded, Successor: "C"},
		mk("C"),
	}
	g, err := New(valid, Options{})
	if err != nil {
		t.Fatalf("valid closing nodes: %v", err)
	}
	if st, _ := g.Status("A"); st.Kind != Closed {
		t.Fatalf("A kind = %v, want Closed", st.Kind)
	}
	if st, _ := g.Status("B"); st.Kind != Closed {
		t.Fatalf("B kind = %v, want Closed", st.Kind)
	}

	cases := []struct {
		name  string
		nodes []Node
		want  error
	}{
		{"superseded without successor", []Node{{ID: "A", State: StateSuperseded}}, ErrInvalidNode},
		{"idea with successor", []Node{{ID: "A", State: StateIdea, Successor: "B"}, mk("B")}, ErrInvalidNode},
		{"unknown successor", []Node{{ID: "A", State: StateSuperseded, Successor: "Z"}}, ErrUnknownNode},
		{"self successor cycle", []Node{{ID: "A", State: StateSuperseded, Successor: "A"}}, ErrCycle},
		{"mutual successor cycle", []Node{
			{ID: "A", State: StateSuperseded, Successor: "B"},
			{ID: "B", State: StateSuperseded, Successor: "A"},
		}, ErrCycle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.nodes, Options{}); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestClosedNodesReopen(t *testing.T) {
	g, err := New([]Node{mk("A"), mk("B", "A")}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	mustStep(t, g, `{"k":"state","node":"A","state":"dropped"}`)
	if got := statusText(t, g, "B"); got != "ready" {
		t.Fatalf("B unblocked status = %s", got)
	}
	mustStep(t, g, `{"k":"state","node":"A","state":"idea"}`)
	if got := statusText(t, g, "A"); got != "ready" {
		t.Fatalf("A reopened status = %s", got)
	}
	if got := statusText(t, g, "B"); got != "blocked:A" {
		t.Fatalf("B re-blocked status = %s", got)
	}
}
