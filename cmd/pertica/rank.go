// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/plurano/pertica"
	"github.com/plurano/pertica/plan"
)

// defaultFrontier is how many ready nodes frontier shows when no count is given.
const defaultFrontier = 20

// rankedNode is one node with what the reference's views read: its effective
// rank tier, its plan score and how many open nodes it unblocks.
type rankedNode struct {
	node   pertica.Node
	status pertica.Status
	tier   int
	score  float64
	reach  int
	lifted bool // a graph-truth node with a rank lift
	done   bool
}

// ranking is the graph of program-dag.json, every node scored and tiered, in
// file order. Like the reference views it reads the graph file only.
type ranking struct {
	ids   []string
	nodes map[string]rankedNode
}

func rankFolder(ctx context.Context, dir string, today time.Time) (ranking, error) {
	f := &folder{dir: dir}
	if err := f.loadDag(ctx); err != nil {
		return ranking{}, err
	}
	g, err := pertica.New(f.nodes, options())
	if err != nil {
		return ranking{}, err
	}
	reach := g.Reach()
	r := ranking{ids: f.order(nil), nodes: make(map[string]rankedNode, g.Len())}
	own := make(map[string]int, g.Len())
	openCount := countOpen(g)
	for _, n := range g.Nodes() {
		rn, err := scoreNode(g, n, len(reach[n.ID]), today, openCount)
		if err != nil {
			return ranking{}, fmt.Errorf("node %s: %w", n.ID, err)
		}
		r.nodes[n.ID], own[n.ID] = rn, rn.tier
	}
	inheritTiers(r.nodes, own, reach)
	return r, ctx.Err()
}

// countOpen counts nodes with open work in derived status, including partial
// remainders but excluding closes followers: the consumers of a graph-truth lift.
func countOpen(g *pertica.Graph) int {
	open := 0
	for _, st := range g.Snapshot() {
		if st.Kind != pertica.Done {
			open++
		}
	}
	return open
}

// inheritTiers gives each node the best tier among the open nodes it unblocks, and a
// lifted graph-truth node the best tier of every open node, which all consume it;
// closes followers lend tiers through reach while open; derived done followers
// are excluded. A parked node neither lends nor takes a tier.
func inheritTiers(nodes map[string]rankedNode, own map[string]int, reach map[string][]string) {
	best := bestOpenTier(nodes)
	for id, rn := range nodes {
		if rn.lifted && rn.tier != plan.ParkedTier {
			rn.tier = min(rn.tier, best)
		}
		for _, down := range reach[id] {
			if rn.tier != plan.ParkedTier && own[down] != plan.ParkedTier {
				rn.tier = min(rn.tier, own[down])
			}
		}
		nodes[id] = rn
	}
}

// scoreNode scores derived open work, including closes reach. A derived done
// follower receives the same done treatment as a declared done node.
func scoreNode(g *pertica.Graph, n pertica.Node, reach int, today time.Time, openCount int) (rankedNode, error) {
	tier, err := plan.Tier(n.Fields)
	if err != nil {
		return rankedNode{}, err
	}
	st, _ := g.Status(n.ID)
	done := st.Kind == pertica.Done
	score, err := plan.ScoreLifted(n.Fields, reach, today, done, openCount)
	if err != nil {
		return rankedNode{}, err
	}
	lifted := plan.RankLift(n.Fields, done, openCount) > 0
	return rankedNode{node: n, status: st, tier: tier, score: score, reach: reach, lifted: lifted, done: done}, nil
}

// bestOpenTier is the best own tier among open, unparked nodes.
func bestOpenTier(nodes map[string]rankedNode) int {
	best := plan.ParkedTier
	for _, rn := range nodes {
		if !rn.done && rn.tier != plan.ParkedTier {
			best = min(best, rn.tier)
		}
	}
	return best
}

// ranked returns the IDs that pass keep, in rank order: the effective tier
// (a node takes the best tier among the open nodes it unblocks), then the
// score, highest first, then the natural ID order; equal keys keep file order,
// as Python's stable sort does.
func (r ranking) ranked(keep func(rankedNode) bool) []string {
	var ids []string
	for _, id := range r.ids {
		if keep(r.nodes[id]) {
			ids = append(ids, id)
		}
	}
	slices.SortStableFunc(ids, func(a, b string) int {
		x, y := r.nodes[a], r.nodes[b]
		switch {
		case x.tier != y.tier:
			return x.tier - y.tier
		case x.score > y.score:
			return -1
		case x.score < y.score:
			return 1
		}
		return pertica.NaturalOrder(a, b)
	})
	return ids
}

// field reads a field the reference indexes directly, n['gain'], which raises
// when the field is absent.
func field(n pertica.Node, name string) (string, error) {
	value, ok := n.Fields[name]
	if !ok {
		return "", fmt.Errorf("node %s has no %s", n.ID, name)
	}
	return plan.Repr(value), nil
}

// frontierLine is one line of dag_sparse.py frontier.
func frontierLine(rn rankedNode) (string, error) {
	values := make(map[string]string, 4)
	for _, name := range []string{"gain", "effort", "group", "title"} {
		value, err := field(rn.node, name)
		if err != nil {
			return "", err
		}
		values[name] = value
	}
	return fmt.Sprintf("%s %s s=%s g%se%s unblocks %s %s %s %s",
		pad(rn.node.ID, 5), cut(plan.Classes[rn.tier], 4), pad(plan.Repr(rn.score), 4), values["gain"], values["effort"],
		pad(fmt.Sprint(rn.reach), 2), pad(string(rn.node.State), 8), pad(values["group"], 9), cut(values["title"], 60)), nil
}

// frontier prints the ready nodes in rank order, at most top of them, the way
// dag_sparse.py frontier does.
func frontier(out io.Writer, r ranking, top int) error {
	rows := r.ranked(func(rn rankedNode) bool { return rn.status.Kind == pertica.Ready && rn.tier != plan.ParkedTier })
	shown := min(top, len(rows))
	lines := make([]string, 0, shown+1)
	for _, id := range rows[:shown] {
		line, err := frontierLine(r.nodes[id])
		if err != nil {
			return err
		}
		lines = append(lines, line)
	}
	lines = append(lines, fmt.Sprintf("(%d ready; showing %d)", len(rows), shown))
	_, err := io.WriteString(out, strings.Join(lines, "\n")+"\n")
	return err
}

// waiting prints every open need of the nodes not done, the nodes in rank
// order and their needs sorted, the way dag_sparse.py waiting does.
func waiting(out io.Writer, r ranking) error {
	rows := r.ranked(func(rn rankedNode) bool {
		return len(rn.node.Needs) > 0 && !rn.done
	})
	var lines []string
	for _, id := range rows {
		rn := r.nodes[id]
		for _, need := range slices.Sorted(func(yield func(string) bool) {
			for k := range rn.node.Needs {
				if !yield(k) {
					return
				}
			}
		}) {
			lines = append(lines, fmt.Sprintf("%s s=%s %s %s", pad(id, 5), pad(plan.Repr(rn.score), 4), pad(need, 34), cut(rn.node.Needs[need], 80)))
		}
	}
	lines = append(lines, fmt.Sprintf("(%d nodes carry open needs)", len(rows)))
	_, err := io.WriteString(out, strings.Join(lines, "\n")+"\n")
	return err
}
