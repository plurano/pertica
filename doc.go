// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

// Package pertica re-evaluates a dependency graph sparsely.
//
// A graph holds nodes with dependencies and a declared state. Facts enter as
// events (state, need+, need-, add, edge, set, note, ref). [Graph.Step] folds a
// batch of events into the graph, re-evaluates only the nodes the change can
// reach, and returns the status changes and the number of nodes it evaluated.
// The result equals a full recompute: unless [Options.SkipVerify] is set, every
// step also runs the full pass and refuses the batch when the two differ.
//
// The status of a node is computed, never written:
//
//	done     the state is done, or a declared done node closes it
//	waiting  an open need (decision:, operator:, ...) remains, whatever the state and dependencies
//	active   the state is in progress or done-partial ("partial" marks done-partial,
//	         "ahead" lists dependencies not finished yet)
//	blocked  a dependency is neither done, done-partial nor closed by a done node
//	ready    dependencies finished, no open need
//
// The rules are named by [StatusRules]; a snapshot stored under other rules is
// recomputed in full.
//
// A dependent reads nothing of a dependency but its finished bit (state done,
// done-partial, or derived closed). Closes followers name their declared done
// closers; reopening a closer restores their own status without follower events.
// The sparse pass seeds changed closures and follows dependents where the
// finished bit flipped, evaluating each node at most once per step.
//
// A batch is atomic: an event that is refused (unknown node, cycle, bad state,
// a field the caller's check refuses) leaves the graph as it was before the batch.
//
// Plan-specific rules stay with the caller: [Options.CheckFields] validates field
// values, and the score that ranks [Graph.Order] and [Graph.Frontier] is a
// [ScoreFunc] the caller supplies.
package pertica
