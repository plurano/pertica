// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The tests in this file port the self-test of the reference evaluator
// (dag_sparse.py selftest): transitions, needs, edges, the 12 refusals, refs
// in seven lists with drop, 200 random events with sparse equal to full, and a
// corrupted snapshot that is caught.

func TestReferenceTransitions(t *testing.T) {
	g := referenceGraph(t, planOptions())
	if got := statusText(t, g, "A"); got != "ready" {
		t.Fatalf("A = %q, want ready", got)
	}
	if got := statusText(t, g, "B"); got != "blocked:A" {
		t.Fatalf("B = %q, want blocked:A", got)
	}
	res := mustStep(t, g, `{"k":"state","node":"A","state":"done","ev":"t"}`)
	if statusText(t, g, "B") != "ready" || statusText(t, g, "C") != "blocked:B" {
		t.Fatalf("after A done: B %q, C %q", statusText(t, g, "B"), statusText(t, g, "C"))
	}
	if got := changedIDs(res); !slices.Equal(got, []string{"A", "B", "D"}) {
		t.Fatalf("moves %v, want [A B D]", got)
	}
	if res.Evaluated >= res.Total {
		t.Fatalf("sparse pass evaluated %d of %d nodes", res.Evaluated, res.Total)
	}
	referenceNeedsAndEdges(t, g)
}

// referenceNeedsAndEdges continues the reference sequence after A is done.
func referenceNeedsAndEdges(t *testing.T, g *Graph) {
	t.Helper()
	mustStep(t, g, `{"k":"need+","node":"B","need":"decision:x","text":"pick"}`)
	if got := statusText(t, g, "B"); got != "waiting:decision:x" {
		t.Fatalf("B = %q, want waiting:decision:x", got)
	}
	res := mustStep(t, g, `{"k":"need-","need":"decision:x","ev":"answered"}`)
	if statusText(t, g, "B") != "ready" || !slices.Equal(changedIDs(res), []string{"B"}) {
		t.Fatalf("after need-: B %q, moves %v", statusText(t, g, "B"), changedIDs(res))
	}
	mustStep(t, g, `{"k":"state","node":"E","state":"in progress"}`, `{"k":"edge","node":"E","add":["C"]}`)
	if got := statusText(t, g, "E"); got != "active ahead:C" {
		t.Fatalf("E = %q, want active ahead:C", got)
	}
}

// referenceRefusals are the 12 refusals of the reference self-test, in its order.
var referenceRefusals = []struct {
	what  string
	want  error
	event string
}{
	{"event for an unknown node", ErrUnknownNode, `{"k":"state","node":"ZZ","state":"done"}`},
	{"edge that closes a cycle", ErrCycle, `{"k":"edge","node":"A","add":["C"]}`},
	{"unknown state", ErrInvalidEvent, `{"k":"state","node":"A","state":"finished"}`},
	{"units_done above units", ErrInvalidEvent, `{"k":"set","node":"E","fields":{"units":3,"units_done":4}}`},
	{"need with an unknown kind", ErrInvalidEvent, `{"k":"need+","node":"A","need":"maybe:x"}`},
	{"recurrence outside its scale", ErrInvalidEvent, `{"k":"set","node":"A","fields":{"recurs":3}}`},
	{"gain outside its scale", ErrInvalidEvent, `{"k":"add","node":{"id":"Z1","group":"g","kind":"implementation","state":"idea","title":"z","next":"","deps":[],"gain":9,"effort":2}}`},
	{"negative consumer count", ErrInvalidEvent, `{"k":"set","node":"A","fields":{"consumers":-1}}`},
	{"ref drop with an unknown list", ErrInvalidEvent, `{"k":"ref","node":"A","drop":{"files":["x"]}}`},
	{"ref with no answers", ErrInvalidEvent, `{"k":"ref","node":"A","answers":[]}`},
	{"ref with an unknown list", ErrInvalidEvent, `{"k":"ref","node":"A","files":["x"]}`},
	{"ref for an unknown node", ErrUnknownNode, `{"k":"ref","node":"ZZ","answers":["x-1"]}`},
}

