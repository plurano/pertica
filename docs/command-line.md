<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# Command line

`cmd/pertica` works on a planning folder of the reference evaluator,
`dag_sparse.py`, and replaces it:

```sh
go install github.com/plurano/pertica/cmd/pertica@latest
pertica run --dir planning             # fold, evaluate sparsely, verify, write
pertica ev --dir planning '{"k":"state","node":"A","state":"done"}'
pertica status --dir planning --json   # status and reach as JSON (read-only)
pertica snapshot --dir planning        # archive folded event-log prefix
pertica archive verify --dir planning  # verify segments vs dag-status.json
pertica frontier --dir planning 10     # ready nodes ranked by class and score
pertica waiting --dir planning         # open needs of unfinished nodes
pertica forge --dir planning           # forge issue states (--apply appends)
pertica slack --dir planning           # critical path and open-graph slack
pertica ledger --dir planning          # verified ledger answers (--apply)
pertica publish --dir planning --plan-filter filter.json --forge snapshot.json
pertica selftest                       # reference cases in a temporary folder
```

The folder holds three primary files (plus `dag-events.archive/` once folded
prefixes are archived):

| File | Content |
| :--- | :--- |
| `program-dag.json` | `{"id", "title", "groups", "nodes": [...]}` |
| `dag-events.jsonl` | one event per line, append-only |
| `dag-status.json` | `{"applied": <events folded>, "at": <time>, "status": {<id>: <status text>}}` |

## Subcommands

### `run`

`run` folds the events after `applied` and re-evaluates sparsely. It then
checks the result against a full pass. On a refused event or a mismatch it
exits 1 and writes nothing. Otherwise it writes `program-dag.json` (only when
events were folded) and `dag-status.json`, rotating the folded prefix into
`dag-events.archive/` when `dag-events.jsonl` grows past 128 MiB.

`program-dag.json` and `dag-events.jsonl` can each hold up to 256 MiB.
`dag-status.json` can hold up to 64 MiB. When a file it read is at 80 percent of
its limit or above, a command prints one warning per path to standard error
after it has released the folder lock. The exit code does not change.
If the rendered graph or status exceeds its limit, `run` writes neither file.

`run` prints the report of `dag_sparse.py run` line for line, with one
difference: its transition lines leave out the score column (`s=...`). To
compare with the reference, drop `s=<score>` and the padding after it from each
transition line.

### `ev`

`ev` checks the events against the graph with the log's pending events folded
in, one after the other, so an event sees the ones before it in the same call.
When no JSON arguments are passed on the command line, `ev` reads one JSON
event per line from standard input (up to 16 MiB). It then appends them, each
with a `ts`. A refused batch appends nothing. New events meet rules the log's
history may break, and folding that history stays valid:

- the plan's number and date fields (`gain`, `effort`, `consumers`, `recurs`,
  `units`, `units_done`, `due`) may not be set to `null`, and `due` (and
  `not_before`) must start with a date `YYYY-MM-DD` (`plan.CheckEntry`);
  numbers must be JSON numbers, as for every fold;
- `units_done` may not exceed `units` on the node the `set` leaves, so a `set`
  of `units_done` is held to the `units` an earlier event set;
- `state` `done` is refused while a dependency is open, unless the event
  carries `"override": "<reason>"`; the reason stays in the log;
- `state` `superseded` requires `"successor"` naming an existing node without
  cycles, and `"successor"` on any other state is refused; `state` `dropped`
  records withdrawn work; both closing states are closed for status (`closed`)
  and dependants are not held.

#### Checks and history

- **Checks:** a `ref` event's `checks` list names the checks that enforce a
  rule, and `run` and `ev` both refuse it on a node whose `kind` is not `rule`.
  Each value is `kind:name` with a kind from `lesson`, `wf`, `gi`, `hook`,
  `audit`, `unit`, `verify`, `ci`, `script` (`pertica.CheckKinds`). Names use
  allow-lists: `script` takes a path, `#` and a text part (letters, digits,
  single spaces, `. _ / @ + = : , -`); `ci` takes four non-empty `/`-separated
  parts; every other kind uses letters, digits and `. _ / @ + = : -` only. Like
  every ref list it folds into a sorted set
  ([`reference_test.go`](../reference_test.go), `TestChecksList*`).
