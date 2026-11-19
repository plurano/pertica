# pertica

<!-- praetor:readme-governance:start -->
[![HISS Adopted][praetor-hiss-badge]][praetor-hiss-agents]

Praetor manages this repository's declared governance policy. This managed
block records adoption state; it is not a verification certificate.

**Verification**: `make verify-all` runs the repository's configured
verification cascade.

**HISS Audit**: `praetorctl audit` enforces policy, generated-surface
integrity, and the debt ratchet.

**Context Sync**: `praetorctl compile-context --verify` verifies every
generated agent context against `AGENTS.md`.

**Debt Baseline**: `.standards-baseline.json` anchors the debt ratchet at
4 recorded infractions; audit forbids growth.

[praetor-hiss-badge]: https://img.shields.io/badge/Standards-HISS%20Adopted%20(4%20baselined)-yellow
[praetor-hiss-agents]: https://github.com/plurano/pertica/blob/HEAD/AGENTS.md
<!-- praetor:readme-governance:end -->

pertica is a Go library that re-evaluates a dependency graph sparsely. Facts come in as events;
only the nodes the change can reach are re-evaluated, and the result equals a full recompute.

## The name

A *pertica* (Latin, said PER-ti-ka) was the measuring rod of the Roman land surveyors, the
*agrimensores*. They laid it end to end to measure a field one rod at a time. The library does the
same with a plan: it measures only the stretch an event touched, not the whole field again.

## What it does

A graph holds nodes. Each node has dependencies, a declared state (`idea`, `planned`,
`in progress`, `done-partial`, `done`, `dropped`, `superseded`), open needs and free-form fields. Its status is computed,
never written:

| Status | When |
| :--- | :--- |
| `done` | the state is done, or a declared done node closes it |
| `active` | the state is in progress; `active ahead:X` while dependency X is not finished |
| `blocked:X` | dependency X is neither done, done-partial nor closed by a done node |
| `waiting:decision:x` | dependencies finished, but a need is still open |
| `ready` | dependencies finished, no open need |
| `closed` | the state is dropped or superseded; dependants are not held |

Events change the graph: `state`, `need+`, `need-`, `add`, `edge`, `set`, `note` and `ref`.
`Graph.Step` folds a batch of events in, then re-evaluates the touched nodes and follows dependents
only where a node's finished bit flipped. Each step reports the status changes and how many nodes
it evaluated.

`R.closes = [F]` makes F's work complete while R's declared state is `done`.
`Graph.Status` reports F as `Done`, `Finished`, with `ClosedBy: [R]`; reopening R
restores F's own status. Open and `done-partial` closers have no effect, and an
independently done follower stays done. This changes no follower state and appends
no event. Multiple closers appear once each in natural order; derived completion
does not activate a follower's own closes list, so cycles cannot sustain closure.
While F is open, `Graph.Reach` counts F and what F reaches toward R's rank,
deduplicating shared paths and excluding the starting node. See
[`closes_test.go`](closes_test.go) for the completion, reopening and cycle cases.

- **Proved each time.** Unless `Options.SkipVerify` is set, every step also runs the full pass. When
  the two differ, the step returns `ErrMismatch`. This catches a stale or corrupted snapshot.
- **Atomic.** A refused event (an unknown node, a cycle, a bad state, a field the caller's check
  refuses) leaves the graph exactly as it was before the batch.
- **Plan rules stay with the caller.** `Options.CheckFields` validates field values, and the score
  that ranks `Order` and `Frontier` is a `ScoreFunc` the caller supplies.
- **File formats.** The JSON forms match the reference evaluator's files: node objects
  (`program-dag.json`), one event per line (`dag-events.jsonl`) and status text per node
  (`dag-status.json`).

