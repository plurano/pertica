// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestParseEventKinds(t *testing.T) {
	cases := map[string]Event{
		`{"k":"state","node":"A","state":"done","ev":"merged","ts":"2026-10-13T10:00:00"}`: {Kind: EventState, Node: "A", State: StateDone, Evidence: "merged", Meta: map[string]string{"ts": "2026-10-13T10:00:00"}},
		`{"k":"need+","node":"A","need":"decision:x","text":"pick"}`:                       {Kind: EventNeedOpen, Node: "A", Need: "decision:x", Text: "pick"},
		`{"k":"need-","need":"decision:x","ev":"answered"}`:                                {Kind: EventNeedClose, Need: "decision:x", Evidence: "answered"},
		`{"k":"edge","node":"A","add":["B"],"drop":["C"]}`:                                 {Kind: EventEdge, Node: "A", AddDeps: []string{"B"}, DropDeps: []string{"C"}},
		`{"k":"set","node":"A","fields":{"gain":3,"due":"2026-11-01","w":[1.5,{"n":2}]}}`:  {Kind: EventSet, Node: "A", Fields: map[string]any{"gain": int64(3), "due": "2026-11-01", "w": []any{1.5, map[string]any{"n": int64(2)}}}},
		`{"k":"note","node":"A","text":"done half"}`:                                       {Kind: EventNote, Node: "A", Text: "done half"},
		`{"k":"ref","node":"A","answers":["x-1"],"drop":{"reports":["r-1"]},"by":"s"}`:     {Kind: EventRef, Node: "A", AddRefs: map[string][]string{"answers": {"x-1"}}, DropRefs: map[string][]string{"reports": {"r-1"}}, Meta: map[string]string{"by": "s"}},
	}
	for line, want := range cases {
		got, err := ParseEvent([]byte(line))
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s:\n got %+v\nwant %+v", line, got, want)
		}
	}
}

func TestParseEventAdd(t *testing.T) {
	ev, err := ParseEvent([]byte(`{"k":"add","node":{"id":"N","state":"idea","deps":["A"],"title":"t","gain":2,"answers":["x"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Node{ID: "N", State: StateIdea, Deps: []string{"A"}, Fields: map[string]any{"title": "t", "gain": int64(2), "answers": []any{"x"}}}
	if ev.Kind != EventAdd || !reflect.DeepEqual(*ev.New, want) {
		t.Fatalf("got %+v", ev.New)
	}
}

func TestParseEventRefuses(t *testing.T) {
	for _, line := range []string{
		``,
		`[]`,
		`null`,
		`{"node":"A"}`,
		`{"k":"rename","node":"A"}`,
		`{"k":"state","node":"A","state":"done","colour":"red"}`,
		`{"k":"state","node":"A","state":"done"} {"k":"note"}`,
		`{"k":"state","node":7}`,
		`{"k":"set","node":"A","fields":[1]}`,
		`{"k":"ref","node":"A","answers":"x"}`,
		`{"k":"need-","need":"decision:x","node":"A"}`,
		`{"k":"state","node":"A","ts":5}`,
	} {
		if _, err := ParseEvent([]byte(line)); !errors.Is(err, ErrInvalidEvent) {
			t.Errorf("%q: got %v, want ErrInvalidEvent", line, err)
		}
	}
}

func TestNodeJSONRoundTrip(t *testing.T) {
	in := `{"deps":["A"],"evidence":"t","gain":3,"id":"B","needs":{"decision:x":"pick"},` +
		`"needs_closed":[{"need":"operator:y","text":"","ev":"done"}],"next":"","state":"in progress","w":0.5}`
	var n Node
	if err := json.Unmarshal([]byte(in), &n); err != nil {
		t.Fatal(err)
	}
	if n.ID != "B" || n.State != StateInProgress || n.Fields["gain"] != int64(3) || n.Fields["w"] != 0.5 {
		t.Fatalf("decoded %+v", n)
	}
	out, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != in {
		t.Fatalf("round trip:\n got %s\nwant %s", out, in)
	}
}

func TestNodeJSONEdges(t *testing.T) {
	bare, err := json.Marshal(Node{ID: "A", State: StateIdea})
	if err != nil || string(bare) != `{"deps":[],"id":"A","state":"idea"}` {
		t.Fatalf("bare node %s, %v", bare, err)
	}
	if _, err := json.Marshal(Node{ID: "A", Fields: map[string]any{"id": "B"}}); !errors.Is(err, ErrInvalidNode) {
		t.Fatalf("reserved field marshalled: %v", err)
	}
	var n Node
	if err := json.Unmarshal([]byte(`{"id":5}`), &n); !errors.Is(err, ErrInvalidNode) {
		t.Fatalf("id as number: %v", err)
	}
}

func TestSnapshotJSON(t *testing.T) {
	g := referenceGraph(t, Options{})
	mustStep(t, g, `{"k":"state","node":"A","state":"done"}`, `{"k":"need+","node":"E","need":"decision:x"}`)
	data, err := json.Marshal(g.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"A":"done+","B":"ready","C":"blocked:B","D":"ready","E":"waiting:decision:x"}`
	if string(data) != want {
		t.Fatalf("snapshot %s, want %s", data, want)
	}
	var back map[string]Status
	if err := json.Unmarshal(data, &back); err != nil || !sameSnapshot(back, g.Snapshot()) {
		t.Fatalf("snapshot round trip: %v", err)
	}
}

func TestParseStatus(t *testing.T) {
	for _, text := range []string{"ready", "ready+", "done+", "active", "active ahead:A,B", "blocked:A",
		"waiting:decision:x,operator:y", "waiting:external:z+"} {
		st, err := ParseStatus(text)
		if err != nil || st.String() != text {
			t.Errorf("%q: parsed %q, %v", text, st, err)
		}
	}
	for _, text := range []string{"", "bogus", "done", "blocked", "blocked:", "active:A", "ready:A",
		"active ahead", "blocked:A,,B", "waiting:x+y"} {
		if _, err := ParseStatus(text); !errors.Is(err, ErrInvalidSnapshot) {
			t.Errorf("%q: got %v, want ErrInvalidSnapshot", text, err)
		}
	}
	if _, err := (Status{Kind: Kind(9)}).MarshalText(); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatalf("unknown kind marshalled: %v", err)
	}
	if Kind(9).String() != "kind(9)" {
		t.Fatalf("unknown kind name %q", Kind(9).String())
	}
}

func TestNormalizeNumbersBound(t *testing.T) {
	nest := func(depth int) any {
		var v any = []any{json.Number("1")}
		for range depth {
			v = []any{v}
		}
		return v
	}
	if _, err := normalizeNumbers(nest(maxValueNodes + 1)); err == nil {
		t.Fatal("a value with more than maxValueNodes containers was accepted")
	}
	if _, err := normalizeNumbers(nest(maxValueNodes - 2)); err != nil {
		t.Fatalf("a value within the bound was refused: %v", err)
	}
}
