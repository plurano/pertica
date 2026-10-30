// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"fmt"
	"slices"
)

// Change is one status transition of a step.
type Change struct {
	ID   string
	From Status // zero when Added
	To   Status
	// Added marks a node that the step brought in.
	Added bool
}

// Result is what one step changed.
type Result struct {
	// Changes lists the status transitions in natural ID order.
	Changes []Change
	// Evaluated counts the nodes the sparse pass re-evaluated.
	Evaluated int
	// Total is the number of nodes after the step.
	Total int
}

// Step folds events into the graph as one batch and re-evaluates only the nodes
// the change can reach: the nodes the events touched, and the dependents of every
// node whose finished bit flipped, including derived closes followers. Closure
// changes produce status transitions without writing follower events or states.
// Unless [Options.SkipVerify] is set, a full
// pass checks the sparse result and a difference refuses the batch with
// [ErrMismatch]. A refused batch leaves the graph and its statuses unchanged.
func (g *Graph) Step(events ...Event) (Result, error) {
	if len(events) > MaxEventsPerStep {
		return Result{}, fmt.Errorf("%w: %d events in one step, at most %d", ErrInvalidEvent, len(events), MaxEventsPerStep)
	}
	tx := g.begin()
	for i := 0; i < len(events); i++ {
		if err := tx.apply(events[i]); err != nil {
			tx.rollback()
			return Result{}, fmt.Errorf("event %d: %w", i, err)
		}
	}
	delta, err := g.sparse(tx.touched)
	if err == nil && !g.opts.SkipVerify {
		err = g.verify(delta)
	}
	if err != nil {
		tx.rollback()
		return Result{}, err
	}
	return Result{Changes: g.commit(delta), Evaluated: len(delta), Total: len(g.nodes)}, nil
}

// sparse seeds touched nodes and changed closure provenance, then follows
// dependents only where the finished bit flipped against the stored status.
// Every node is evaluated at most once; the queue is bounded by seeds + edges.
func (g *Graph) sparse(touched map[string]struct{}) (map[string]Status, error) {
	delta := make(map[string]Status, len(touched))
	closedBy := g.closers()
	for id, before := range g.status {
		if !slices.Equal(before.ClosedBy, closedBy[id]) {
			touched[id] = struct{}{}
		}
	}
	queue := sortedKeys(touched)
	limit := len(touched) + g.edges
	for steps := 0; len(queue) > 0; steps++ {
		if steps > limit {
			return nil, fmt.Errorf("%w: sparse pass exceeded %d steps", ErrMismatch, limit)
		}
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if _, done := delta[id]; done {
			continue
		}
		now := evaluate(g.nodes[id], g.nodes, closedBy)
		delta[id] = now
		if before, had := g.status[id]; !had || before.Finished != now.Finished || (before.Kind == Closed) != (now.Kind == Closed) {
			queue = append(queue, sortedKeys(g.users[id])...)
		}
	}
	return delta, nil
}

// verify compares the sparse result with a full pass over every node.
func (g *Graph) verify(delta map[string]Status) error {
	var wrong []string
	closedBy := g.closers()
	for id, n := range g.nodes {
		want, ok := delta[id]
		if !ok {
			want = g.status[id]
		}
		if !evaluate(n, g.nodes, closedBy).Equal(want) {
			wrong = append(wrong, id)
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("%w at %s; batch refused", ErrMismatch, firstIDs(wrong))
	}
	return nil
}

// commit stores the sparse result and returns the transitions.
func (g *Graph) commit(delta map[string]Status) []Change {
	var changes []Change
	for id, now := range delta {
		before, had := g.status[id]
		if !had || !before.Equal(now) {
			changes = append(changes, Change{ID: id, From: before.clone(), To: now.clone(), Added: !had})
		}
		g.status[id] = now
	}
	slices.SortFunc(changes, func(a, b Change) int { return natCompare(a.ID, b.ID) })
	return changes
}