The library uses only the standard library and needs Go 1.27. The `pertica` command adds
[gofrs/flock](https://github.com/gofrs/flock) (BSD-3-Clause) for the planning folder lock.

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

`no_deps` states why a node has no dependencies (for example, "first step of its goal" or "independent research"); it may be supplied on add and replaced by set, as a non-blank, single-line string without control characters of at most 240 bytes (`plan.MaxNoDepsBytes`). A node with dependencies needs no `no_deps` reason; absent or JSON null values remain valid.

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
pertica forge --dir planning         # issue states from the forge as proposed events (--apply to append)
pertica slack --dir planning         # critical path and slack of the open graph; writes nothing
pertica ledger --dir planning        # verified answers of answer-ledger.json as proposed events (--apply to append)
pertica publish --dir planning --plan-filter filter.json --forge snapshot.json  # the graph as planned forge objects; writes nothing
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
- **`ev`** checks the events against the graph with the log's pending events folded in, one after
  the other, so an event sees the ones before it in the same call. It then appends them, each with
  a `ts`. A refused batch appends nothing. New events meet three rules the log's history may break,
  and folding that history stays valid:

  - the fields the plan score reads (`gain`, `effort`, `consumers`, `recurs`, `units`,
    `units_done`, `due`) may not be set to `null`, and `due` must start with a date `YYYY-MM-DD`
    (`plan.CheckEntry`); numbers must be JSON numbers, as for every fold;
  - `units_done` may not exceed `units` on the node the `set` leaves, so a `set` of `units_done`
    is held to the `units` an earlier event set;
  - `state` `done` is refused while a dependency is open, unless the event carries
    `"override": "<reason>"`; the reason stays in the log;
  - `state` `superseded` requires `"successor"` naming an existing node without cycles, and
    `"successor"` on any other state is refused; `state` `dropped` records withdrawn work; both
    closing states are closed for status (`closed`) and dependants are not held.
- **Checks:** a `ref` event's `checks` list names the checks that enforce a rule, and `run` and
  `ev` both refuse it on a node whose `kind` is not `rule`. Each value is `kind:name` with a kind
  from `lesson`, `wf`, `gi`, `hook`, `audit`, `unit`, `verify`, `ci`, `script` (`pertica.CheckKinds`).
  Names use allow-lists: `script` takes a path, `#` and a text part (letters, digits, single spaces,
  `. _ / @ + = : , -`); `ci` takes four non-empty `/`-separated parts; every other kind uses letters,
  digits and `. _ / @ + = : -` only. Like every ref list it folds into a sorted set
  ([`reference_test.go`](reference_test.go), `TestChecksList*`).
- **History:** reading the log accepts the event form `ev` writes, plus the keys the reference
  accepted and ignored, as an allow-list per event kind. Today the list is one key: a `need-` may
  carry `node`, which is ignored because `need-` closes the need on every node that carries it.
  `ev` refuses that key in new events, so new history stays clean. A node may hold an empty ref
  list such as `"answers": []`, and it is kept on write.
- **`status --json`** prints one JSON document and writes nothing. It is for readers that would
  otherwise recompute statuses:

  - for every node, in file order: `id`, `state`, the `status` text, `kind`, the `finished` bit, `open` (the
    dependencies or needs the status names), `reach`, `closed_by` when a done
    closer finishes the node, and `successor` when superseded;
  - `totals` by kind;
  - `applied` and `pending` events.

  The statuses are a full pass over `program-dag.json`, so pending events are not in them. `reach`
  counts the open nodes the node unblocks or closes, directly or through other open
  nodes, as the plan score reads it. Declared and derived done followers are neither
  counted nor passed through. Derived status text preserves provenance, for example
  `done closed by:R+`; snapshots under earlier `StatusRules` recompute in full.

  ```json
  {"id": "C", "status": "blocked:B", "kind": "blocked", "finished": false, "open": ["B"], "reach": 0}
  ```

- **`forge [--repos FILE] [--apply]`** reads each node's issue references from its `issues` field
  (free text) and asks GitHub for their states. It proposes events, one JSON line each, then a
  `# {...}` summary line:

  | Counted issues done | Event |
  | :--- | :--- |
  | all of them | the node becomes `done`; only a `note` while a dependency is open, since `ev` would refuse the `done` |
  | some of them | `set` with `units` and `units_done`; only a `note` when the node already has `units` that count something else |
  | none of them | nothing |

  - **Done:** an issue closed as completed (or closed before GitHub recorded a reason), or a merged
    pull request. An issue closed as `not_planned` or `duplicate`, and a pull request closed without
    merging (`unmerged`), are never done: the summary counts them by state (`closed_not_done`) and
    the node gets a note naming them. A close reason the forge does not know fails the run.
  - **Reopened:** an issue reopened on a node that is done gives a note on that node, and the
    summary counts it (`reopened_on_done`).

  - **Reference forms:** `owner/repo#N`, and bare `#N`. A bare `#N` belongs to the last `owner/repo`
    named before it in its `;`-separated segment (with or without its own `#N`), else to the node's `repo`
    field, or else the repository `--repos` names for its group (`{"default": "owner/repo",
    "groups": {"<group>": "owner/repo"}}`), or else `cordanaLLM/praetor`.
  - **Soft words:** a soft word (`none`, `related`, `partial`, `only`, `covers`, `decision`) makes
    every reference of its `;`-separated segment not count.
  - **Fetching:** each repository is listed once (all issues, at most 100 pages of 100). Each call
    has a timeout. The token comes from `GITHUB_TOKEN` or `gh auth token` and is never printed.
  - **Failures:** a failed call fails the whole run. An issue the listing lacks leaves its node
    without a proposal, and the summary names it.
  - **Dry run by default:** `--apply` appends the events through the same path as `ev`.
  - **Reruns:** a rerun with unchanged issue states proposes nothing, so `forge` can run on a
    schedule. A done node stays done, matching units are left alone, and a note is skipped when the
    node's `next` field already holds it or its last forge note has the same counts. A changed count
    gives a new note.
- **`ledger [--apply]`** reads the answer ids of `answer-ledger.json` in the folder:
  `{"answers": {"<id>": {"answer": "<text>", "at": "<ISO 8601 local time>"}}}`. An answer
  `<base>-verified` counts for every node whose `answers` ref list holds `<base>`:

  | Listed answers verified | Event |
  | :--- | :--- |
  | all of them | the node becomes `done`, evidence `ledger <base>-verified, ...` |
  | some of them | the node becomes `done-partial`; nothing when it already is |
  | none of them | nothing |

  - **Never moved:** a done node, a parked node and a roll-up node (`units_from_forge`, a `source`
    starting `forge-no-milestone:`, or an id `RP`, `RD`, `FC` or `GAP` with a number).
  - **Queued:** a verified answer that no node lists is named under `queued` in the summary and
    gets no event.
  - **Forge items:** `ledger` reads no forge; a node whose forge items close goes done through
    `forge`.
  - **Refusals:** a ledger of another shape, an answer without the texts `answer` and `at`, a
    blank id or trailing data fails the run.
  - **Dry run and reruns** work as in `forge`: `--apply` appends through the `ev` path, and a rerun
    with an unchanged ledger proposes nothing.
- **`publish --plan-filter FILE --forge FILE [--repos FILE] [--json]`** projects the graph onto the
  forge as a dry run and writes nothing. Every open node that is not parked, that the plan filter
  lets through and whose repository it can name becomes a planned forge object:

  - **Repository:** a `source` that is a milestone address (`https://github.com/<owner>/<repo>/milestone/<N>`),
    `forge-no-milestone:<owner>/<repo>` or `repo-state:<owner>/<repo>`; else an `owner/repo#N` in
    `issues` or the `forge` list; else the `--repos` group map. Any other source (`ledger:`, free
    text) names none, and the node is listed as unplaced.
  - **Kind:** a forge milestone node (`units_from_forge`) or a `kind: "container"` node becomes a
    milestone, any other node an issue with a neutral body (title, `next`, reference lines).
  - **Deps:** a container's deps are its members and join its milestone. In one repository a
    milestone's deps are the milestones it follows and an issue's deps block it (`blocked_by`). A
    dep in another repository becomes a reference line.
  - **Filter:** `{"nodes": {"<id>": {"publish": true|false, "reason": "<text>"}}}`. A node it
    refuses (with its reason) or does not list is never planned.
  - **Snapshot:** `{"repos": {"<owner>/<repo>": {"issues": [{"n": N, "m": M|null}], "prs": [...],
    "milestones": [N]}}}`. A node is carried, and its action is none, when one of its references
    is an item of the snapshot, or for a milestone when its source address names a milestone of
    the snapshot. A carried issue under a container is an update until it sits in the container's
    milestone. Anything else is a create.
  - **Refusals:** a filter or snapshot of another shape, unknown keys or trailing data fails the run.
- **`slack [--json] [N]`** measures the critical path of the open graph and the slack of every
  open node. It reads `program-dag.json` only and writes nothing.

  - **Open graph:** every node not done. A parked node is left out, and so is every open node that
    waits on it, directly or through another, listed as `blocked <id> by <dep>`.
  - **Edges:** deps between open nodes; a done dep is met. A `helps` link is never an edge.
  - **Duration:** the plan's cost term (`effort`, scaled for a forge milestone by its `units`),
    with a missing `effort` counted as 1.
  - **Per node:** earliest start, latest start, slack (latest minus earliest), critical when the
    slack is 0. Rows are ranked by slack, then earliest start; `N` limits them.
  - **Then:** the critical path length and one critical chain (`chain A > B > C`).
  - **Refusals:** a node with a dep outside the graph gets one `refused` line and is left out,
    with its dependents blocked; the run goes on. A cycle refuses the run (exit 1).
  - `--json` prints the same data as one JSON document.
- **Exit codes:** 0 done, 1 refused or failed, 2 usage.
- **Atomic writes:** a graph or status write goes to a temporary file of its own process
  (`<file>.<random>.new`) and is renamed over the file. `ev` appends to `dag-events.jsonl`
  (`O_APPEND`) and never rewrites it.
- **One writer at a time:** `ev`, `forge --apply` and `run` hold an exclusive lock on
  `dag-events.jsonl.lock` around their read, check and write. On Unix the lock is `flock(2)`, so
  pertica, Python's `fcntl.flock` and `flock(1)` exclude each other; on Windows it is `LockFileEx`.
  A writer waits at most 300 s for the lock, then fails and writes nothing. `status` takes the
  lock when the lock file exists and never creates it.
- **Pinned history:** `dag-status.json` records `applied_bytes` and `applied_sha256`, the length
  and hash of the log prefix `run` folded. A log whose prefix changed afterwards is refused, with
  the line range named. A status without them, as the reference writes it, is accepted, and the
  next `run` adds them.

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

## Performance

Measured on 2026-10-13 on an Intel Core i9-12900K (16 cores, 24 threads), 31.7 GiB of memory,
Windows 11 Pro build 26300, go1.27.0 windows/amd64 and Python 3.14.0. The machine had been idle for
at least ten minutes. Every number below comes from the runs these commands start.

### Library

`BenchmarkStep` (`bench_test.go`) compares two ways of handling the same batch of events:

- **sparse**: `Graph.Step` with `SkipVerify`.
- **full**: fold the batch, then evaluate every node, as the reference's full pass does.

| Nodes | Events per batch | Sparse | Nodes evaluated (sparse) | Full | Sparse faster by | Allocations (sparse / full) |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1,000 | 1 | 2.8 µs | 0.9 | 96 µs | 34× | 12 / 518 |
| 1,000 | 10 | 22 µs | 13 | 121 µs | 5.4× | 84 / 693 |
| 1,000 | 100 | 285 µs | 127 | 312 µs | 1.1× | 818 / 1,422 |
| 10,000 | 1 | 1.5 µs | 0.9 | 1.54 ms | 1,000× | 12 / 4,709 |
| 10,000 | 10 | 17 µs | 10 | 1.59 ms | 91× | 70 / 5,145 |
| 10,000 | 100 | 249 µs | 131 | 1.95 ms | 7.8× | 701 / 5,593 |
| 100,000 | 1 | 1.6 µs | 0.9 | 37 ms | 23,000× | 12 / 47,989 |
| 100,000 | 10 | 18 µs | 9.5 | 37 ms | 2,100× | 66 / 48,070 |
| 100,000 | 100 | 218 µs | 109 | 39 ms | 180× | 632 / 48,572 |

A step costs what its events touch, not what the graph holds. Once a batch touches a large share of
a small graph, sparse and full converge (1,000 nodes, 100 events). A verified step (the default)
adds one full pass to the sparse cost.

### Command line against the reference

`dag_sparse.py run` and `pertica run` ran on copies of the same planning folders, written by
`TestWriteBenchFolders`. Each run folds one appended batch. The table gives the median wall time of
three runs per tool, each a whole process. The two reports were identical in every run.

| Nodes | Events per batch | `dag_sparse.py run` | `pertica run` |
| ---: | ---: | ---: | ---: |
| 1,000 | 1 | 87 ms | 94 ms |
| 1,000 | 10 | 110 ms | 92 ms |
| 1,000 | 100 | 217 ms | 101 ms |
| 10,000 | 1 | 140 ms | 431 ms |
| 10,000 | 10 | 1.5 s | 438 ms |
| 10,000 | 100 | 34 s | 438 ms |

- **The reference grows with edge edits.** It checks each dependency edit for cycles by recomputing
  reach over the whole graph, so at 10,000 nodes a batch with about 15 edits takes half a minute.
- **pertica's time is file handling.** pertica's run time does not grow with the batch. At 10,000
  nodes, 427 ms, 284 MB and 4.2 million allocations per run go to reading and writing
  `program-dag.json` (`BenchmarkRunFolder` with a CPU profile):
  - rendering the file takes about half;
  - parsing it takes about 40 %;
  - the step itself barely registers.
- **Where Python is faster:** a single event at 10,000 nodes. Python's C JSON parser and writer
  are quicker there.

### Reading and writing the graph file

The command used to tokenize every node four times on load and decode every value twice on write.
It now reads `program-dag.json` in one pass and encodes each value once. An unchanged value is
recognised by its text. The output is unchanged byte for byte.

`BenchmarkRunFolder` ran the commit before (1115cb1) and the commit after (3ac5702) alternately, ten
rounds each, on 2026-10-13 on the same machine. The operator was idle, but another session ran
tests. The table gives the median, with the range in brackets.

| Nodes | Events per batch | Time before | Time after | Bytes before / after | Allocations before / after |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1,000 | 1 | 72.7 ms (64–98) | 39.6 ms (36–47) | 28.7 / 12.6 MB | 418 k / 135 k |
| 1,000 | 100 | 72.9 ms (71–84) | 40.3 ms (37–66) | 29.2 / 13.2 MB | 423 k / 140 k |
| 10,000 | 1 | 412 ms (379–514) | 158 ms (139–189) | 284 / 124 MB | 4.18 M / 1.35 M |
| 10,000 | 100 | 405 ms (391–667) | 147 ms (140–184) | 284 / 125 MB | 4.18 M / 1.35 M |
| 50,000 | 1 | 2.44 s (2.20–2.99) | 725 ms (622–1,104) | 1,415 / 615 MB | 20.9 M / 6.7 M |
| 50,000 | 100 | 2.37 s (2.13–2.71) | 676 ms (627–810) | 1,416 / 615 MB | 20.9 M / 6.7 M |

At 10,000 nodes a run takes 2.6 times less time, 2.3 times fewer bytes and 3.1 times fewer
allocations than before. Each run still reads and writes the whole file, so the time grows with the
graph, not with the batch.

### The graphs and events

- **Graphs:** the generator `planGraph` is seeded, so runs repeat. It builds plan-shaped graphs:
  - most nodes have 0 to 3 dependencies, mostly on recent nodes, so chains form, up to 10 deep;
  - ten early hubs collect a quarter of all dependencies;
  - states, needs and plan fields are mixed.

  At 10,000 nodes it gives 11,105 edges, at most 3 dependencies per node, at most 314 dependents
  per node, and a longest chain of 10.
- **Events:** 60 % state changes, 15 % needs opened, 10 % needs closed and 15 % dependency edits.
  An edit adds an edge or drops one an earlier edit added, so the graph keeps its density
  (`TestBenchPoolKeepsDensity`). There are no add events, so the graph keeps its size.

To run them:

```sh
go test -run '^$' -bench BenchmarkStep -benchtime 1s .
PERTICA_BENCH_DIR=/tmp/bench go test -run TestWriteBenchFolders .
PERTICA_BENCH_DIR=/tmp/bench go test -run '^$' -bench BenchmarkRunFolder ./cmd/pertica
```

## Licence

pertica is licensed under the [European Union Public Licence v. 1.2](LICENSE) (EUPL-1.2).
