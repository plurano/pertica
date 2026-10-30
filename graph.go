// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Options configure a graph. The zero value takes the reference evaluator's need
// kinds and ref lists, lets every non-reserved field be set and verifies every step.
type Options struct {
	// NeedKinds are the prefixes a need must start with. Empty: DefaultNeedKinds.
	NeedKinds []string
	// RefLists are the field names a ref event may extend. Empty: DefaultRefLists.
	RefLists []string
	// Settable are the fields a set event may replace. Empty: every field that is
	// neither reserved nor a ref list.
	Settable []string
	// CheckFields, when set, validates the fields of a node an add event brings
	// and the fields a set event replaces. kind is EventAdd or EventSet. An error
	// refuses the event.
	CheckFields func(kind EventKind, fields map[string]any) error
	// SkipVerify turns off the full recompute that checks each sparse step.
	SkipVerify bool
}

// DefaultNeedKinds are the need prefixes of the reference evaluator.
var DefaultNeedKinds = []string{"decision:", "operator:", "external:"}

// DefaultRefLists are the ref lists of the reference evaluator.
var DefaultRefLists = []string{"answers", "reports", "research", "steering", "rules", "forge", "tasks", HelpsList,
	ConsumersPlannedList, ConsumersMeasuredList, AbsorbedList, ClosesList, ChecksList}

// Ref lists with checked values. ClosesList also affects status and rank.
const (
	// HelpsList names the ref list of node ids that help a node: B.helps = [A]
	// reads "A helps B". Unlike deps, a helps link never holds a node back. A ref
	// event may add only existing nodes other than the node itself and its
	// dependencies.
	HelpsList = "helps"
	// ConsumersPlannedList names the ref list of node ids planned to consume a
	// node. A ref event may add only existing nodes other than the node itself.
	ConsumersPlannedList = "consumers_planned"
	// ConsumersMeasuredList names the ref list of repositories, as owner/repo,
	// measured to consume a node. A ref event may add only owner/repo names.
	ConsumersMeasuredList = "consumers_measured"
	// AbsorbedList names the ref list of node ids merged into a node: T.absorbed
	// = [R] reads "R's work went to T" (the merged node carries merged_into T).
	// A ref event may add only existing nodes other than the node itself.
	AbsorbedList = "absorbed"
	// ClosesList names the ref list of node ids closed by a node: R.closes = [F]
	// reads "when R is done, F's work is done". A ref event may add only existing
	// nodes other than the node itself, including dependencies. Open followers
	// and their reach contribute to R's rank. A declared done R derives a done
	// status for F, naming R in ClosedBy; reopening R removes that closure.
	ClosesList = "closes"
	// ChecksList names the ref list of checks that enforce a rule node, each
	// kind:name with a kind from CheckKinds. A ref event may add it only to a
	// node whose kind field is rule.
	ChecksList = "checks"
)

// CheckKinds are the kinds a checks value may name: a lesson row, a workflow
// flow, a graph invariant, a hook command token, an audited HISS rule, a user
// unit file, a verification checklist row, a CI workflow job and a script assertion.
var CheckKinds = []string{"lesson", "wf", "gi", "hook", "audit", "unit", "verify", "ci", "script"}

func (o Options) withDefaults() Options {
	if len(o.NeedKinds) == 0 {
		o.NeedKinds = DefaultNeedKinds
	}
	if len(o.RefLists) == 0 {
		o.RefLists = DefaultRefLists
	}
	o.NeedKinds = slices.Clone(o.NeedKinds)
	o.RefLists = slices.Clone(o.RefLists)
	o.Settable = slices.Clone(o.Settable)
	return o
}

// Graph is a dependency graph with the status of every node. A Graph is not
// safe for concurrent use.
type Graph struct {
	opts   Options
	nodes  map[string]*Node
	users  map[string]map[string]struct{} // dependency -> nodes that depend on it
	carry  map[string]map[string]struct{} // need -> nodes that carry it
	edges  int
	status map[string]Status
}

// New builds a graph from nodes and computes every status with a full pass.
func New(nodes []Node, opts Options) (*Graph, error) {
	g, err := build(nodes, opts)
	if err != nil {
		return nil, err
	}
	closedBy := g.closers()
	for id, n := range g.nodes {
		g.status[id] = evaluate(n, g.nodes, closedBy)
	}
	return g, nil
}

// Resume builds a graph from nodes and a snapshot taken earlier, without a full
// pass: the snapshot is the baseline the next [Graph.Step] compares against. A
// snapshot that names other nodes than the graph is refused; a wrong status in
// it is caught by the next verified step.
func Resume(nodes []Node, snapshot map[string]Status, opts Options) (*Graph, error) {
	g, err := build(nodes, opts)
	if err != nil {
		return nil, err
	}
	if len(snapshot) != len(g.nodes) {
		return nil, fmt.Errorf("%w: %d statuses for %d nodes", ErrInvalidSnapshot, len(snapshot), len(g.nodes))
	}
	for id, st := range snapshot {
		if _, ok := g.nodes[id]; !ok {
			return nil, fmt.Errorf("%w: status for unknown node %q", ErrInvalidSnapshot, id)
		}
		if err := st.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		g.status[id] = st.clone()
	}
	return g, nil
}

