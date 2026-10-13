# pertica

pertica is a Go library that re-evaluates a dependency graph sparsely. Facts come in as events;
only the nodes the change can reach are re-evaluated, and the result equals a full recompute.

## The name

A *pertica* (Latin, said PER-ti-ka) was the measuring rod of the Roman land surveyors, the
*agrimensores*. They laid it end to end to measure a field one rod at a time. The library does the
same with a plan: it measures only the stretch an event touched, not the whole field again.

## What it does

A graph holds nodes. Each node has dependencies, a declared state (`idea`, `planned`,
`in progress`, `done-partial`, `done`), open needs and free-form fields. Its status is computed,
never written:

| Status | When |
| :--- | :--- |
| `done` | the state is done |
| `active` | the state is in progress; `active ahead:X` while dependency X is not finished |
| `blocked:X` | dependency X is neither done nor done-partial |
| `waiting:decision:x` | dependencies finished, but a need is still open |
| `ready` | dependencies finished, no open need |

Events change the graph: `state`, `need+`, `need-`, `add`, `edge`, `set`, `note` and `ref`.
`Graph.Step` folds a batch of events in, then re-evaluates the touched nodes and follows dependents
only where a node's finished bit flipped. Each step reports the status changes and how many nodes
it evaluated.

- **Proved each time.** Unless `Options.SkipVerify` is set, every step also runs the full pass. When
  the two differ, the step returns `ErrMismatch`. This catches a stale or corrupted snapshot.
- **Atomic.** A refused event (an unknown node, a cycle, a bad state, a field the caller's check
  refuses) leaves the graph exactly as it was before the batch.
- **Plan rules stay with the caller.** `Options.CheckFields` validates field values, and the score
  that ranks `Order` and `Frontier` is a `ScoreFunc` the caller supplies.
- **File formats.** The JSON forms match the reference evaluator's files: node objects
  (`program-dag.json`), one event per line (`dag-events.jsonl`) and status text per node
  (`dag-status.json`).

It uses only the standard library and needs Go 1.27.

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
	pertica.Event{Kind: pertica.EventState, Node: "schema", State: pertica.StateDone},
	pertica.Event{Kind: pertica.EventNeedOpen, Node: "api", Need: "decision:auth"},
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
ev, err := pertica.ParseEvent([]byte(`{"k":"state","node":"schema","state":"done","ev":"merged"}`))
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

The plan rules of the controller's planning graph live in the package `plan`. They cover the
`gain`, `effort` and `recurs` scales, counts, `units_done` ≤ `units`, classes, goals, the fields an
added node needs and the fields a set may replace. Wire them in with
`Options{Settable: plan.Settable, CheckFields: ...plan.Check(kind == pertica.EventAdd, fields)}`.

`plan` also holds the plan score of the reference (`program_dag.score`), with the same results:

- the score is `(gain + log2(1 + reach) + reuse + urgency) / cost`, rounded as Python's `round(x, 2)`;
- the reuse term comes from `consumers` and `recurs`, and the deadline term from `due`;
- cost is `effort`, scaled by `units` for a forge milestone (`units_from_forge`);
- the rank classes are survival, continuity and growth (`Tier`).

## Command line

`cmd/pertica` works on a planning folder of the reference evaluator, `dag_sparse.py`, and replaces
it:

```sh
go install github.com/plurano/pertica/cmd/pertica@latest
pertica run --dir planning           # fold new events, re-evaluate sparsely, verify, write
pertica ev --dir planning '{"k":"state","node":"A","state":"done","ev":"merged"}'
pertica status --dir planning --json # status and reach of every node, as JSON; writes nothing
pertica frontier --dir planning 10   # the ready nodes, ranked by class and plan score
pertica waiting --dir planning       # the open needs of the nodes not done, ranked
pertica selftest                     # the reference cases against a temporary folder
```

The folder holds three files:

| File | Content |
| :--- | :--- |
| `program-dag.json` | `{"id", "title", "groups", "nodes": [...]}` |
| `dag-events.jsonl` | one event per line, append-only |
| `dag-status.json` | `{"applied": <events folded>, "at": <time>, "status": {<id>: <status text>}}` |

- **`run`** folds the events after `applied` and re-evaluates sparsely. It then checks the result
  against a full pass. On a refused event or a mismatch it exits 1 and writes nothing. Otherwise it
  writes `program-dag.json` (only when events were folded) and `dag-status.json`.
- **`ev`** checks the events against the graph with the log's pending events folded in. It then
  appends them, each with a `ts`. A refused batch appends nothing.
- **History:** reading the log accepts the event form `ev` writes, plus the keys the reference
  accepted and ignored, as an allow-list per event kind. Today the list is one key: a `need-` may
  carry `node`, which is ignored because `need-` closes the need on every node that carries it.
  `ev` refuses that key in new events, so new history stays clean. A node may hold an empty ref
  list such as `"answers": []`, and it is kept on write.
- **`status --json`** prints one JSON document and writes nothing. It is for readers that would
  otherwise recompute statuses:

  - for every node, in file order: `id`, the `status` text, `kind`, the `finished` bit, `open` (the
    dependencies or needs the status names) and `reach`;
  - `totals` by kind;
  - `applied` and `pending` events.

  The statuses are a full pass over `program-dag.json`, so pending events are not in them. `reach`
  is the number of open nodes that depend on the node, directly or through other open nodes, as the
  plan score reads it. Done nodes are neither counted nor passed through.

  ```json
  {"id": "C", "status": "blocked:B", "kind": "blocked", "finished": false, "open": ["B"], "reach": 0}
  ```

- **Exit codes:** 0 done, 1 refused or failed, 2 usage.
- **Atomic writes:** every write goes to `<file>.new` first and is renamed over the file.

`run` prints the report of `dag_sparse.py run` line for line, with one difference: its transition
lines leave out the score column (`s=...`). To compare with the reference, drop `s=<score>` and the
padding after it from each transition line.

`frontier [N]` (default 20) and `waiting` print exactly what `dag_sparse.py frontier` and
`dag_sparse.py waiting` print, score column included. Like the reference, they read
`program-dag.json` only and count due dates from today. They rank nodes by:

1. class: a node takes the best class among the open nodes it unblocks;
2. score, highest first;
3. natural ID order;
4. file order, when all of these are equal.

The files are written the way the reference writes them, with Python's `json.dumps` formatting
(`indent=1` for the graph, `indent=0` for the status, `", "` and `": "` in event lines). Every key
keeps its place, and a value that did not change keeps its bytes. `cmd/pertica/testdata/parity`
holds the reference's own outputs on a synthetic folder, and a test replays them byte for byte.

The written files can still differ from the reference's in these ways:

- **Line endings.** pertica writes LF on every system. The reference writes CRLF on Windows.
- **Sorted lists.** pertica writes the dependencies of an added node in natural order, and every
  ref list as a sorted set. The reference keeps an added node's dependency order as given, and
  leaves a ref list it has not touched in the order it was read.
- **Event text.** In an event line, a non-ASCII character that was given escaped stays escaped. The
  reference writes it unescaped.
- **Duplicate-title guard.** `ev` does not port the reference's duplicate-title guard for added
  nodes (`dup_guard`).

## Tests

```sh
go test ./...
go test -race ./...
```

The tests port the reference evaluator's self-test: its transitions and its 12 refusals, refs kept
as sorted sets, 200 random events where the sparse result equals a full recompute, and a corrupted
snapshot that the next step catches.

## Licence

pertica is licensed under the [European Union Public Licence v. 1.2](LICENSE) (EUPL-1.2).
