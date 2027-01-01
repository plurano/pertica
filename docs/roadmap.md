<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# Roadmap and status

## Current status

- **Library (`github.com/plurano/pertica`):** Works today on Go 1.27 with zero
  external dependencies. Supports sparse step evaluation (`Graph.Step`),
  full-pass verification, atomic rollback on refused events, derived `closes`
  completion, topological ordering, ready frontier ranking and reach counts.
- **Plan rules (`github.com/plurano/pertica/plan`):** Works today. Validates
  plan fields (`Check`, `CheckEntry`, `CheckUnits`) and computes reference
  plan scores and rank tiers (`Score`, `ScoreLifted`, `Tier`).
- **Command (`cmd/pertica`):** Works today with one direct dependency
  (`github.com/gofrs/flock`). Runs `run`, `ev`, `status --json`, `snapshot`,
  `archive verify`, `frontier`, `waiting`, `slack`, `forge`, `ledger`,
  `publish` and `selftest` on local JSON planning folders. Tests compare the
  `program-dag.json` that `run` writes, and the output of `frontier` and
  `waiting`, with the reference evaluator byte for byte. They compare
  `dag-status.json` as data, without its time and the two fields that only
  `pertica` writes. The report `run` prints leaves out the reference's score
  column.
- **Releases:** No Git tag or release exists yet; `@latest` resolves a Go
  pseudo-version from `main`. Release workflow automation
  ([`.github/workflows/release.yml`](../.github/workflows/release.yml)) stages
  signed draft artefacts once a `v*` tag is pushed.

## Recorded boundaries and revisit triggers

No unscheduled features are promised here. Open design boundaries and revisit
triggers are recorded in the [Architectural Decision Records](adr/README.md):

- **Local file store and size ceilings
  ([ADR-0001](adr/0001-append-only-event-log-under-file-lock.md)):** `pertica`
  runs without a server or database backend. Whole-file reads cap
  `program-dag.json` and `dag-events.jsonl` at 256 MiB each and `dag-status.json`
  at 64 MiB. `pertica snapshot` archives folded log prefixes into
  `dag-events.archive/`.
- **Ordered JSON codec revisit trigger
  ([ADR-0002](adr/0002-hand-written-ordered-json-for-byte-parity.md)):** Key
  order and untouched numeric text are preserved by an in-tree JSON layer while
  `encoding/json/v2` and `encoding/json/jsontext` remain behind
  `goexperiment.jsonv2` in Go 1.27. Rebuilding that layer is gated on
  `encoding/json/v2` reaching general availability without losing byte parity.
- **Stable CLI and library contract
  ([ADR-0003](adr/0003-hand-written-command-dispatch-and-contract.md)):** Public
  Go packages and CLI flags, outputs and exit codes (`0`, `1`, `2`) are
  append-only; breaking changes require a superseding ADR.