func build(nodes []Node, opts Options) (*Graph, error) {
	if len(nodes) > MaxNodes {
		return nil, fmt.Errorf("%w: more than %d nodes", ErrInvalidNode, MaxNodes)
	}
	g := &Graph{
		opts:   opts.withDefaults(),
		nodes:  make(map[string]*Node, len(nodes)),
		status: make(map[string]Status, len(nodes)),
	}
	for i := 0; i < len(nodes); i++ {
		n, err := g.admit(nodes[i])
		if err != nil {
			return nil, err
		}
		if _, dup := g.nodes[n.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate id %q", ErrInvalidNode, n.ID)
		}
		g.nodes[n.ID] = n
	}
	for _, n := range g.nodes {
		if err := g.checkDeps(n); err != nil {
			return nil, err
		}
	}
	if err := g.checkSuccessors(); err != nil {
		return nil, err
	}
	g.reindex()
	if err := g.checkAcyclic(); err != nil {
		return nil, err
	}
	return g, nil
}

// reindex rebuilds the dependent and need indexes from the nodes.
func (g *Graph) reindex() {
	g.users = make(map[string]map[string]struct{}, len(g.nodes))
	g.carry = make(map[string]map[string]struct{})
	g.edges = 0
	for id, n := range g.nodes {
		for i := 0; i < len(n.Deps); i++ {
			g.link(n.Deps[i], id)
		}
		for need := range n.Needs {
			addTo(g.carry, need, id)
		}
	}
}

func (g *Graph) link(dep, user string) {
	addTo(g.users, dep, user)
	g.edges++
}

func (g *Graph) unlink(dep, user string) {
	delete(g.users[dep], user)
	g.edges--
}

func addTo(index map[string]map[string]struct{}, key, id string) {
	set, ok := index[key]
	if !ok {
		set = make(map[string]struct{})
		index[key] = set
	}
	set[id] = struct{}{}
}

// checkAcyclic runs Kahn's algorithm over the whole graph.
func (g *Graph) checkAcyclic() error {
	indeg := make(map[string]int, len(g.nodes))
	queue := make([]string, 0, len(g.nodes))
	for id, n := range g.nodes {
		indeg[id] = len(n.Deps)
		if len(n.Deps) == 0 {
			queue = append(queue, id)
		}
	}
	seen := 0
	for ; len(queue) > 0 && seen < len(g.nodes); seen++ {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for user := range g.users[id] {
			indeg[user]--
			if indeg[user] == 0 {
				queue = append(queue, user)
			}
		}
	}
	if seen == len(g.nodes) {
		return nil
	}
	var stuck []string
	for id, d := range indeg {
		if d > 0 {
			stuck = append(stuck, id)
		}
	}
	return fmt.Errorf("%w among: %s", ErrCycle, firstIDs(stuck))
}

// dependsOn reports whether from depends on target, directly or transitively.
func (g *Graph) dependsOn(from, target string) bool {
	seen := map[string]struct{}{from: {}}
	queue := []string{from}
	for steps := 0; len(queue) > 0 && steps <= len(g.nodes); steps++ {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		deps := g.nodes[id].Deps
		for i := 0; i < len(deps); i++ {
			if deps[i] == target {
				return true
			}
			if _, ok := seen[deps[i]]; !ok {
				seen[deps[i]] = struct{}{}
				queue = append(queue, deps[i])
			}
		}
	}
	return false
}

// validNeed accepts a need that starts with a configured kind, names something
// after it and carries no character of the status text form (comma, plus).
func (g *Graph) validNeed(need string) bool {
	if len(need) > MaxIDBytes || strings.ContainsAny(need, ",+") || strings.TrimSpace(need) != need {
		return false
	}
	for i := 0; i < len(g.opts.NeedKinds); i++ {
		if rest, ok := strings.CutPrefix(need, g.opts.NeedKinds[i]); ok && rest != "" {
			return true
		}
	}
	return false
}

// Status returns a copy of one node's derived status. A follower of a declared
// done closer is Done and Finished, with sorted ClosedBy provenance. Open and
// done-partial closers have no effect; no event or declared state is changed.
func (g *Graph) Status(id string) (Status, bool) {
	st, ok := g.status[id]
	return st.clone(), ok
}

// Snapshot copies every derived status, including ClosedBy, for persistence
// and [Resume]. Neither node states nor events are changed by derived closure.
func (g *Graph) Snapshot() map[string]Status {
	out := make(map[string]Status, len(g.status))
	for id, st := range g.status {
		out[id] = st.clone()
	}
	return out
}

// Node returns a copy of one node.
func (g *Graph) Node(id string) (Node, bool) {
	n, ok := g.nodes[id]
	if !ok {
		return Node{}, false
	}
	return n.clone(), true
}

// Nodes returns a copy of every node in natural ID order.
func (g *Graph) Nodes() []Node {
	ids := slices.SortedFunc(maps.Keys(g.nodes), natCompare)
	out := make([]Node, 0, len(ids))
	for i := 0; i < len(ids); i++ {
		out = append(out, g.nodes[ids[i]].clone())
	}
	return out
}

// Len returns the number of nodes.
func (g *Graph) Len() int { return len(g.nodes) }

// firstIDs names at most eight IDs in natural order, for error messages.
func firstIDs(ids []string) string {
	slices.SortFunc(ids, natCompare)
	if len(ids) > 8 {
		return strings.Join(ids[:8], ", ") + fmt.Sprintf(" and %d more", len(ids)-8)
	}
	return strings.Join(ids, ", ")
}
