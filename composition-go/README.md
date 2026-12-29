# Go twin of the Rattle engine

This module is a line-by-line Go translation of the Rattle engine in `../composition-rattle/engine`.
Rattle is the reference: a change is made there first, proved, and then made the same way here.
`CONVENTIONS.md` says how the code is translated and which Go-only optimizations are allowed; `OPTIMIZATIONS.md` lists those that were made.

## Checking that it is a twin

`difftest.sh <folder>` builds `cmd/compose`, runs it and the Rattle engine on every `*.jsonl` file of calls in the folder, and requires byte-identical results.
It caps the Go binary's memory, since a runaway test once exhausted the machine.

The twin gives the same results as the Rattle engine on 25,334 calls:

- the 1,272 recorded calls of the composition tests and the 11 hand-written cases;
- 24,000 random variations of those calls and of small generated graphs, from `../composition-rattle/harness/mutate.mjs`, most of them invalid in some way;
- the factory's graphs of 4 to 500 subgraphs, with and without resolvability checks, two more seeds, and graphs with contracts.

The proved kernels (`bitsets`, `scopes`, `contracts`, `merging`, `authorization`, `reachability`) carry each function's Rattle clauses as comments.
Their tests check every `ensures` clause against a reference written from the specifications, exhaustively over small inputs or on at least 10,000 random ones.

## Changes made in Rattle first

| Change | Where | Proof | Effect |
| --- | --- | --- | --- |
| `reach` stops looking at the sets visited before once those it has united cover the new set | `reachability` | The existing clauses, with a new proof for the early return | 500 subgraphs with checks: Rattle 0.264 to 0.226 s, Go 0.317 to 0.286 s |
| The entity interfaces of each object are found once, instead of scanning all interfaces for every object | `merge` | `merge` has no proofs; results are identical on all 25,334 calls | About 2% |

A third candidate, skipping visited sets that have more subgraphs than the new one, made Rattle slightly slower once `reach` stopped early, and was not kept.

## Performance

Measured as `../composition-rattle/harness/benchmark.py` measures, on a Google Cloud `n4-standard-16`: each engine's whole process, the median of 15 runs, both engines interleaved.
The TypeScript package's time and CPU cover the composition call alone.

| Subgraphs | Checks | TypeScript: time, CPU, memory | Rattle | Go | Go / Rattle | Go vs TypeScript: speed, less CPU, less memory |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | no | 0.55 s, 0.93 s, 283 MB | 0.018 s, 0.016 s, 8.8 MB | 0.023 s, 0.026 s, 11.5 MB | 1.31× | 24×, 97.3%, 95.9% |
| 50 | yes | 4.21 s, 6.00 s, 697 MB | 0.019 s, 0.016 s, 9.0 MB | 0.025 s, 0.027 s, 11.6 MB | 1.31× | 169×, 99.5%, 98.3% |
| 100 | no | 1.02 s, 1.80 s, 369 MB | 0.032 s, 0.029 s, 15.1 MB | 0.041 s, 0.043 s, 17.8 MB | 1.29× | 25×, 97.6%, 95.2% |
| 100 | yes | 26.8 s, 34.0 s, 2,986 MB | 0.034 s, 0.032 s, 15.5 MB | 0.045 s, 0.047 s, 18.4 MB | 1.32× | 599×, 99.9%, 99.4% |
| 200 | no | 1.79 s, 3.05 s, 541 MB | 0.060 s, 0.059 s, 26.0 MB | 0.080 s, 0.085 s, 31.4 MB | 1.32× | 22×, 97.2%, 94.2% |
| 200 | yes | 204 s, 238 s, 16,607 MB | 0.070 s, 0.068 s, 26.7 MB | 0.092 s, 0.097 s, 34.3 MB | 1.32× | 2,217×, 99.96%, 99.8% |
| 500 | no | 4.49 s, 7.76 s, 1,041 MB | 0.147 s, 0.145 s, 50.4 MB | 0.198 s, 0.221 s, 69.4 MB | 1.35× | 23×, 97.2%, 93.3% |
| 500 | yes | stopped after 600 s at 36,746 MB | 0.226 s, 0.225 s, 56.8 MB | 0.286 s, 0.309 s, 77.9 MB | 1.27× | over 2,000× |

The Go twin takes about 1.3 times as long as the Rattle engine and uses 1.2 to 1.4 times its memory.
What is left of the difference is Go's runtime: garbage collection on other threads, bounds checks, and tables that grow instead of being mapped at their final size.
