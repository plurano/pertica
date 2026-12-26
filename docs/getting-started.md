<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# Getting started

This walkthrough installs `pertica`, sets up a three-node planning folder, runs
a baseline pass, appends a state change and folds that change sparsely.

## Prerequisites

`pertica` requires Go 1.27 ([`go.mod`](../go.mod)). There is no tagged release
yet, so `@latest` installs a pseudo-version from the default branch. The
library uses only the Go standard library; `cmd/pertica` adds one direct
dependency, `github.com/gofrs/flock`.

## 1. Install the command

```sh
go install github.com/plurano/pertica/cmd/pertica@latest
```

Ensure `$(go env GOPATH)/bin` (or `GOBIN`) is on your `PATH`.

## 2. Create a planning folder

Create a `planning` directory and write `planning/program-dag.json` with three
nodes (`schema` -> `api` -> `docs`):

```sh
mkdir -p planning
cat > planning/program-dag.json <<'EOF'
{"id":"demo","title":"Demo","groups":{},"nodes":[{"id":"schema","state":"in progress","deps":[]},{"id":"api","state":"planned","deps":["schema"]},{"id":"docs","state":"idea","deps":["api"]}]}
EOF
```

## 3. Compute the baseline snapshot

Run `pertica run` on the folder:

```sh
pertica run --dir planning
```

Output:

```text
events applied: 0; re-evaluated 3 of 3 nodes; baseline
totals: active 1, blocked 2
```

On the first run, `pertica` evaluates all three nodes and writes
`planning/dag-status.json`: `schema` is `active`, `api` is `blocked:schema` and
`docs` is `blocked:api`.

## 4. Record an event

Append an event that marks `schema` as `done`:

```sh
pertica ev --dir planning '{"k":"state","node":"schema","state":"done","ev":"merged"}'
```

Output:

```text
1 event(s) appended
```

`pertica ev` checks the event against the graph before appending one
timestamped JSON line to `planning/dag-events.jsonl`.

## 5. Fold the event sparsely

Run `pertica run` a second time:

```sh
pertica run --dir planning
```

Output:

```text
events applied: 1; re-evaluated 2 of 3 nodes; 2 transitions
  api   blocked:schema         -> ready
  schema active                 -> done
totals: blocked 1, done 1, ready 1
```

`pertica` applied 1 event and re-evaluated 2 of 3 nodes:

- `schema` moved from `active` to `done`, flipping its finished bit to true.
- Direct dependent `api` was queued and moved from `blocked:schema` to `ready`.
- Because `api` is still unfinished, `docs` stayed `blocked:api` and was not
  re-evaluated.
- Before writing `program-dag.json` and `dag-status.json`, `run` verified the
  sparse result against a full pass over all three nodes.

## Next steps

- Read the [Library guide](library.md) to embed `pertica.Graph` and
  `pertica/plan` in Go code.
- Read the [Command line guide](command-line.md) for `status --json`,
  `frontier` (which requires a `gain` field on the nodes it prints), `waiting`,
  `slack`, `forge`, `ledger`, `publish`, `snapshot` and `archive verify`.
