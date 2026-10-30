// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/plurano/pertica"
	"github.com/plurano/pertica/plan"
)

// `pertica slack` measures the critical path of the open graph and the slack
// of every open node. It reads program-dag.json only and changes nothing.
//
// The open graph is every node not done; a parked node is left out, and so is
// every open node that waits on it, named as blocked. Edges are deps between
// open nodes; a done dep is met, a helps link is never an edge. A node's
// duration is the plan's cost term with a missing effort counted as 1. A dep
// outside the graph refuses its node with one line and the run goes on; a
// cycle refuses the run.

// slackEpsilon absorbs the float noise of scaled durations: a slack below it
// is 0, and the node is critical.
const slackEpsilon = 1e-9

// slackRow is one scheduled node.
type slackRow struct {
	ID       string  `json:"id"`
	Earliest float64 `json:"earliest"`
	Latest   float64 `json:"latest"`
	Slack    float64 `json:"slack"`
	Critical bool    `json:"critical"`
}

// slackResult is one slack run: the scheduled nodes ranked by slack, the
// critical path length and one critical chain, and the nodes left out.
type slackResult struct {
	Rows   []slackRow `json:"rows"`
	Length float64    `json:"length"`
	Chain  []string   `json:"chain"`
	// Blocked are "<id> by <dep>": open nodes waiting on a node left out.
	Blocked []string `json:"blocked"`
	// Refused are the nodes with a dep outside the graph, one line each.
	Refused []string `json:"refused"`
}

// slackGraph is the open graph in topological order.
type slackGraph struct {
	nodes map[string]pertica.Node
	order []string            // open nodes, deps first
	succ  map[string][]string // open successors of each open node
	out   map[string]string   // left-out node -> why: "parked", "refused", "by <dep>"
}

func slackFolder(ctx context.Context, dir string) (slackResult, error) {
	f := &folder{dir: dir}
	if err := f.loadDag(ctx); err != nil {
		return slackResult{}, err
	}
	res := slackResult{Rows: []slackRow{}, Chain: []string{}, Blocked: []string{}, Refused: []string{}}
	g, err := openGraph(f.nodes, &res)
	if err != nil {
		return slackResult{}, err
	}
	durations, err := slackDurations(g)
	if err != nil {
		return slackResult{}, err
	}
	res.schedule(g, durations)
	return res, ctx.Err()
}

// openGraph keeps the open nodes, refuses those with a dep outside the graph,
// orders them deps first (Kahn, no recursion) and leaves out the parked nodes
// and everything waiting on a node left out.
func openGraph(nodes []pertica.Node, res *slackResult) (slackGraph, error) {
	g, ids := collectOpen(nodes, res)
	indegree := g.edges(ids)
	if err := g.kahn(ids, indegree); err != nil {
		return g, err
	}
	g.blockDependents(res)
	return g, nil
}

// collectOpen keeps the nodes not done and marks the refused and parked ones.
func collectOpen(nodes []pertica.Node, res *slackResult) (slackGraph, []string) {
	g := slackGraph{nodes: map[string]pertica.Node{}, succ: map[string][]string{}, out: map[string]string{}}
	all := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		all[n.ID] = true
	}
	var ids []string
	for _, n := range nodes {
		if n.State == pertica.StateDone || n.State.Closed() {
			continue
		}
		g.nodes[n.ID], ids = n, append(ids, n.ID)
		if missing := missingDeps(n, all); len(missing) > 0 {
			g.out[n.ID] = "refused"
			res.Refused = append(res.Refused, refusedLine(n.ID, missing))
		} else if n.Fields["parked"] == true {
			g.out[n.ID] = "parked"
		}
	}
	return g, ids
}

// blockDependents leaves out, in order, every node with a dep left out.
func (g *slackGraph) blockDependents(res *slackResult) {
	for _, id := range g.order {
		if _, gone := g.out[id]; gone {
			continue
		}
		if dep := g.firstOut(g.nodes[id].Deps); dep != "" {
			g.out[id] = "by " + dep
			res.Blocked = append(res.Blocked, id+" by "+dep)
		}
	}
}

// firstOut is the first of deps that is left out, or "".
func (g *slackGraph) firstOut(deps []string) string {
	for _, dep := range deps {
		if _, gone := g.out[dep]; gone {
			return dep
		}
	}
	return ""
}

