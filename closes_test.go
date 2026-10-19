// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func cascadeGraph(t *testing.T, opts Options) *Graph {
	t.Helper()
	nodes := []Node{mk("A"), mk("R"), mk("F1"), mk("F2"), mk("F3"), mk("D", "F1")}
	nodes[1].Fields[ClosesList] = []string{"F3", "F1", "F2", "F1"}
	for i, repo := range []string{"example/x", "example/x", "example/y", "example/y", "example/z", "example/z"} {
		nodes[i].Fields["repo"] = repo
	}
	g, err := New(nodes, opts)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestClosesReachCascade(t *testing.T) {
	g := cascadeGraph(t, Options{})
	if got := g.Reach()["R"]; !slices.Equal(got, []string{"D", "F1", "F2", "F3"}) {
		t.Fatalf("R reaches %v, want [D F1 F2 F3] across repositories", got)
	}
	front, err := g.Frontier(nil)
	if err != nil || len(front) == 0 || front[0] != "R" {
		t.Fatalf("frontier %v, %v: R must outrank otherwise equal A", front, err)
	}
	// The second route to D must count once, and its own closes are transitive.
	mustStep(t, g, `{"k":"ref","node":"F2","closes":["D"]}`,
		`{"k":"ref","node":"D","closes":["A"]}`)
	if got := g.Reach()["R"]; !slices.Equal(got, []string{"A", "D", "F1", "F2", "F3"}) {
		t.Fatalf("transitive, deduplicated reach %v", got)
	}
}

func TestClosesStatusCascade(t *testing.T) {
	for _, skip := range []bool{false, true} {
		g := cascadeGraph(t, Options{SkipVerify: skip})
		before, nodes := g.Snapshot(), g.Nodes()
		mustStep(t, g, `{"k":"state","node":"R","state":"done"}`)
		for _, id := range []string{"F1", "F2", "F3"} {
			st, _ := g.Status(id)
			if st.Kind != Done || !st.Finished || !slices.Equal(st.ClosedBy, []string{"R"}) {
				t.Fatalf("%s status %+v, want finished, closed by R", id, st)
			}
		}
		front, err := g.Frontier(nil)
		if err != nil || !slices.Equal(front, []string{"A", "D"}) {
			t.Fatalf("closed followers must leave frontier and unblock D: %v, %v", front, err)
		}
		mustStep(t, g, `{"k":"state","node":"R","state":"idea"}`)
		if !sameSnapshot(before, g.Snapshot()) || !reflect.DeepEqual(nodes, g.Nodes()) {
			t.Fatal("reopening R must restore statuses without changing followers")
		}
	}
}

func TestClosesOnlyDeclaredDone(t *testing.T) {
	g := cascadeGraph(t, Options{})
	for _, state := range []string{"idea", "planned", "in progress", "done-partial"} {
		if _, err := g.Step(Event{Kind: EventState, Node: "R", State: State(state)}); err != nil {
			t.Fatal(err)
		}
		if st, _ := g.Status("F1"); st.Kind != Ready || st.Finished || len(st.ClosedBy) != 0 {
			t.Fatalf("R %s closed F1: %+v", state, st)
		}
	}
	mustStep(t, g, `{"k":"state","node":"F1","state":"done"}`)
	if got := g.Reach()["R"]; !slices.Equal(got, []string{"F2", "F3"}) {
		t.Fatalf("done F1 must not count or pass through to D: %v", got)
	}
	mustStep(t, g, `{"k":"state","node":"R","state":"done"}`)
	if st, _ := g.Status("F1"); st.String() != "done+" || len(st.ClosedBy) != 0 {
		t.Fatalf("independently done F1: %+v", st)
	}
	mustStep(t, g, `{"k":"state","node":"R","state":"idea"}`)
	if got := statusText(t, g, "F1"); got != "done+" {
		t.Fatalf("independently done F1 reopened: %s", got)
	}
}