- **History:** reading the log accepts the event form `ev` writes, plus the
  keys the reference accepted and ignored, as an allow-list per event kind.
  Today the list is one key: a `need-` may carry `node`, which is ignored
  because `need-` closes the need on every node that carries it. `ev` refuses
  that key in new events, so new history stays clean. A node may hold an empty
  ref list such as `"answers": []`, and it is kept on write.

### `status --json`

`status --json` prints one JSON document and writes nothing. It is for readers
that would otherwise recompute statuses:

- for every node, in file order: `id`, `state`, the `status` text, `kind`, the
  `finished` bit, `open` (the dependencies or needs the status names), `reach`,
  `closed_by` when a done closer finishes the node, and `successor` when
  superseded;
- `totals` by kind;
- `applied` and `pending` events, and `archived` events with their size in
  `archived_bytes`.

The statuses are a full pass over `program-dag.json`, so pending events are not
in them. `reach` counts the open nodes the node unblocks or closes, directly or
through other open nodes, as the plan score reads it. Declared and derived done
followers are neither counted nor passed through. Derived status text preserves
provenance, for example `done closed by:R+`; snapshots under earlier
`StatusRules` recompute in full.

```json
{
  "id": "C",
  "state": "planned",
  "status": "blocked:B",
  "kind": "blocked",
  "finished": false,
  "open": ["B"],
  "reach": 0
}
```

### `snapshot` and `archive verify`

`snapshot` moves the folded prefix of `dag-events.jsonl` into a numbered
segment (`000001.jsonl`, ...) under `dag-events.archive/`, keeps any unfolded
tail in `dag-events.jsonl`, and records the segment's event count, byte length
and SHA-256 digest in `dag-status.json`. `archive verify` checks every archived
segment on disk against `dag-status.json` and refuses unrecorded segment files.

### `frontier [N]` and `waiting`

`frontier [N]` (default 20) and `waiting` print what `dag_sparse.py frontier`
and `dag_sparse.py waiting` print, score column included. Like the reference,
they read `program-dag.json` only and count due dates from today.

`pertica frontier` needs `gain`, `effort`, `group` and `title` on each ready node
it prints, and only there; one that is missing fails the command, for example
with `node <id> has no gain`.

Both commands rank nodes by:

1. class: the best of the node's own class and the classes of the open nodes it
   unblocks; an open node with `rank_input: true` takes the best class of all
   open nodes; a parked node neither gives nor takes a class;
2. score, highest first;
3. natural ID order;
4. file order, when all of these are equal.

### `forge [--repos FILE] [--apply]`

`forge` reads each node's issue references from its `issues` field (free text or
a list of texts) and its `forge` reference list, whose entries are `owner/repo#N`,
and asks GitHub for their states. It proposes events, one JSON line each, then
a `# {...}` summary line:

| Counted issues done | Event |
| :--- | :--- |
| all of them | the node becomes `done`; only a `note` while a dependency is open, since `ev` would refuse the `done` |
| some of them | `set` with `units` and `units_done`; only a `note` when the node already has `units` that count something else |
| none of them | nothing |

- **Done:** an issue closed as completed (or closed before GitHub recorded a
  reason), or a merged pull request. An issue closed as `not_planned` or
  `duplicate`, and a pull request closed without merging (`unmerged`), are
  never done: the summary counts them by state (`closed_not_done`) and the node
  gets a note naming them. A close reason the forge does not know
  counts as a failed read of that repository (see Failures).
- **Reopened:** an issue reopened on a node that is done gives a note on that
  node, and the summary counts it (`reopened_on_done`).
- **Reference forms:** `owner/repo#N`, and bare `#N`. A bare `#N` belongs to
  the last `owner/repo` named before it in its `;`-separated segment (with or
  without its own `#N`), else to the node's `repo` field, or else the
  repository `--repos` names for its group
  (`{"default": "owner/repo", "groups": {"<group>": "owner/repo"}}`), or else
  `cordanaLLM/praetor`.
