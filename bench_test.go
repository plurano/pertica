// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// Benchmarks of a sparse Step against a full recompute on synthetic graphs of
// plan shape. TestWriteBenchFolders writes the same graphs and event batches as
// planning folders, so the command line and the reference evaluator can be
// timed on them too.

const (
	benchSeed     = 42
	benchMaxDepth = 10   // the longest dependency chain, counted in nodes
	benchHubs     = 10   // nodes that collect many dependents
	benchWindow   = 50   // a dependency is mostly one of the 50 nodes before
	benchPool     = 512  // event batches a benchmark cycles through
	benchNeeds    = 1000 // distinct needs, so a need- rarely closes on many nodes
)

var benchStates = []State{StateIdea, StateIdea, StateIdea, StatePlanned, StatePlanned, StateInProgress, StateDonePartial,
	StateDone, StateDone, StateDone}

// planGraph builds n nodes of plan shape, seeded: most nodes have 0 to 3
// dependencies, a dependency is mostly a recent node (so chains form, up to
// benchMaxDepth deep), and a quarter of them go to one of benchHubs early hubs.
func planGraph(n int, seed uint64) []Node {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	nodes := make([]Node, 0, n)
	depth := make([]int, n)
	for i := range n {
		picked := pickDeps(rng, i, n, depth)
		depth[i] = 1
		deps := make([]string, 0, len(picked))
		for _, j := range picked {
			depth[i] = max(depth[i], depth[j]+1)
			deps = append(deps, benchID(j))
		}
		node := Node{ID: benchID(i), State: benchStates[rng.IntN(len(benchStates))], Deps: deps, Fields: map[string]any{
			"group": fmt.Sprintf("g%d", i%8), "kind": "implementation", "title": "node " + strconv.Itoa(i), "next": "",
			"gain": int64(1 + rng.IntN(5)), "effort": int64(1 + rng.IntN(5)),
		}}
		if rng.IntN(20) == 0 {
			node.Needs = map[string]string{benchNeed(rng): "open"}
		}
		nodes = append(nodes, node)
	}
	return nodes
}

func benchID(i int) string { return "N" + strconv.Itoa(i) }

func benchNeed(rng *rand.Rand) string { return "operator:n" + strconv.Itoa(rng.IntN(benchNeeds)) }

// pickDeps chooses up to three distinct earlier nodes whose chains leave room
// under benchMaxDepth.
func pickDeps(rng *rand.Rand, i, n int, depth []int) []int {
	want := []int{0, 0, 0, 1, 1, 1, 1, 2, 2, 3}[rng.IntN(10)]
	var deps []int
	for try := 0; len(deps) < want && i > 0 && try < want*8; try++ {
		j := i - 1 - rng.IntN(min(i, benchWindow))
		if hub := rng.IntN(benchHubs) * (n / 20); rng.IntN(4) == 0 && hub < i {
			j = hub
		}
		if depth[j] < benchMaxDepth && !slices.Contains(deps, j) {
			deps = append(deps, j)
		}
	}
	return deps
}

// benchEvents draws a batch of k events that stay valid on the graph of n
// nodes whatever came before: state changes, needs opened and closed, and
// dependency edits from a node to an earlier one (never a cycle). An edit
// either adds an edge or drops one an earlier edit added (pending), so cycling
// through a pool keeps the graph at its size and density. No add events.
func benchEvents(rng *rand.Rand, n, k int, pending *[]Event) []Event {
	events := make([]Event, 0, k)
	for range k {
		node := benchID(rng.IntN(n))
		switch r := rng.IntN(20); {
		case r < 12:
			events = append(events, Event{Kind: EventState, Node: node, State: benchStates[rng.IntN(len(benchStates))]})
		case r < 15:
			events = append(events, Event{Kind: EventNeedOpen, Node: node, Need: benchNeed(rng), Text: "t"})
		case r < 17:
			events = append(events, Event{Kind: EventNeedClose, Need: benchNeed(rng)})
		default:
			events = append(events, benchEdge(rng, n, pending))
		}
	}
	return events
}