func TestReferenceRefusals(t *testing.T) {
	if len(referenceRefusals) != 12 {
		t.Fatalf("%d refusal cases, the reference has 12", len(referenceRefusals))
	}
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"state","node":"A","state":"done","ev":"t"}`)
	for _, tc := range referenceRefusals {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, tc.want, tc.what, tc.event)
		})
	}
	// The accepted neighbour of the units refusal: units_done at or below units.
	mustStep(t, g, `{"k":"set","node":"E","fields":{"units":3,"units_done":2}}`)
}

// TestReferenceNoDepsAddAndSet: a reason given on add is kept on the node and a set event replaces it.
func TestReferenceNoDepsAddAndSet(t *testing.T) {
	g, err := New(nil, planOptions())
	if err != nil {
		t.Fatal(err)
	}
	mustStep(t, g, `{"k":"add","node":{"id":"A","state":"idea","deps":[],"group":"g","kind":"k","title":"a","next":"","gain":3,"effort":2,"no_deps":"first step of its goal"}}`)
	if got := g.Nodes()[0].Fields["no_deps"]; got != "first step of its goal" {
		t.Fatalf("no_deps after add = %v", got)
	}
	before := g.Snapshot()
	for _, reason := range []string{"independent research", strings.Repeat("a", 240), strings.Repeat("é", 120)} {
		mustStep(t, g, fmt.Sprintf(`{"k":"set","node":"A","fields":{"no_deps":%q}}`, reason))
		if got := g.Nodes()[0].Fields["no_deps"]; got != reason {
			t.Fatalf("no_deps after set = %v, want %q", got, reason)
		}
	}
	mustStep(t, g, `{"k":"set","node":"A","fields":{"no_deps":null}}`)
	if got, present := g.Nodes()[0].Fields["no_deps"]; !present || got != nil {
		t.Fatalf("no_deps null after set = %v, present %v", got, present)
	}
	if len(g.Nodes()[0].Deps) != 0 || !sameSnapshot(before, g.Snapshot()) {
		t.Fatal("setting no_deps changed dependencies or status")
	}
}

// TestReferenceNoDepsRefusals: an invalid reason on add or set is an invalid event and leaves the graph unchanged.
func TestReferenceNoDepsRefusals(t *testing.T) {
	cases := map[string]string{
		"blank":      `"   "`,
		"multi-line": `"first step\nnext line"`,
		"control":    `"reason\u0000"`,
		"non-string": `42`,
		"241 bytes":  fmt.Sprintf("%q", strings.Repeat("a", 241)),
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			for _, event := range []string{
				fmt.Sprintf(`{"k":"set","node":"A","fields":{"no_deps":%s}}`, value),
				fmt.Sprintf(`{"k":"add","node":{"id":"Z","state":"idea","deps":[],"group":"g","kind":"k","title":"z","next":"","gain":3,"effort":2,"no_deps":%s}}`, value),
			} {
				g := referenceGraph(t, planOptions())
				nodes, snapshot := g.Nodes(), g.Snapshot()
				_, err := step(g, event)
				if !errors.Is(err, ErrInvalidEvent) || !strings.Contains(err.Error(), "no_deps") {
					t.Fatalf("got %v, want ErrInvalidEvent naming no_deps", err)
				}
				if !reflect.DeepEqual(nodes, g.Nodes()) || !sameSnapshot(snapshot, g.Snapshot()) {
					t.Fatal("refused no_deps event changed the graph")
				}
			}
		})
	}
}

// TestReferenceNoDepsAbsentLog: a log without the field folds the same with and without the plan profile.
func TestReferenceNoDepsAbsentLog(t *testing.T) {
	g, plain := referenceGraph(t, planOptions()), referenceGraph(t, Options{})
	log := []string{
		`{"k":"state","node":"A","state":"done","ev":"t"}`,
		`{"k":"set","node":"E","fields":{"next":"research"}}`,
		`{"k":"add","node":{"id":"Z","state":"idea","deps":[],"group":"g","kind":"k","title":"z","next":"","gain":3,"effort":2}}`,
	}
	mustStep(t, g, log...)
	mustStep(t, plain, log...)
	if !reflect.DeepEqual(g.Nodes(), plain.Nodes()) || !sameSnapshot(g.Snapshot(), plain.Snapshot()) {
		t.Fatal("plan profile changed the fold of a log without no_deps")
	}
	for _, node := range g.Nodes() {
		if _, present := node.Fields["no_deps"]; present {
			t.Fatalf("no_deps invented for %s", node.ID)
		}
	}
}

func TestReferenceRefs(t *testing.T) {
	g := referenceGraph(t, planOptions())
	refs := func(list string) any { return g.Nodes()[0].Fields[list] }
	mustStep(t, g, `{"k":"ref","node":"A","answers":["x-2","x-1"],"by":"t"}`, `{"k":"ref","node":"A","answers":["x-1"]}`)
	if got := refs("answers"); !reflect.DeepEqual(got, []string{"x-1", "x-2"}) {
		t.Fatalf("answers %v: ref must keep a sorted set", got)
	}
	mustStep(t, g, `{"k":"ref","node":"A","reports":["r-1"],"research":["rr-x.md"]}`)
	if !reflect.DeepEqual(refs("reports"), []string{"r-1"}) || !reflect.DeepEqual(refs("answers"), []string{"x-1", "x-2"}) {
		t.Fatalf("ref lists must stay separate: reports %v answers %v", refs("reports"), refs("answers"))
	}
	mustStep(t, g, `{"k":"ref","node":"A","drop":{"answers":["x-1"],"reports":["r-1"]}}`)
	if !reflect.DeepEqual(refs("answers"), []string{"x-2"}) || refs("reports") != nil {
		t.Fatalf("ref drop must remove ids and empty lists: answers %v reports %v", refs("answers"), refs("reports"))
	}
	mustStep(t, g, `{"k":"ref","node":"A","forge":["o/r#2","o/r#1"]}`, `{"k":"ref","node":"A","drop":{"forge":["o/r#2"]}}`)
	if got := refs("forge"); !reflect.DeepEqual(got, []string{"o/r#1"}) {
		t.Fatalf("forge %v: a sorted set that a drop shrinks", got)
	}
	mustStep(t, g, `{"k":"ref","node":"A","tasks":["task:0123456789ab"]}`)
	if got := refs("tasks"); !reflect.DeepEqual(got, []string{"task:0123456789ab"}) {
		t.Fatalf("tasks %v: task refs are a list of their own", got)
	}
}

// randomEvent draws one event the way the reference self-test does: a state,
// a need opened or closed, or a new node depending on up to two existing ones.
func randomEvent(rng *rand.Rand, g *Graph, step int) Event {
	nodes := g.Nodes()
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	slices.Sort(ids)
	pick := ids[rng.IntN(len(ids))]
	need := "operator:" + string("abc"[rng.IntN(3)])
	switch rng.IntN(4) {
	case 0:
		states := []State{StateDone, StateDonePartial, StateIdea, StateInProgress, StatePlanned}
		return Event{Kind: EventState, Node: pick, State: states[rng.IntN(len(states))]}
	case 1:
		return Event{Kind: EventNeedOpen, Node: pick, Need: need}
	case 2:
		return Event{Kind: EventNeedClose, Need: need}
	}
	perm := rng.Perm(len(ids))
	deps := []string{ids[perm[0]]}
	if len(ids) > 1 {
		deps = append(deps, ids[perm[1]])
	}
	n := mk(fmt.Sprintf("N%d", step), deps...)
	n.Fields["gain"] = int64(2)
	return Event{Kind: EventAdd, New: &n}
}

// TestRandomEventsSparseEqualsFull applies 200 random events and checks after
// each that the sparse result equals a full recompute three ways: the graph's
// own verified step, an unverified twin that only runs the sparse pass, and a
// graph built fresh from the nodes.
func TestRandomEventsSparseEqualsFull(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"state","node":"A","state":"done","ev":"t"}`, `{"k":"edge","node":"E","add":["C"]}`)
	twinOpts := planOptions()
	twinOpts.SkipVerify = true
	twin, err := Resume(g.Nodes(), g.Snapshot(), twinOpts)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	rng := rand.New(rand.NewPCG(7, 7))
	equal, evaluated, total := 0, 0, 0
	for i := range 200 {
		ev := randomEvent(rng, g, i)
		res, err := g.Step(ev)
		if err != nil {
			t.Fatalf("event %d %+v: %v", i, ev, err)
		}
		if _, err := twin.Step(ev); err != nil {
			t.Fatalf("twin event %d: %v", i, err)
		}
		full, err := New(g.Nodes(), planOptions())
		if err != nil {
			t.Fatalf("full rebuild after event %d: %v", i, err)
		}
		if !sameSnapshot(full.Snapshot(), g.Snapshot()) || !sameSnapshot(full.Snapshot(), twin.Snapshot()) {
			t.Fatalf("event %d: sparse result differs from full recompute", i)
		}
		equal++
		evaluated, total = evaluated+res.Evaluated, total+res.Total
	}
	if equal != 200 {
		t.Fatalf("%d of 200 steps equal", equal)
	}
	if evaluated >= total {
		t.Fatalf("sparse passes evaluated %d of %d node visits: not sparse", evaluated, total)
	}
	t.Logf("200 of 200 random events: sparse == full; evaluated %d of %d node visits", evaluated, total)
}