- **Soft words:** a soft word (`none`, `related`, `partial`, `only`, `covers`,
  `decision`) makes every reference of its `;`-separated segment not count.
- **Fetching:** only the referenced numbers are queried, over GitHub's GraphQL
  API, in batches of at most 50. One run reads at most 128 repositories, four at
  a time, and at most 2,048 numbers in each. A call has a timeout, and a
  transient error is tried up to three times. The token comes from
  `GITHUB_TOKEN` or `gh auth token` and is never printed.
- **Failures:** a repository that answers 404, or whose read fails after the
  retries, is skipped and named on stderr. The summary lists it under `missing`
  or `failed`, with the reason in `failed_reasons`. The run fails when at least
  one read failed and no repository could be read. A number GitHub does not
  return leaves its node without a proposal and is listed in `unknown_issues`.
- **Dry run by default:** `--apply` appends the events through the same path as
  `ev`.
- **Reruns:** after a successful `--apply`, a rerun with unchanged issue states
  proposes nothing, so `forge --apply` can run on a schedule. A dry run appends
  nothing, so the next one proposes the same events again. A done node stays done, matching units are left alone,
  and a note is skipped when the node's `next` field already holds it or its
  last forge note has the same counts. A changed count gives a new note.

### `ledger [--apply]`

`ledger` reads the answer ids of `answer-ledger.json` in the folder:
`{"answers": {"<id>": {"answer": "<text>", "at": "<ISO 8601 local time>"}}}`.
An answer `<base>-verified` counts for every node whose `answers` ref list
holds `<base>`:

| Listed answers verified | Event |
| :--- | :--- |
| all of them | the node becomes `done`, evidence `ledger <base>-verified, ...` |
| some of them | the node becomes `done-partial`; nothing when it already is |
| none of them | nothing |

- **Never moved:** a done node, a parked node and a roll-up node
  (`units_from_forge`, a `source` starting `forge-no-milestone:`, or an id
  `RP`, `RD`, `FC` or `GAP` with a number).
- **Queued:** a verified answer that no node lists is named under `queued` in
  the summary and gets no event.
- **Forge items:** `ledger` reads no forge; a node whose forge items close goes
  done through `forge`.
- **Refusals:** a ledger of another shape, an answer without the texts `answer`
  and `at`, a blank id or trailing data fails the run.
- **Open dependencies:** `ledger` proposes `done` even while a dependency of the
  node is open. `ledger --apply` then fails and appends nothing, since `ev`
  refuses that `done`. Finish the dependency first.
- **Dry run and reruns** work as in `forge`: `--apply` appends through the `ev`
  path, and after it a rerun with an unchanged ledger proposes nothing.

### `publish --plan-filter FILE --forge FILE [--repos FILE] [--json]`

`publish` projects the graph onto the forge as a dry run and writes nothing.
Every open node that is not parked, that the plan filter lets through and whose
repository it can name becomes a planned forge object:

- **Repository:** a `source` that is a milestone address
  (`https://github.com/<owner>/<repo>/milestone/<N>`),
  `forge-no-milestone:<owner>/<repo>` or `repo-state:<owner>/<repo>`; else an
  `owner/repo#N` in `issues` or the `forge` list; else the `--repos` group map.
  Any other source (`ledger:`, free text) names none. Without a
  source that names one, a node is listed as unplaced when nothing else does or
  when its references name more than one repository.
- **Kind:** a forge milestone node (`units_from_forge`), a
  `kind: "container"` node or a node whose `source` is a milestone address
  becomes a milestone, any other node an issue with a neutral body (title,
  `next`, reference lines).
- **Container deps:** the deps of a container are its members. A member joins
  the container's milestone when it is planned, sits in the same repository and
  becomes an issue. The container lists no other dep, and writes no reference
  line for one.
- **Other deps:** only planned deps count. In one repository the deps of any
  other milestone are listed as what it follows (`follows`), and the deps of an
  issue block it (`blocked_by`). A dep in another repository becomes a
  reference line.