// benchEdge adds an edge, or drops one that an earlier edit added.
func benchEdge(rng *rand.Rand, n int, pending *[]Event) Event {
	if last := len(*pending) - 1; last >= 0 && rng.IntN(2) == 0 {
		added := (*pending)[last]
		*pending = (*pending)[:last]
		return Event{Kind: EventEdge, Node: added.Node, DropDeps: added.AddDeps}
	}
	i := 1 + rng.IntN(n-1)
	ev := Event{Kind: EventEdge, Node: benchID(i), AddDeps: []string{benchID(rng.IntN(i))}}
	*pending = append(*pending, ev)
	return ev
}

func benchPoolOf(n, batch int) [][]Event {
	rng := rand.New(rand.NewPCG(benchSeed+uint64(batch), uint64(n)))
	pool := make([][]Event, benchPool)
	var pending []Event
	for i := range pool {
		pool[i] = benchEvents(rng, n, batch, &pending)
	}
	return pool
}

// fullStep is the baseline without sparsity: fold the events, then evaluate
// every node, as the reference's full pass does.
func fullStep(g *Graph, events []Event) (int, error) {
	tx := g.begin()
	for i := range events {
		if err := tx.apply(events[i]); err != nil {
			tx.rollback()
			return 0, err
		}
	}
	closedBy := g.closers()
	for id, n := range g.nodes {
		g.status[id] = evaluate(n, g.nodes, closedBy)
	}
	return len(g.nodes), nil
}

func BenchmarkStep(b *testing.B) {
	for _, n := range []int{1_000, 10_000, 100_000} {
		nodes := planGraph(n, benchSeed)
		for _, batch := range []int{1, 10, 100} {
			pool := benchPoolOf(n, batch)
			b.Run(fmt.Sprintf("nodes=%d/batch=%d/sparse", n, batch), func(b *testing.B) {
				benchLoop(b, nodes, pool, func(g *Graph, ev []Event) (int, error) {
					res, err := g.Step(ev...)
					return res.Evaluated, err
				})
			})
			b.Run(fmt.Sprintf("nodes=%d/batch=%d/full", n, batch), func(b *testing.B) {
				benchLoop(b, nodes, pool, fullStep)
			})
		}
	}
}

func benchLoop(b *testing.B, nodes []Node, pool [][]Event, step func(*Graph, []Event) (int, error)) {
	g, err := New(nodes, Options{SkipVerify: true})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	evaluated, ops := 0, 0
	for b.Loop() {
		n, err := step(g, pool[ops%len(pool)])
		if err != nil {
			b.Fatal(err)
		}
		evaluated += n
		ops++
	}
	b.ReportMetric(float64(evaluated)/float64(ops), "nodes/op")
}

// TestPlanGraphShape checks the generator: acyclic, depth at most
// benchMaxDepth, at most three dependencies per node, hubs with many
// dependents.
func TestPlanGraphShape(t *testing.T) {
	nodes := planGraph(10_000, benchSeed)
	g, err := New(nodes, Options{})
	if err != nil {
		t.Fatal(err)
	}
	maxDeps, maxUsers := 0, 0
	for _, n := range nodes {
		maxDeps = max(maxDeps, len(n.Deps))
		maxUsers = max(maxUsers, len(g.users[n.ID]))
	}
	if maxDeps > 3 || maxUsers < 100 {
		t.Fatalf("max deps %d (want <= 3), max dependents %d (want hubs >= 100)", maxDeps, maxUsers)
	}
	depth := longestChain(g)
	if depth > benchMaxDepth || depth < benchMaxDepth-2 {
		t.Fatalf("longest chain %d nodes, want close to %d", depth, benchMaxDepth)
	}
	t.Logf("10k nodes: %d edges, max deps %d, max dependents %d, longest chain %d", g.edges, maxDeps, maxUsers, depth)
}

