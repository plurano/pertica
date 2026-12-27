---
# SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
hide:
  - navigation
  - toc
---

<!-- markdownlint-disable MD013 MD033 MD041 -->

<div class="vx-hero" markdown>

<div class="vx-hero__intro" markdown>

# pertica

`pertica` is a Go library and command that keeps a dependency graph current by
re-evaluating only the nodes an event can reach. It serves Go programs and
scripts that hold a large task graph and record changes often.

[Get started](getting-started.md){ .md-button .md-button--primary }
[Library guide](library.md){ .md-button }

</div>

<div class="vx-hero__command" markdown>

Install and check it

```bash
go install github.com/plurano/pertica/cmd/pertica@latest
pertica selftest
```

</div>

</div>

**Current status:** The Go 1.27 library (`pertica`, `pertica/plan`) and
`cmd/pertica` command work today on local JSON planning folders; there is no
tagged release yet (`@latest` resolves a pseudo-version), and no server or
database backend. See the [roadmap](roadmap.md).

## Start here

<div class="vx-steps" markdown>

1. **Run your first plan.** Create `program-dag.json`, append an event and read
   the transition report in [Getting started](getting-started.md).
2. **Use the Go library.** Build an in-memory `Graph` and fold verified event
   batches in the [Library guide](library.md).
3. **Operate a plan folder.** Rank ready work, inspect critical-path slack and
   project forge states in the [Command line guide](command-line.md).
4. **Review timings and decisions.** Read [Performance](performance.md) and the
   [Architectural Decision Records](adr/README.md).

</div>

## What it does

<div class="grid cards" markdown>

- **[Sparse re-evaluation](library.md#what-it-does):** `Graph.Step` evaluates
  only touched nodes and dependents whose finished or closed state flipped.
- **[Verified atomic batches](library.md#what-it-does):** Every step checks its
  sparse result against a full pass by default and rolls back refused batches.
- **[Locked JSON folders](command-line.md#folder-safety-and-parity):**
  Under a cross-process file lock, `cmd/pertica` replaces `program-dag.json` and
  `dag-status.json` by rename and appends to `dag-events.jsonl`.
- **[Caller-supplied plan rules](library.md#plan-rules-and-scoring):** Package
  `pertica/plan` validates plan fields and scores ready work while keeping core
  graph rules independent of one workflow.

</div>

## How it works

`Graph.Step` folds an event batch in a transaction, evaluates touched nodes and
changed closures, and follows dependents only where completion changed. Unless
`Options.SkipVerify` is set, a full pass confirms the sparse result before
changes commit.

![Sparse re-evaluation flow](assets/flow.light.svg#only-light)
![Sparse re-evaluation flow](assets/flow.dark.svg#only-dark)