// TestCorruptedSnapshotCaught plants a wrong status in a persisted snapshot:
// the next verified step must refuse instead of trusting it.
func TestCorruptedSnapshotCaught(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"state","node":"A","state":"done","ev":"t"}`)
	snap := g.Snapshot()
	victim := slices.Sorted(func(yield func(string) bool) {
		for id := range snap {
			if !yield(id) {
				return
			}
		}
	})[0]
	if snap[victim].Kind != Ready {
		snap[victim] = Status{Kind: Ready}
	} else {
		snap[victim] = Status{Kind: Done, Finished: true}
	}
	resumed, err := Resume(g.Nodes(), snap, planOptions())
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	expectRefused(t, resumed, ErrMismatch, "corrupted snapshot", `{"k":"set","node":"E","fields":{"next":"x"}}`)
}

// TestSameSnapshotSeesDifference proves the equality check the random test
// relies on can fail.
func TestSameSnapshotSeesDifference(t *testing.T) {
	a := map[string]Status{"A": {Kind: Ready}}
	if sameSnapshot(a, map[string]Status{"A": {Kind: Ready, Finished: true}}) {
		t.Fatal("snapshots with different finished bits compared equal")
	}
	if sameSnapshot(a, map[string]Status{"B": {Kind: Ready}}) {
		t.Fatal("snapshots over different IDs compared equal")
	}
	if !sameSnapshot(a, map[string]Status{"A": {Kind: Ready}}) {
		t.Fatal("equal snapshots compared different")
	}
}

// TestHelpsRefusals plants one refused helps link per rule: the helping node
// must exist, differ from the node and not be one of its dependencies.
func TestHelpsRefusals(t *testing.T) {
	g := referenceGraph(t, planOptions())
	for _, tc := range []struct {
		what  string
		want  error
		event string
	}{
		{"helps from an unknown node", ErrUnknownNode, `{"k":"ref","node":"C","helps":["ZZ"]}`},
		{"helps from the node itself", ErrInvalidEvent, `{"k":"ref","node":"A","helps":["A"]}`},
		{"helps from a dependency", ErrInvalidEvent, `{"k":"ref","node":"B","helps":["A"]}`},
		{"one bad id among good ones", ErrInvalidEvent, `{"k":"ref","node":"B","helps":["E","A"]}`},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, tc.want, tc.what, tc.event)
		})
	}
}

// TestAbsorbedRefusals plants one refused absorbed id per rule: the merged
// node must exist and differ from the node that takes its work; a valid id
// lands as a sorted set.
func TestAbsorbedRefusals(t *testing.T) {
	g := referenceGraph(t, planOptions())
	for _, tc := range []struct {
		what  string
		want  error
		event string
	}{
		{"absorbed unknown node", ErrUnknownNode, `{"k":"ref","node":"C","absorbed":["ZZ"]}`},
		{"absorbed the node itself", ErrInvalidEvent, `{"k":"ref","node":"A","absorbed":["A"]}`},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, tc.want, tc.what, tc.event)
		})
	}
	mustStep(t, g, `{"k":"ref","node":"C","absorbed":["E","D"]}`)
	if got := g.Nodes()[2].Fields[AbsorbedList]; !reflect.DeepEqual(got, []string{"D", "E"}) {
		t.Fatalf("C absorbed %v: want the sorted set [D E]", got)
	}
}

// TestClosesRefusals plants one refused closes id per rule: the closed
// node must exist and differ from the node that closes it.
func TestClosesRefusals(t *testing.T) {
	g := referenceGraph(t, planOptions())
	for _, tc := range []struct {
		what  string
		want  error
		event string
	}{
		{"closes unknown node", ErrUnknownNode, `{"k":"ref","node":"A","closes":["ZZ"]}`},
		{"closes the node itself", ErrInvalidEvent, `{"k":"ref","node":"A","closes":["A"]}`},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, tc.want, tc.what, tc.event)
		})
	}
}

// TestClosesLeavesStatusAndAllowsDeps applies valid closes refs, checks that
// status is unchanged, that drops are applied without checks, and that closes
// may name a dependency.
func TestClosesLeavesStatusAndAllowsDeps(t *testing.T) {
	g := referenceGraph(t, planOptions())
	before := g.Snapshot()
	res := mustStep(t, g, `{"k":"ref","node":"A","closes":["C","B"]}`)
	if !sameSnapshot(before, g.Snapshot()) || len(res.Changes) != 0 {
		t.Fatalf("closes changed a status: %v", res.Changes)
	}
	if got := g.Nodes()[0].Fields[ClosesList]; !reflect.DeepEqual(got, []string{"B", "C"}) {
		t.Fatalf("A closes %v: want the sorted set [B C]", got)
	}
	mustStep(t, g, `{"k":"ref","node":"A","drop":{"closes":["B"]}}`)
	mustStep(t, g, `{"k":"ref","node":"A","drop":{"closes":["ZZ"]}}`)
	if got := g.Nodes()[0].Fields[ClosesList]; !reflect.DeepEqual(got, []string{"C"}) {
		t.Fatalf("A closes after drops %v: want [C]", got)
	}
	mustStep(t, g, `{"k":"ref","node":"A","drop":{"closes":["C"]}}`)
	if _, ok := g.Nodes()[0].Fields[ClosesList]; ok {
		t.Fatalf("a dropped closes list must leave the node")
	}
	mustStep(t, g, `{"k":"edge","node":"A","add":["E"]}`)
	expectRefused(t, g, ErrInvalidEvent, "helps from a dependency", `{"k":"ref","node":"A","helps":["E"]}`)
	mustStep(t, g, `{"k":"ref","node":"A","closes":["E"]}`, `{"k":"ref","node":"B","closes":["A"]}`)
	if got := g.Nodes()[0].Fields[ClosesList]; !reflect.DeepEqual(got, []string{"E"}) {
		t.Fatalf("A closes with dep %v: want [E]", got)
	}
	if got := g.Nodes()[1].Fields[ClosesList]; !reflect.DeepEqual(got, []string{"A"}) {
		t.Fatalf("B closes with dep %v: want [A]", got)
	}
}

// TestHelpsLeavesStatus applies valid helps links and checks that no status
// moves: a helps link never holds a node back.
func TestHelpsLeavesStatus(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"state","node":"A","state":"in progress"}`, `{"k":"need+","node":"E","need":"decision:x"}`)
	before := g.Snapshot()
	res := mustStep(t, g, `{"k":"ref","node":"A","helps":["E"]}`, `{"k":"ref","node":"C","helps":["D","E"]}`,
		`{"k":"ref","node":"E","helps":["C"]}`)
	if !sameSnapshot(before, g.Snapshot()) {
		t.Fatalf("helps links changed a status: %v, was %v", g.Snapshot(), before)
	}
	if len(res.Changes) != 0 {
		t.Fatalf("helps links reported status changes %v", res.Changes)
	}
	if got := g.Nodes()[2].Fields[HelpsList]; !reflect.DeepEqual(got, []string{"D", "E"}) {
		t.Fatalf("C helps %v: want the sorted set [D E]", got)
	}
	mustStep(t, g, `{"k":"ref","node":"C","drop":{"helps":["D","E"]}}`)
	if _, ok := g.Nodes()[2].Fields[HelpsList]; ok {
		t.Fatalf("a dropped helps list must leave the node")
	}
}