// TestPlanGraphRepeats checks that the same seed gives the same graph, and
// that generated event batches are accepted.
func TestPlanGraphRepeats(t *testing.T) {
	nodes, again := planGraph(10_000, benchSeed), planGraph(10_000, benchSeed)
	for i := range nodes {
		if nodes[i].ID != again[i].ID || nodes[i].State != again[i].State || len(nodes[i].Deps) != len(again[i].Deps) {
			t.Fatalf("seeded generator differs at %d", i)
		}
	}
	g, err := New(nodes, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, batch := range benchPoolOf(10_000, 100)[:20] {
		if _, err := g.Step(batch...); err != nil {
			t.Fatalf("generated batch refused: %v", err)
		}
	}
}

// TestBenchPoolKeepsDensity cycles a pool three times through a small graph:
// after the first cycle the edge count must stop growing, or the benchmark
// measures a graph that densifies as it runs.
func TestBenchPoolKeepsDensity(t *testing.T) {
	g, err := New(planGraph(1_000, benchSeed), Options{SkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	pool := benchPoolOf(1_000, 100)
	counts := []int{g.edges}
	for range 3 {
		for _, batch := range pool {
			if _, err := g.Step(batch...); err != nil {
				t.Fatal(err)
			}
		}
		counts = append(counts, g.edges)
	}
	if counts[3]-counts[1] > counts[0]/50 || counts[3] > counts[0]+counts[0]/4 {
		t.Fatalf("edges per cycle %v: still growing", counts)
	}
	t.Logf("edges per cycle of %d batches of 100: %v", len(pool), counts)
}

// longestChain is the longest dependency chain in nodes, by a pass in node order
// (every dependency comes earlier in the generator's order).
func longestChain(g *Graph) int {
	depth := make(map[string]int, len(g.nodes))
	longest := 0
	for i := range len(g.nodes) {
		n := g.nodes[benchID(i)]
		d := 1
		for _, dep := range n.Deps {
			d = max(d, depth[dep]+1)
		}
		depth[n.ID] = d
		longest = max(longest, d)
	}
	return longest
}

// TestWriteBenchFolders writes the benchmark graphs and event batches as
// planning folders under $PERTICA_BENCH_DIR, for timing the command line and
// the reference evaluator on the same data. Skipped when the variable is unset.
// Set PERTICA_BENCH_200K=1 to include a 200,000-node folder.
func TestWriteBenchFolders(t *testing.T) {
	root := os.Getenv("PERTICA_BENCH_DIR")
	if root == "" {
		t.Skip("PERTICA_BENCH_DIR not set")
	}
	sizes := []int{1_000, 10_000, 50_000}
	if os.Getenv("PERTICA_BENCH_200K") == "1" {
		sizes = append(sizes, 200_000)
	}
	for _, n := range sizes {
		dir := filepath.Join(root, fmt.Sprintf("n%d", n))
		if err := os.MkdirAll(filepath.Join(dir, "batches"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeBenchJSON(t, filepath.Join(dir, "program-dag.json"), map[string]any{
			"id": "bench", "title": "Benchmark plan", "groups": map[string]any{}, "nodes": planGraph(n, benchSeed),
		})
		for _, batch := range []int{1, 10, 100} {
			for k, events := range benchPoolOf(n, batch)[:3] {
				writeBenchEvents(t, filepath.Join(dir, "batches", fmt.Sprintf("batch-%d-%d.jsonl", batch, k)), events)
			}
		}
	}
}

func writeBenchJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeBenchEvents writes events in the reference's log form.
func writeBenchEvents(t *testing.T, path string, events []Event) {
	t.Helper()
	var out []byte
	for _, ev := range events {
		line := map[string]any{"k": string(ev.Kind)}
		switch ev.Kind {
		case EventState:
			line["node"], line["state"] = ev.Node, string(ev.State)
		case EventNeedOpen:
			line["node"], line["need"], line["text"] = ev.Node, ev.Need, ev.Text
		case EventNeedClose:
			line["need"] = ev.Need
		case EventEdge:
			line["node"] = ev.Node
			if len(ev.AddDeps) > 0 {
				line["add"] = ev.AddDeps
			}
			if len(ev.DropDeps) > 0 {
				line["drop"] = ev.DropDeps
			}
		}
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, data...), '\n')
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}
