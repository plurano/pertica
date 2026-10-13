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