// TestConsumerListRefusals plants one refused value per rule of the two
// consumer lists: a planned consumer is another existing node, a measured
// consumer an owner/repo name.
func TestConsumerListRefusals(t *testing.T) {
	g := referenceGraph(t, planOptions())
	for _, tc := range []struct {
		what  string
		want  error
		event string
	}{
		{"planned consumer that is no node", ErrUnknownNode, `{"k":"ref","node":"A","consumers_planned":["ZZ"]}`},
		{"planned consumer that is the node itself", ErrInvalidEvent, `{"k":"ref","node":"A","consumers_planned":["A"]}`},
		{"measured consumer without owner", ErrInvalidEvent, `{"k":"ref","node":"A","consumers_measured":["k8s"]}`},
		{"measured consumer with a path", ErrInvalidEvent, `{"k":"ref","node":"A","consumers_measured":["lusoris/k8s/tools"]}`},
		{"measured consumer as an issue ref", ErrInvalidEvent, `{"k":"ref","node":"A","consumers_measured":["lusoris/k8s#12"]}`},
		{"measured consumer as a URL", ErrInvalidEvent, `{"k":"ref","node":"A","consumers_measured":["https://github.com/lusoris/k8s"]}`},
		{"measured consumer with a dot repository", ErrInvalidEvent, `{"k":"ref","node":"A","consumers_measured":["lusoris/.."]}`},
		{"one bad repository among good ones", ErrInvalidEvent, `{"k":"ref","node":"A","consumers_measured":["lusoris/k8s","bad name/x"]}`},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, tc.want, tc.what, tc.event)
		})
	}
}

