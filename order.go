// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"container/heap"
	"fmt"
	"math"
	"slices"
)

// ScoreFunc ranks a node: a higher score comes first among nodes that are free
// to go at the same time. reach is the number of open nodes it unblocks or closes
// (see [Graph.Reach]). The node is a copy. A NaN score is refused.
type ScoreFunc func(node Node, reach int) float64

// ReachScore is the default score: the number of open nodes a node unblocks or
// closes, so blockers and nodes that replace follow-up work come first.
func ReachScore(_ Node, reach int) float64 { return float64(reach) }

// Reach returns, per node, the open nodes it unblocks or closes, transitively,
// in natural order. Declared or derived done followers are neither counted nor
// passed through. Each follower counts once; the starting node never counts,
// even when closes links form a cycle or name a dependency. Traversal visits
// at most the number of graph nodes, without recursion.
func (g *Graph) Reach() map[string][]string {
	down := g.reachDown()
	out := make(map[string][]string, len(g.nodes))
	for id := range g.nodes {
		out[id] = reachFrom(id, down, len(g.nodes))
	}
	return out
}

func (g *Graph) reachDown() map[string][]string {
	down := make(map[string][]string, len(g.nodes))
	for id, n := range g.nodes {
		if isClosedOrDone(g.status[id]) {
			continue
		}
		for i := 0; i < len(n.Deps); i++ {
			down[n.Deps[i]] = append(down[n.Deps[i]], id)
		}
	}
	for id, n := range g.nodes {
		for _, follower := range refList(n, ClosesList) {
			if st, ok := g.status[follower]; ok && !isClosedOrDone(st) {
				down[id] = append(down[id], follower)
			}
		}
	}
	return down
}

func isClosedOrDone(st Status) bool {
	return st.Kind == Done || st.Kind == Closed
}

func reachFrom(start string, down map[string][]string, limit int) []string {
	seen := map[string]struct{}{start: {}}
	queue := []string{start}
	for steps := 0; len(queue) > 0 && steps < limit; steps++ {
		id := queue[0]
		queue = queue[1:]
		next := down[id]
		for i := 0; i < len(next); i++ {
			if _, ok := seen[next[i]]; !ok {
				seen[next[i]] = struct{}{}
				queue = append(queue, next[i])
			}
		}
	}
	delete(seen, start)
	return slices.SortedFunc(func(yield func(string) bool) {
		for id := range seen {
			if !yield(id) {
				return
			}
		}
	}, natCompare)
}

// Order returns every node in topological order, dependencies first. Among
// nodes free at the same time, the higher score goes first, then the natural ID
// order. A nil score is [ReachScore].
func (g *Graph) Order(score ScoreFunc) ([]string, error) {
	scores, err := g.scores(score)
	if err != nil {
		return nil, err
	}
	indeg := make(map[string]int, len(g.nodes))
	ready := &rankHeap{score: scores}
	for id, n := range g.nodes {
		indeg[id] = len(n.Deps)
		if len(n.Deps) == 0 {
			ready.ids = append(ready.ids, id)
		}
	}
	heap.Init(ready)
	out := make([]string, 0, len(g.nodes))
	for steps := 0; ready.Len() > 0 && steps < len(g.nodes); steps++ {
		id, ok := heap.Pop(ready).(string)
		if !ok {
			return nil, fmt.Errorf("%w: rank heap returned a non-ID", ErrInvalidNode)
		}
		out = append(out, id)
		for user := range g.users[id] {
			if indeg[user]--; indeg[user] == 0 {
				heap.Push(ready, user)
			}
		}
	}
	if len(out) != len(g.nodes) {
		return nil, fmt.Errorf("%w: order covers %d of %d nodes", ErrCycle, len(out), len(g.nodes))
	}
	return out, nil
}

// Frontier returns the ready nodes, best score first, then natural ID order.
// A nil score is [ReachScore].
func (g *Graph) Frontier(score ScoreFunc) ([]string, error) {
	scores, err := g.scores(score)
	if err != nil {
		return nil, err
	}
	var ready []string
	for id, st := range g.status {
		if st.Kind == Ready {
			ready = append(ready, id)
		}
	}
	rank := rankHeap{ids: ready, score: scores}
	slices.SortFunc(rank.ids, rank.compare)
	return rank.ids, nil
}

func (g *Graph) scores(score ScoreFunc) (map[string]float64, error) {
	if score == nil {
		score = ReachScore
	}
	reach := g.Reach()
	out := make(map[string]float64, len(g.nodes))
	for id, n := range g.nodes {
		s := score(n.clone(), len(reach[id]))
		if math.IsNaN(s) {
			return nil, fmt.Errorf("%w: score of %s is NaN", ErrInvalidNode, id)
		}
		out[id] = s
	}
	return out, nil
}

// rankHeap orders IDs by score, highest first, then natural ID order.
type rankHeap struct {
	ids   []string
	score map[string]float64
}

func (h *rankHeap) compare(a, b string) int {
	switch sa, sb := h.score[a], h.score[b]; {
	case sa > sb:
		return -1
	case sa < sb:
		return 1
	}
	return natCompare(a, b)
}

func (h *rankHeap) Len() int           { return len(h.ids) }
func (h *rankHeap) Less(i, j int) bool { return h.compare(h.ids[i], h.ids[j]) < 0 }
func (h *rankHeap) Swap(i, j int)      { h.ids[i], h.ids[j] = h.ids[j], h.ids[i] }
func (h *rankHeap) Push(x any) {
	if id, ok := x.(string); ok {
		h.ids = append(h.ids, id)
	}
}

func (h *rankHeap) Pop() any {
	last := h.ids[len(h.ids)-1]
	h.ids = h.ids[:len(h.ids)-1]
	return last
}
