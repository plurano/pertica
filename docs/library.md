<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# Library

`github.com/plurano/pertica` re-evaluates a dependency graph sparsely in Go.
Facts enter as events; only the nodes a change can reach are re-evaluated, and
the result equals a full recompute.

The root package uses only the Go standard library and requires Go 1.27. The
`pertica` command adds [gofrs/flock](https://github.com/gofrs/flock)
(BSD-3-Clause) for the planning folder lock.

## What it does

A graph holds nodes. Each node has dependencies, a declared state (`idea`,
`planned`, `in progress`, `done-partial`, `done`, `dropped`, `superseded`),
open needs and free-form fields. Its status is computed, never written:

| Status | When |
| :--- | :--- |
| `done` | the state is done, or a declared done node closes it |
| `active` | the state is in progress or done-partial (`active partial`); `active ahead:X` while dependency X is not finished |
| `blocked:X` | dependency X is neither done, done-partial nor closed by a done node |
| `waiting:decision:x` | an open need remains (`decision:`, `operator:`, `external:`) |
| `ready` | dependencies finished, no open need |
| `closed` | the state is dropped or superseded; dependants are not held |

Events change the graph: `state`, `need+`, `need-`, `add`, `edge`, `set`,
`note` and `ref`. `Graph.Step` folds a batch of events in, then re-evaluates
the touched nodes and follows dependents only where a node's finished bit or
closed status flipped. Each step reports the status changes and how many nodes
it evaluated.

### Derived closure (`closes`)

`R.closes = [F]` makes F's work complete while R's declared state is `done`.
`Graph.Status` reports F as `Done`, `Finished`, with `ClosedBy: [R]`; reopening
R restores F's own status. Open and `done-partial` closers have no effect, and
an independently done follower stays done. This changes no follower state and
appends no event. Multiple closers appear once each in natural order; derived
completion does not activate a follower's own closes list, so cycles cannot
sustain closure. While F is open, `Graph.Reach` counts F and what F reaches
toward R's rank, deduplicating shared paths and excluding the starting node.
See [`closes_test.go`](../closes_test.go) for the completion, reopening and
cycle cases.

### Guarantees and formats

- **Proved each time.** Unless `Options.SkipVerify` is set, every step also
  runs the full pass. When the two differ, the step returns `ErrMismatch`. This
  catches a stale or corrupted snapshot.
- **Atomic.** A refused event (an unknown node, a cycle, a bad state, a field
  the caller's check refuses) leaves the graph as it was before the batch.
- **Plan rules stay with the caller.** `Options.CheckFields` validates field
  values, and the score that ranks `Order` and `Frontier` is a `ScoreFunc` the
  caller supplies.
- **File formats.** The JSON forms match the reference evaluator's files: node
  objects (`program-dag.json`), one event per line (`dag-events.jsonl`) and
  status text per node (`dag-status.json`).

## Example

```go
g, err := pertica.New([]pertica.Node{
	{ID: "schema", State: pertica.StateInProgress},
	{ID: "api", State: pertica.StatePlanned, Deps: []string{"schema"}},
	{ID: "docs", State: pertica.StateIdea, Deps: []string{"api"}},
	{ID: "logo", State: pertica.StateIdea},
}, pertica.Options{})
if err != nil {
	return err
}
res, err := g.Step(
	pertica.Event{
		Kind:  pertica.EventState,
		Node:  "schema",
		State: pertica.StateDone,
	},
	pertica.Event{
		Kind: pertica.EventNeedOpen,
		Node: "api",
		Need: "decision:auth",
	},
)
if err != nil {
	return err
}
for _, c := range res.Changes {
	fmt.Printf("%s: %s -> %s\n", c.ID, c.From, c.To)
}
// api: blocked:schema -> waiting:decision:auth
// schema: active -> done+
// res.Evaluated == 2: docs and logo were not touched.
```

Events in their JSON form go through `pertica.ParseEvent`:

```go
raw := []byte(`{"k":"state","node":"schema","state":"done","ev":"merged"}`)
ev, err := pertica.ParseEvent(raw)
```

The trailing `+` marks a finished node; dependents read only that bit.

## API

| Call | Does |
| :--- | :--- |
| `New(nodes, opts)` / `Resume(nodes, snapshot, opts)` | build a graph with a full pass, or from a stored snapshot |
| `(*Graph).Step(events...)` | fold events in, re-evaluate sparsely, return changes and the evaluated count |
| `(*Graph).Status(id)`, `Snapshot()`, `Nodes()` | read one status, or copy all statuses or nodes to store |
| `(*Graph).Order(score)`, `Frontier(score)`, `Reach()` | topological order, ready nodes, and the open nodes each node unblocks, ranked by a caller's score |
| `ParseEvent(data)`, `ParseStatus(text)` | read the JSON event form and the status text form |

## Plan rules and scoring

The plan rules of the controller's planning graph live in the package
`github.com/plurano/pertica/plan`. They cover the `gain` (1 to 5), `effort`
(1 to 5) and `recurs` (0 to 2) scales, counts, `units_done <= units`, classes,
goals, the fields an added node needs and the fields a `set` may replace. Wire
them into `pertica.Options`:

```go
opts := pertica.Options{
	Settable: plan.Settable,
	CheckFields: func(kind pertica.EventKind, fields map[string]any) error {
		return plan.Check(kind == pertica.EventAdd, fields)
	},
}
```

`no_deps` states why a node has no dependencies (for example, "first step of
its goal" or "independent research"); it may be supplied on add and replaced by
set, as a non-blank, single-line string without control characters of at most
240 bytes (`plan.MaxNoDepsBytes`). A node with dependencies needs no `no_deps`
reason; absent or JSON null values remain valid.

`plan` also holds the plan score of the reference (`program_dag.score`), with
the same results:

- `Score` computes `(gain + log2(1 + reach) + reuse + urgency + risk) / cost`,
  rounded to two decimals as Python's `round(x, 2)` does (`ScoreLifted` adds
  `RankLift` for `rank_input` nodes);
- the reuse term comes from named consumers (`consumers_measured` and
  `consumers_planned`) and `recurs`, the deadline term from `due`, and the risk
  term from `severity`, `security` or `bug` labels, and `maturity.main_red`;
- cost is `max(effort, 1)`, scaled for a forge milestone (`units_from_forge`)
  by `1 + log2(max(units - units_done, 1))`;
- the rank classes are `survival`, `continuity` and `growth` (`Tier`), with
  `parked` nodes ranked after every class.