// TestConsumerListsLeaveStatus applies valid consumer lists and checks that no
// status moves. A planned consumer may be a dependent or a dependency.
func TestConsumerListsLeaveStatus(t *testing.T) {
	g := referenceGraph(t, planOptions())
	before := g.Snapshot()
	res := mustStep(t, g, `{"k":"ref","node":"A","consumers_planned":["B","D","E"]}`,
		`{"k":"ref","node":"B","consumers_planned":["A"]}`,
		`{"k":"ref","node":"A","consumers_measured":["lusoris/k8s","plurano/.github","cordanaLLM/praetor"]}`)
	if !sameSnapshot(before, g.Snapshot()) || len(res.Changes) != 0 {
		t.Fatalf("consumer lists changed a status: %v", res.Changes)
	}
	a := g.Nodes()[0].Fields
	if !reflect.DeepEqual(a[ConsumersPlannedList], []string{"B", "D", "E"}) ||
		!reflect.DeepEqual(a[ConsumersMeasuredList], []string{"cordanaLLM/praetor", "lusoris/k8s", "plurano/.github"}) {
		t.Fatalf("consumer lists %v %v: want sorted sets", a[ConsumersPlannedList], a[ConsumersMeasuredList])
	}
}

// TestChecksListRefusals plants one refused value per rule of the checks list:
// only a rule node takes it, and each value is kind:name with a known kind.
func TestChecksListRefusals(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"set","node":"E","fields":{"kind":"rule"}}`)
	for _, tc := range []struct {
		what  string
		event string
	}{
		{"checks on a node that is no rule", `{"k":"ref","node":"A","checks":["gi:dag-acyclic"]}`},
		{"unknown kind", `{"k":"ref","node":"E","checks":["lint:dag-acyclic"]}`},
		{"no kind", `{"k":"ref","node":"E","checks":["dag-acyclic"]}`},
		{"kind without a name", `{"k":"ref","node":"E","checks":["gi:"]}`},
		{"kind in capitals", `{"k":"ref","node":"E","checks":["GI:dag-acyclic"]}`},
		{"name with white space", `{"k":"ref","node":"E","checks":["hook:run gate"]}`},
		{"one bad value among good ones", `{"k":"ref","node":"E","checks":["audit:HISS-01","nope:x"]}`},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, ErrInvalidEvent, tc.what, tc.event)
		})
	}
}

// TestChecksListCIRefusals plants refused ci checks: four non-empty slash parts.
func TestChecksListCIRefusals(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"set","node":"E","fields":{"kind":"rule"}}`)
	for _, tc := range []struct {
		what  string
		event string
	}{
		{"three parts", `{"k":"ref","node":"E","checks":["ci:cordanaLLM/praetor/verify"]}`},
		{"five parts", `{"k":"ref","node":"E","checks":["ci:cordanaLLM/praetor/ci.yml/verify/sub"]}`},
		{"leading slash", `{"k":"ref","node":"E","checks":["ci:/cordanaLLM/praetor/ci.yml/verify"]}`},
		{"trailing slash", `{"k":"ref","node":"E","checks":["ci:cordanaLLM/praetor/ci.yml/verify/"]}`},
		{"empty middle part", `{"k":"ref","node":"E","checks":["ci:cordanaLLM//ci.yml/verify"]}`},
		{"invalid character", `{"k":"ref","node":"E","checks":["ci:cordanaLLM/praetor/ci.yml/verify#1"]}`},
		{"over max length", fmt.Sprintf(`{"k":"ref","node":"E","checks":["ci:a/b/c/%s"]}`, strings.Repeat("x", 256))},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, ErrInvalidEvent, tc.what, tc.event)
		})
	}
}

