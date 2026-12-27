<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# Performance

Measured on 2026-10-13 on an Intel Core i9-12900K (16 cores, 24 threads),
31.7 GiB of memory, Windows 11 Pro build 26300, go1.27.0 windows/amd64 and
Python 3.14.0. The machine had been idle for at least ten minutes. Every number
below comes from the runs these commands start.

## Library

`BenchmarkStep` ([`bench_test.go`](../bench_test.go)) compares two ways of
handling the same batch of events:

- **sparse**: `Graph.Step` with `SkipVerify`.
- **full**: fold the batch, then evaluate every node, as the reference's full
  pass does.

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

A step costs what its events touch, not what the graph holds. Once a batch
touches a large share of a small graph, sparse and full converge (1,000 nodes,
100 events). A verified step (the default) adds one full pass to the sparse
cost.

## Command line against the reference

`dag_sparse.py run` and `pertica run` ran on copies of the same planning
folders, written by `TestWriteBenchFolders`. Each run folds one appended batch.
The table gives the median wall time of three runs per tool, each a whole
process. The two reports were identical in every run.

| Nodes | Events per batch | `dag_sparse.py run` | `pertica run` |
| ---: | ---: | ---: | ---: |
| 1,000 | 1 | 87 ms | 94 ms |
| 1,000 | 10 | 110 ms | 92 ms |
| 1,000 | 100 | 217 ms | 101 ms |
| 10,000 | 1 | 140 ms | 431 ms |
| 10,000 | 10 | 1.5 s | 438 ms |
| 10,000 | 100 | 34 s | 438 ms |

- **The reference grows with edge edits.** It checks each dependency edit for
  cycles by recomputing reach over the whole graph, so at 10,000 nodes a batch
  with about 15 edits takes half a minute.
- **`pertica`'s time is file handling.** `pertica`'s run time does not grow
  with the batch. At 10,000 nodes, 427 ms, 284 MB and 4.2 million allocations
  per run go to reading and writing `program-dag.json` (`BenchmarkRunFolder`
  with a CPU profile):
  - rendering the file takes about half;
  - parsing it takes about 40 %;
  - the step itself barely registers.
- **Where Python is faster:** a single event at 10,000 nodes. Python's C JSON
  parser and writer are quicker there.

## Reading and writing the graph file

The command used to tokenize every node four times on load and decode every
value twice on write. It now reads `program-dag.json` in one pass and encodes
each value once. An unchanged value is recognised by its text. The output is
unchanged byte for byte.

`BenchmarkRunFolder` ran the commit before (`1115cb1`) and the commit after
(`3ac5702`) alternately, ten rounds each, on 2026-10-13 on the same machine.
The operator was idle, but another session ran tests. The table gives the
median, with the range in brackets.

| Nodes | Events per batch | Time before | Time after | Bytes before / after | Allocations before / after |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1,000 | 1 | 72.7 ms (64–98) | 39.6 ms (36–47) | 28.7 / 12.6 MB | 418 k / 135 k |
| 1,000 | 100 | 72.9 ms (71–84) | 40.3 ms (37–66) | 29.2 / 13.2 MB | 423 k / 140 k |
| 10,000 | 1 | 412 ms (379–514) | 158 ms (139–189) | 284 / 124 MB | 4.18 M / 1.35 M |
| 10,000 | 100 | 405 ms (391–667) | 147 ms (140–184) | 284 / 125 MB | 4.18 M / 1.35 M |
| 50,000 | 1 | 2.44 s (2.20–2.99) | 725 ms (622–1,104) | 1,415 / 615 MB | 20.9 M / 6.7 M |
| 50,000 | 100 | 2.37 s (2.13–2.71) | 676 ms (627–810) | 1,416 / 615 MB | 20.9 M / 6.7 M |

At 10,000 nodes a run takes 2.6 times less time, 2.3 times fewer bytes and 3.1
times fewer allocations than before. Each run still reads and writes the whole
file, so the time grows with the graph, not with the batch.

## The graphs and events

- **Graphs:** the generator `planGraph` is seeded, so runs repeat. It builds
  plan-shaped graphs:
  - most nodes have 0 to 3 dependencies, mostly on recent nodes, so chains
    form, up to 10 deep;
  - ten early hubs collect a quarter of all dependencies;
  - states, needs and plan fields are mixed.

  At 10,000 nodes it gives 11,105 edges, at most 3 dependencies per node, at
  most 314 dependents per node, and a longest chain of 10.
- **Events:** 60 % state changes, 15 % needs opened, 10 % needs closed and
  15 % dependency edits. An edit adds an edge or drops one an earlier edit
  added, so the graph keeps its density (`TestBenchPoolKeepsDensity`). There
  are no add events, so the graph keeps its size.

To run the benchmarks:

```sh
go test -run '^$' -bench BenchmarkStep -benchtime 1s .
PERTICA_BENCH_DIR=/tmp/bench go test -run TestWriteBenchFolders .
PERTICA_BENCH_DIR=/tmp/bench \
  go test -run '^$' -bench BenchmarkRunFolder ./cmd/pertica
```