func TestClosesCycleAndDependency(t *testing.T) {
	g, err := New([]Node{mk("A", "B"), mk("B"), mk("C")}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	mustStep(t, g, `{"k":"ref","node":"A","closes":["B"]}`,
		`{"k":"ref","node":"B","closes":["A","C"]}`)
	for _, id := range []string{"A", "B"} {
		got := g.Reach()[id]
		if len(got) != 2 || slices.Contains(got, id) {
			t.Fatalf("cycle reach %s = %v, want the other two nodes once", id, got)
		}
	}
	mustStep(t, g, `{"k":"state","node":"A","state":"done"}`)
	if st, _ := g.Status("B"); !slices.Equal(st.ClosedBy, []string{"A"}) {
		t.Fatalf("B not closed by A: %+v", st)
	}
	if st, _ := g.Status("C"); st.Kind != Ready {
		t.Fatalf("derived done B must not close C: %+v", st)
	}
	mustStep(t, g, `{"k":"state","node":"A","state":"idea"}`)
	if got := statusText(t, g, "A"); got != "blocked:B" {
		t.Fatalf("cycle sustained closure after reopening: %s", got)
	}
	if st, _ := g.Status("B"); st.Finished {
		t.Fatalf("B stayed closed: %+v", st)
	}
}

func TestClosesEmptyAndMultipleClosers(t *testing.T) {
	g := cascadeGraph(t, Options{})
	before := g.Snapshot()
	if len(g.Reach()["A"]) != 0 {
		t.Fatal("absent closes must have empty reach")
	}
	empty := mk("Empty")
	empty.Fields[ClosesList] = []string{}
	if _, err := New([]Node{empty}, Options{}); err != nil {
		t.Fatal(err)
	}
	mustStep(t, g, `{"k":"ref","node":"A","closes":["F1","F1"]}`,
		`{"k":"state","node":"R","state":"done"}`, `{"k":"state","node":"A","state":"done"}`)
	if st, _ := g.Status("F1"); !slices.Equal(st.ClosedBy, []string{"A", "R"}) {
		t.Fatalf("F1 must name both closers once, sorted: %+v", st)
	}
	mustStep(t, g, `{"k":"ref","node":"A","drop":{"closes":["F1"]}}`)
	if st, _ := g.Status("F1"); !slices.Equal(st.ClosedBy, []string{"R"}) {
		t.Fatalf("dropping a done closer must update provenance: %+v", st)
	}
	mustStep(t, g, `{"k":"state","node":"R","state":"idea"}`,
		`{"k":"state","node":"A","state":"idea"}`)
	if !sameSnapshot(before, g.Snapshot()) {
		t.Fatal("all closures removed must restore original statuses")
	}
}

func TestClosesSnapshotRoundTrip(t *testing.T) {
	g := cascadeGraph(t, Options{})
	mustStep(t, g, `{"k":"state","node":"R","state":"done"}`)
	snap := g.Snapshot()
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]Status
	if err := json.Unmarshal(data, &back); err != nil || !sameSnapshot(snap, back) {
		t.Fatalf("snapshot round trip: %s, %v", data, err)
	}
	resumed, err := Resume(g.Nodes(), back, Options{})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := resumed.Status("F1")
	st.ClosedBy[0], snap["F1"].ClosedBy[0], back["F1"].ClosedBy[0] = "bad", "bad", "bad"
	if st, _ := resumed.Status("F1"); !slices.Equal(st.ClosedBy, []string{"R"}) {
		t.Fatalf("caller mutated stored closure: %+v", st)
	}
	if st, _ := g.Status("F1"); !slices.Equal(st.ClosedBy, []string{"R"}) {
		t.Fatalf("snapshot mutated original closure: %+v", st)
	}
	mustStep(t, resumed, `{"k":"state","node":"R","state":"idea"}`)
	if st, _ := resumed.Status("F1"); st.Finished {
		t.Fatalf("resumed F1 stayed closed: %+v", st)
	}
}

func TestClosesRefUpdatesAndRollback(t *testing.T) {
	g := cascadeGraph(t, Options{})
	expectRefused(t, g, ErrUnknownNode, "failed batch with a closer state change",
		`{"k":"state","node":"R","state":"done"}`, `{"k":"ref","node":"R","closes":["missing"]}`)
	mustStep(t, g, `{"k":"state","node":"F1","state":"done-partial"}`,
		`{"k":"need+","node":"F1","need":"external:x"}`,
		`{"k":"state","node":"R","state":"done"}`,
		`{"k":"ref","node":"R","closes":["A"]}`)
	if st, _ := g.Status("F1"); st.Kind != Done || st.Partial || len(st.Open) != 0 {
		t.Fatalf("closure must supersede partial remainder and needs: %+v", st)
	}
	if st, _ := g.Status("A"); !slices.Equal(st.ClosedBy, []string{"R"}) {
		t.Fatalf("adding a follower to a done closer: %+v", st)
	}
	mustStep(t, g, `{"k":"ref","node":"R","drop":{"closes":["F1"]}}`)
	if got := statusText(t, g, "F1"); got != "waiting:external:x+" {
		t.Fatalf("dropping a closure must restore partial state and needs: %s", got)
	}
}

func TestClosesResultIsolation(t *testing.T) {
	g := cascadeGraph(t, Options{})
	res := mustStep(t, g, `{"k":"state","node":"R","state":"done"}`)
	for _, change := range res.Changes {
		if len(change.To.ClosedBy) > 0 {
			change.To.ClosedBy[0] = "bad"
		}
	}
	if st, _ := g.Status("F1"); !slices.Equal(st.ClosedBy, []string{"R"}) {
		t.Fatalf("step result mutated stored closure: %+v", st)
	}
}

func TestClosesStatusValidation(t *testing.T) {
	for _, text := range []string{"done closed by:R2,R10+", "done closed by:repo/R:1+",
		"waiting:external:x closed by:R"} {
		st, err := ParseStatus(text)
		if err != nil || st.String() != text {
			t.Fatalf("closure round trip %q: %+v, %v", text, st, err)
		}
	}
	for _, text := range []string{"done closed by:+", "done closed by:R", "ready closed by:R+",
		"done closed by:R,R+", "done closed by:R10,R2+", "done closed by:bad id+"} {
		if _, err := ParseStatus(text); !errors.Is(err, ErrInvalidSnapshot) {
			t.Errorf("invalid closure %q: %v", text, err)
		}
	}
	st := Status{Kind: Done, Finished: true, ClosedBy: make([]string, MaxNodes+1)}
	if _, err := st.MarshalText(); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatalf("over-limit closers: %v", err)
	}
	if (Status{Kind: Done, Finished: true}).Equal(Status{Kind: Done, Finished: true, ClosedBy: []string{"R"}}) {
		t.Fatal("closure provenance must participate in equality")
	}
}