// TestChecksListScriptRefusals plants refused script checks: allow-list only.
func TestChecksListScriptRefusals(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"set","node":"E","fields":{"kind":"rule"}}`)
	for _, tc := range []struct {
		what  string
		event string
	}{
		{"without hash", `{"k":"ref","node":"E","checks":["script:tools/run.sh"]}`},
		{"second hash", `{"k":"ref","node":"E","checks":["script:tools/run.sh#text#more"]}`},
		{"empty path", `{"k":"ref","node":"E","checks":["script:#text"]}`},
		{"empty text", `{"k":"ref","node":"E","checks":["script:tools/run.sh#"]}`},
		{"leading space", `{"k":"ref","node":"E","checks":["script:tools/run.sh# text"]}`},
		{"trailing space", `{"k":"ref","node":"E","checks":["script:tools/run.sh#text "]}`},
		{"doubled space", `{"k":"ref","node":"E","checks":["script:tools/run.sh#text  more"]}`},
		{"quotes", `{"k":"ref","node":"E","checks":["script:tools/run.sh#\"text\""]}`},
		{"dollar", `{"k":"ref","node":"E","checks":["script:tools/run.sh#text $foo"]}`},
		{"backtick", "{\"k\":\"ref\",\"node\":\"E\",\"checks\":[\"script:tools/run.sh#text `cmd`\"]}"},
		{"newline", "{\"k\":\"ref\",\"node\":\"E\",\"checks\":[\"script:tools/run.sh#text\\nmore\"]}"},
		{"space in path", `{"k":"ref","node":"E","checks":["script:tools/ run.sh#text"]}`},
		{"over max length", fmt.Sprintf(`{"k":"ref","node":"E","checks":["script:a#%s"]}`, strings.Repeat("x", 256))},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectRefused(t, g, ErrInvalidEvent, tc.what, tc.event)
		})
	}
}

// TestChecksListFolds applies a checks list to a rule node: every known kind is
// taken, the list is a sorted set, no status moves, and a drop removes it.
func TestChecksListFolds(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"set","node":"E","fields":{"kind":"rule"}}`)
	before := g.Snapshot()
	res := mustStep(t, g,
		`{"k":"ref","node":"E","checks":["wf:graph-integrity","audit:HISS-01","lesson:L-12","ci:cordanaLLM/praetor/ci.yml/verify"]}`,
		`{"k":"ref","node":"E","checks":["gi:dag-acyclic","hook:verify_gate.py","unit:pertica-sync.service","verify:row-3","wf:graph-integrity","ci:lusoris/k8s/ci.yml/pre-commit","script:tools/lanes/agy-run.sh#is not in the agy model list"]}`)
	if !sameSnapshot(before, g.Snapshot()) || len(res.Changes) != 0 {
		t.Fatalf("a checks list changed a status: %v", res.Changes)
	}
	want := []string{
		"audit:HISS-01",
		"ci:cordanaLLM/praetor/ci.yml/verify",
		"ci:lusoris/k8s/ci.yml/pre-commit",
		"gi:dag-acyclic",
		"hook:verify_gate.py",
		"lesson:L-12",
		"script:tools/lanes/agy-run.sh#is not in the agy model list",
		"unit:pertica-sync.service",
		"verify:row-3",
		"wf:graph-integrity",
	}
	if got := g.Nodes()[4].Fields[ChecksList]; !reflect.DeepEqual(got, want) {
		t.Fatalf("E checks %v: want the sorted set %v", got, want)
	}
	mustStep(t, g, `{"k":"ref","node":"E","drop":{"checks":["audit:HISS-01","ci:cordanaLLM/praetor/ci.yml/verify"]}}`)
	want = slices.DeleteFunc(want, func(s string) bool { return s == "audit:HISS-01" || s == "ci:cordanaLLM/praetor/ci.yml/verify" })
	if got := g.Nodes()[4].Fields[ChecksList]; !reflect.DeepEqual(got, want) {
		t.Fatalf("E checks after a drop %v", got)
	}
}

// TestChecksListBoundaries tests max-length values and punctuation allow-lists.
func TestChecksListBoundaries(t *testing.T) {
	g := referenceGraph(t, planOptions())
	mustStep(t, g, `{"k":"set","node":"E","fields":{"kind":"rule"}}`)
	ciName := "ci:a/b/c/" + strings.Repeat("x", 256-len("ci:a/b/c/"))
	scriptName := "script:a#" + strings.Repeat("x", 256-len("script:a#"))
	mustStep(t, g, fmt.Sprintf(`{"k":"ref","node":"E","checks":[%q,%q]}`, ciName, scriptName))
	scriptPunctuation := `script:tools/run.sh#assert: val, ok = fn . _ / @ + = : -`
	mustStep(t, g, fmt.Sprintf(`{"k":"ref","node":"E","checks":[%q]}`, scriptPunctuation))
}