func missingDeps(n pertica.Node, all map[string]bool) []string {
	var missing []string
	for _, dep := range n.Deps {
		if !all[dep] {
			missing = append(missing, dep)
		}
	}
	return missing
}

func refusedLine(id string, missing []string) string {
	if len(missing) == 1 {
		return fmt.Sprintf("%s: dep %s is not in the graph", id, missing[0])
	}
	return fmt.Sprintf("%s: deps %s are not in the graph", id, strings.Join(missing, ", "))
}

// edges records the successors of every open node and counts each node's open deps.
func (g *slackGraph) edges(ids []string) map[string]int {
	indegree := make(map[string]int, len(ids))
	for _, id := range ids {
		for _, dep := range g.nodes[id].Deps {
			if _, open := g.nodes[dep]; open {
				indegree[id]++
				g.succ[dep] = append(g.succ[dep], id)
			}
		}
	}
	return indegree
}

// kahn orders the open nodes deps first, file order among the free ones; a
// node left on a cycle refuses the run.
func (g *slackGraph) kahn(ids []string, indegree map[string]int) error {
	queue := make([]string, 0, len(ids))
	for _, id := range ids {
		if indegree[id] == 0 {
			queue = append(queue, id)
		}
	}
	for i := 0; i < len(queue) && i < len(ids); i++ {
		for _, next := range g.succ[queue[i]] {
			if indegree[next]--; indegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	g.order = queue
	if len(queue) == len(ids) {
		return nil
	}
	return cycleError(ids, indegree)
}

// cycleError names up to 10 nodes the order could not reach.
func cycleError(ids []string, indegree map[string]int) error {
	var stuck []string
	for _, id := range ids {
		if indegree[id] > 0 && len(stuck) < 10 {
			stuck = append(stuck, id)
		}
	}
	return fmt.Errorf("%w among: %s", pertica.ErrCycle, strings.Join(stuck, ", "))
}

// slackDurations is each scheduled node's duration: the cost term of the plan
// score, with a missing effort counted as 1.
func slackDurations(g slackGraph) (map[string]float64, error) {
	durations := make(map[string]float64, len(g.order))
	for _, id := range g.order {
		if _, gone := g.out[id]; gone {
			continue
		}
		fields := g.nodes[id].Fields
		if _, ok := fields["effort"]; !ok {
			fields = map[string]any{"effort": 1, "units_from_forge": fields["units_from_forge"], "units": fields["units"]}
		}
		cost, err := plan.Cost(fields)
		if err != nil {
			return nil, fmt.Errorf("node %s: %w", id, err)
		}
		durations[id] = cost
	}
	return durations, nil
}

// schedule runs the forward and backward passes over the scheduled nodes,
// ranks the rows by slack and picks one critical chain.
func (res *slackResult) schedule(g slackGraph, dur map[string]float64) {
	order := make([]string, 0, len(dur))
	for _, id := range g.order {
		if _, scheduled := dur[id]; scheduled {
			order = append(order, id)
		}
	}
	early := res.forward(g, order, dur)
	late := res.backward(g, order, dur)
	rank := make(map[string]int, len(order))
	for i, id := range order {
		slack := late[id] - early[id]
		if math.Abs(slack) < slackEpsilon {
			slack = 0
		}
		rank[id] = i
		res.Rows = append(res.Rows, slackRow{ID: id, Earliest: early[id], Latest: late[id], Slack: slack, Critical: slack == 0})
	}
	slices.SortStableFunc(res.Rows, func(a, b slackRow) int { return compareRows(a, b, rank) })
	res.Chain = criticalChain(g, order, early, dur, res.Rows)
}

// forward is each node's earliest start; it sets the critical path length.
func (res *slackResult) forward(g slackGraph, order []string, dur map[string]float64) map[string]float64 {
	early := make(map[string]float64, len(order))
	for _, id := range order {
		for _, dep := range g.nodes[id].Deps {
			if _, scheduled := dur[dep]; scheduled {
				early[id] = math.Max(early[id], early[dep]+dur[dep])
			}
		}
		res.Length = math.Max(res.Length, early[id]+dur[id])
	}
	return early
}

// backward is each node's latest start that keeps the length.
func (res *slackResult) backward(g slackGraph, order []string, dur map[string]float64) map[string]float64 {
	late := make(map[string]float64, len(order))
	for i := len(order) - 1; i >= 0; i-- {
		id, finish := order[i], res.Length
		for _, next := range g.succ[id] {
			if _, scheduled := dur[next]; scheduled {
				finish = math.Min(finish, late[next])
			}
		}
		late[id] = finish - dur[id]
	}
	return late
}

// compareRows ranks by slack, then earliest start, then topological order.
func compareRows(a, b slackRow, rank map[string]int) int {
	switch {
	case a.Slack != b.Slack:
		return cmpFloat(a.Slack, b.Slack)
	case a.Earliest != b.Earliest:
		return cmpFloat(a.Earliest, b.Earliest)
	}
	return rank[a.ID] - rank[b.ID]
}

func cmpFloat(a, b float64) int {
	if a < b {
		return -1
	}
	return 1
}

// criticalChain starts at the first critical node that starts at 0 and follows
// a critical successor that starts when it ends, to the end of the path.
func criticalChain(g slackGraph, order []string, early, dur map[string]float64, rows []slackRow) []string {
	critical := make(map[string]bool, len(rows))
	for _, r := range rows {
		critical[r.ID] = r.Critical
	}
	chain := []string{}
	for _, id := range order {
		if critical[id] && early[id] < slackEpsilon {
			chain = append(chain, id)
			break
		}
	}
	for step := 0; len(chain) > 0 && step < len(order); step++ {
		last := chain[len(chain)-1]
		next := nextCritical(g.succ[last], critical, early, early[last]+dur[last])
		if next == "" {
			break
		}
		chain = append(chain, next)
	}
	return chain
}

// nextCritical is the first critical successor that starts at end, or "".
func nextCritical(succ []string, critical map[string]bool, early map[string]float64, end float64) string {
	for _, s := range succ {
		if critical[s] && math.Abs(early[s]-end) < slackEpsilon {
			return s
		}
	}
	return ""
}

// slackCommand is `pertica slack --dir D [--json] [N]`.
func slackCommand(ctx context.Context, dir string, rest []string, _ io.Reader, stdout io.Writer) error {
	asJSON, top, err := slackArgs(rest)
	if err != nil {
		return err
	}
	res, err := slackFolder(ctx, dir)
	if err != nil {
		return err
	}
	total := len(res.Rows)
	if top >= 0 && top < total {
		res.Rows = res.Rows[:top]
	}
	if !asJSON {
		return writeSlack(stdout, res, total)
	}
	data, err := json.Marshal(res)
	if err != nil {
		return err
	}
	_, err = stdout.Write(append(data, '\n'))
	return err
}

// slackArgs reads [--json] [N]; top is -1 without a count.
func slackArgs(rest []string) (asJSON bool, top int, err error) {
	top = -1
	for _, arg := range rest {
		n, convErr := strconv.Atoi(arg)
		switch {
		case arg == "--json" && !asJSON:
			asJSON = true
		case convErr == nil && n >= 0 && top < 0:
			top = n
		default:
			return false, 0, fmt.Errorf("%w: slack takes --json and a row count of 0 or more", errUsage)
		}
	}
	return asJSON, top, nil
}

// writeSlack prints one line per row shown, how many of total, the nodes left
// out, the length and the chain.
func writeSlack(out io.Writer, res slackResult, total int) error {
	lines := make([]string, 0, len(res.Rows)+len(res.Blocked)+len(res.Refused)+3)
	for _, r := range res.Rows {
		mark := ""
		if r.Critical {
			mark = " critical"
		}
		lines = append(lines, fmt.Sprintf("%s earliest=%s latest=%s slack=%s%s", pad(r.ID, 5), num(r.Earliest), num(r.Latest), num(r.Slack), mark))
	}
	lines = append(lines, fmt.Sprintf("(%d scheduled; showing %d)", total, len(res.Rows)))
	for _, b := range res.Blocked {
		lines = append(lines, "blocked "+b)
	}
	for _, r := range res.Refused {
		lines = append(lines, "refused "+r)
	}
	lines = append(lines, "length "+num(res.Length), "chain "+strings.Join(res.Chain, " > "))
	_, err := io.WriteString(out, strings.Join(lines, "\n")+"\n")
	return err
}

// num prints a schedule figure to two decimals, without trailing zeros.
func num(x float64) string { return strconv.FormatFloat(plan.Round2(x), 'f', -1, 64) }