- **Filter:** a JSON document of the form
  `{"nodes": {"<id>": {"publish": true|false, "reason": "<text>"}}}`.
  A node it refuses (with its reason) or does not list is never planned.
- **Snapshot:** a JSON document of repository items:

  ```json
  {
    "repos": {
      "<owner>/<repo>": {
        "issues": [{"n": 1, "m": null}],
        "prs": [],
        "milestones": [1]
      }
    }
  }
  ```

  An issue is carried, and its action is none, when one of its references is an
  item of the snapshot. A milestone is carried only when its source address
  names a milestone of the snapshot; an issue reference does not carry it. A
  carried issue under a container is an update
  until it sits in the container's milestone. Anything else is a create.
- **Refusals:** a filter or snapshot of another shape, unknown keys or trailing
  data fails the run.

### `slack [--json] [N]`

`slack` measures the critical path of the open graph and the slack of every
open node. It reads `program-dag.json` only and writes nothing:

- **Open graph:** every node neither done nor closed. A parked node is left
  out, and so is every open node that waits on it, directly or through another,
  listed as `blocked <id> by <dep>`.
- **Edges:** deps between open nodes; a done dep is met. A `helps` link is
  never an edge.
- **Duration:** the plan's cost term (`effort`, scaled for a forge milestone by
  its `units`), with a missing `effort` counted as 1.
- **Per node:** earliest start, latest start, slack (latest minus earliest),
  critical when the slack is 0. Rows are ranked by slack, then earliest start;
  `N` limits them.
- **Then:** the critical path length and one critical chain
  (`chain A > B > C`).
- **Refusals:** a node with a dep outside the graph gets one `refused` line and
  is left out, with its dependents blocked; the run goes on. A cycle refuses
  the run (exit 1).
- `--json` prints the same data as one JSON document.

### `selftest`

`selftest` runs the reference evaluator's transitions and refusals against a
temporary folder and exits 0 when every check passes.

## Folder safety and parity

- **Exit codes:** 0 done, 1 refused or failed, 2 usage.
- **Atomic writes:** a graph or status write goes to a temporary file of its
  own process (`<file>.<random>.new`) and is renamed over the file. `ev`
  appends to `dag-events.jsonl` (`O_APPEND`) and never rewrites it.
- **One writer at a time:** `ev`, `forge --apply`, `ledger --apply`, `snapshot`
  and `run` hold an exclusive lock on `dag-events.jsonl.lock` around their
  read, check and write. On Unix the lock is `flock(2)`, so `pertica`, Python's
  `fcntl.flock` and `flock(1)` exclude each other; on Windows it is
  `LockFileEx`. A writer waits at most 300 s for the lock, then fails and
  writes nothing. `status` and `archive verify` take the lock when the lock
  file exists and never create it.
- **Pinned history:** `dag-status.json` records `applied_bytes` and
  `applied_sha256`, the length and hash of the log prefix `run` folded. A log
  whose prefix changed afterwards is refused, with the line range named. A
  status without them, as the reference writes it, is accepted, and the next
  `run` adds them.

The files are written the way the reference writes them, with Python's
`json.dumps` formatting (`indent=1` for the graph, `indent=0` for the status,
`", "` and `": "` in event lines). Every key keeps its place, and a value that
did not change keeps its bytes.
[`cmd/pertica/testdata/parity`](../cmd/pertica/testdata/parity) holds the
reference's own outputs on a synthetic folder, and a test replays them byte for
byte.

The written files can still differ from the reference's in these ways:

- **Line endings.** `pertica` writes LF on every system. The reference writes
  CRLF on Windows.
- **Sorted lists.** `pertica` writes the dependencies of an added node in
  natural order, and every ref list as a sorted set. The reference keeps an
  added node's dependency order as given, and leaves a ref list it has not
  touched in the order it was read.
- **Event text.** In an event line, a non-ASCII character that was given
  escaped stays escaped. The reference writes it unescaped.
- **Duplicate-title guard.** `ev` does not port the reference's duplicate-title
  guard for added nodes (`dup_guard`).
