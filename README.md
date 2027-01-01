<div align="center">

<picture>
  <source media="(max-width: 600px)" srcset="docs/assets/readme-phone.png">
  <img src="docs/assets/readme.png" width="100%" alt="pertica — measure only what changed. A Roman surveyor’s groma stands beside a single lit strip of land.">
</picture>

# pertica

`pertica` re-evaluates only the changed part of a dependency graph,
for Go programs and planning scripts.

[![Release: none yet](https://img.shields.io/badge/release-none_yet-94a3b8?style=for-the-badge&labelColor=111a35)](https://github.com/plurano/pertica/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/plurano/pertica/ci.yml?branch=main&label=CI&style=for-the-badge&labelColor=111a35)](https://github.com/plurano/pertica/actions/workflows/ci.yml)
[![Licence: EUPL-1.2](https://img.shields.io/badge/licence-EUPL--1.2-3b82f6?style=for-the-badge&labelColor=111a35)](LICENSE)

[Documentation](https://plurano.github.io/pertica/) | [Decisions](docs/adr/README.md) | [Contributing](CONTRIBUTING.md) | [Security](SECURITY.md)

</div>

It is a Go library and command: after an event, it re-evaluates only
reachable nodes, for Go programs and scripts that update a large task graph.

> **Status:** The Go 1.27 library (`pertica`, `pertica/plan`) and `cmd/pertica`
> command work today on local JSON planning folders. There is no tagged release
> yet (`@latest` resolves a pseudo-version), and no server or database backend.

## Why

Recomputing a large plan after one event wastes work that did not change.
`Graph.Step` evaluates only touched nodes and dependents whose completion bit
flipped. One event on 10,000 nodes took 1.5 µs with verification off and 1.54 ms
as a full pass ([measured 2026-10-13](docs/performance.md)). By default each step
also runs that full pass to verify its result, and rolls back on refusal.
`cmd/pertica` works on a folder of JSON files under a cross-process lock: it
replaces the graph and the status by rename and appends to the event log.

## Start

The command lands in `$(go env GOPATH)/bin`, or in `GOBIN` when you set it.
That folder must be on your `PATH`.

```sh
go install github.com/plurano/pertica/cmd/pertica@latest
mkdir -p planning
cat > planning/program-dag.json <<'EOF'
{"id":"demo","title":"Demo","groups":{},"nodes":[{"id":"schema","state":"in progress","deps":[]},{"id":"api","state":"planned","deps":["schema"]},{"id":"docs","state":"idea","deps":["api"]}]}
EOF
pertica run --dir planning
pertica ev --dir planning '{"k":"state","node":"schema","state":"done","ev":"merged"}'
pertica run --dir planning
```

The second `pertica run` prints:

```text
events applied: 1; re-evaluated 2 of 3 nodes; 2 transitions
  api   blocked:schema         -> ready
  schema active                 -> done
totals: blocked 1, done 1, ready 1
```

## How it works

```mermaid
%%{init: {'theme': 'base', 'themeVariables': {'fontFamily': 'ui-sans-serif, Segoe UI, Helvetica, Arial, sans-serif', 'fontSize': '15px', 'primaryColor': '#111a35', 'primaryTextColor': '#e2e8f0', 'primaryBorderColor': '#3b82f6', 'lineColor': '#3b82f6', 'edgeLabelBackground': '#111a35', 'tertiaryColor': '#0b1020'}}}%%
flowchart TD
  classDef input fill:#0b1020,stroke:#06b6d4,stroke-width:2px,color:#e2e8f0
  classDef step fill:#111a35,stroke:#3b82f6,stroke-width:2px,color:#e2e8f0
  classDef decide fill:#111a35,stroke:#8b5cf6,stroke-width:2px,color:#e2e8f0
  G["Stored graph<br/>nodes and snapshot"]:::input
  E["Event batch<br/>state, need, edge, set"]:::input
  A["Fold batch atomically<br/>roll back on bad event"]:::step
  S["Evaluate touched nodes<br/>and changed closures"]:::step
  D["Did finished or closed<br/>change on a node?"]:::decide
  K["No: keep stored status<br/>on its dependents"]:::step
  R["Yes: queue and evaluate<br/>its direct dependents"]:::step
  V["Verify against full pass<br/>return transitions"]:::step
  G --> A
  E --> A
  A --> S
  S --> D
  D --> K
  D --> R
  K --> V
  R --> V
```

## Documentation

| Page | What it answers |
| :--- | :--- |
| [Getting started](https://plurano.github.io/pertica/getting-started/) | How do I install `pertica`, create a plan folder and fold an event? |
| [Library](https://plurano.github.io/pertica/library/) | How do `Graph.Step`, node statuses, closures and `pertica/plan` work in Go? |
| [Command line](https://plurano.github.io/pertica/command-line/) | What does each `pertica` subcommand read, check and write on disk? |
| [Performance](https://plurano.github.io/pertica/performance/) | How do sparse steps and file folding compare with full passes? |
| [Development](https://plurano.github.io/pertica/development/) | How do I run the tests, benchmarks and verification checks? |
| [Decisions](https://plurano.github.io/pertica/adr/) | Why does `pertica` use a file lock, ordered JSON and custom CLI dispatch? |
| [Roadmap](https://plurano.github.io/pertica/roadmap/) | What works today and what recorded boundaries remain? |

## The name

A *pertica* (Latin, said PER-ti-ka) was the measuring rod of the Roman land
surveyors, the *agrimensores*. They laid it end to end to measure a field one
rod at a time. The library does the same with a plan: it measures only the
stretch an event touched, not the whole field again.

## Contribute

Read [CONTRIBUTING.md](CONTRIBUTING.md) for HISS rules and commit conventions,
and [docs/development.md](docs/development.md) for test and benchmark commands.
Run the repository gate before submitting changes:

```sh
make verify-all
```

## Licence

`pertica` is licensed under the
[European Union Public Licence v. 1.2](LICENSE) (EUPL-1.2). Bundled site fonts
under [`docs/assets/fonts/`](docs/assets/fonts/) are licensed under the
[SIL Open Font License 1.1](LICENSES/OFL-1.1.txt) (OFL-1.1).

## Further checks

[![Security](https://img.shields.io/github/actions/workflow/status/plurano/pertica/security.yml?branch=main&label=Security&style=for-the-badge&labelColor=111a35)](https://github.com/plurano/pertica/actions/workflows/security.yml)

## Governance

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
