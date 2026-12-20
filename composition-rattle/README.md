# Composition in Rattle

A from-scratch engine for GraphQL federation composition,
meant to replace the algorithms of the TypeScript package in `composition/`.
It is written for [Rattle](https://github.com/anthropics/rattle) and shares no code with the package.

This is an experiment: nothing in Cosmo uses it yet.
It follows the package as of commit `2804f5a89`.
Later changes are missing, such as the support for `@cacheTag` on entities.

| Folder     | Contents                                                                                                                 |
| ---------- | ------------------------------------------------------------------------------------------------------------------------ |
| `engine/`  | The engine, as small crates                                                                                              |
| `harness/` | The comparison with the TypeScript package, the graph factory and the benchmark                                          |
| `corpus/`  | Every composition that the package's own tests run, recorded as 1,272 calls, and 11 small cases for rules that they miss |

## Performance

With resolvability checks, the package's default, on generated graphs:

| Subgraphs | Package: time, CPU, memory       | Engine: time, CPU, memory | Speedup     | Less CPU | Less memory |
| --------- | -------------------------------- | ------------------------- | ----------- | -------- | ----------- |
| 50        | 4.70 s, 6.72 s, 679 MB           | 0.016 s, 0.016 s, 9.1 MB  | 289x        | 99.8%    | 98.7%       |
| 100       | 30.8 s, 38.9 s, 3,244 MB         | 0.032 s, 0.032 s, 17.3 MB | 951x        | 99.9%    | 99.5%       |
| 200       | 287 s, 328 s, 16,011 MB          | 0.069 s, 0.068 s, 26.8 MB | 4,192x      | 99.98%   | 99.8%       |
| 500       | stopped after 600 s at 28,000 MB | 0.231 s, 0.229 s, 55.8 MB | over 2,500x |          |             |

Without them (`disableResolvabilityValidation`):

| Subgraphs | Package: time, CPU, memory | Engine: time, CPU, memory | Speedup | Less CPU | Less memory |
| --------- | -------------------------- | ------------------------- | ------- | -------- | ----------- |
| 50        | 0.63 s, 1.25 s, 190 MB     | 0.015 s, 0.015 s, 8.8 MB  | 42x     | 98.8%    | 95.4%       |
| 100       | 1.07 s, 2.13 s, 273 MB     | 0.029 s, 0.028 s, 16.9 MB | 37x     | 98.7%    | 93.8%       |
| 200       | 2.02 s, 3.53 s, 447 MB     | 0.058 s, 0.056 s, 26.1 MB | 35x     | 98.4%    | 94.2%       |
| 500       | 4.92 s, 8.44 s, 966 MB     | 0.145 s, 0.143 s, 51.4 MB | 34x     | 98.3%    | 94.7%       |

The goals were 20 times the speed, and 95% less CPU time and memory.
All are met with the checks wherever the package finishes.
Without the checks, memory misses its goal by up to 1.2 points at 100 subgraphs and more.

### Hardware and software

|           |                                                                                                   |
| --------- | ------------------------------------------------------------------------------------------------- |
| Machine   | Google Cloud `n4-standard-16`: 16 vCPUs (8 cores, 2 threads each), 62 GB of usable memory         |
| Processor | Intel Xeon Platinum 8581C at 2.10 GHz, 260 MB of L3 cache                                         |
| System    | Ubuntu 24.04, Linux 7.0                                                                           |
| Package   | Node 22.24.0 with a heap limit of 48 GB, built from commit `2804f5a89`                            |
| Engine    | Verified release build (`//cli:cli.o3`), Rattle commit `3237c1496bb7566637d2bacf51c67d8c984d4e56` |

### Method

- `harness/factory.mjs` generates the graphs from a fixed seed, so everyone measures the same ones.
  They are synthetic, with no schema of a real company in them.
  Their subgraphs share entities with single, compound and nested keys,
  and use `@requires`, `@provides`, `@override`, `@interfaceObject`, abstract types, authorization, tags and event-driven subgraphs.
  The input for 50, 100, 200 and 500 subgraphs is 0.4, 0.8, 1.6 and 4.1 MB of JSON.
- Both compose the same file on the same machine, one run at a time, with nothing else running.
- The engine is measured as a whole process: start, reading the JSON, parsing, composing, and writing the result to a file.
- For the package, time and CPU cover the composition call only, without starting Node or loading modules.
  That favors the package.
- Memory is the peak resident memory of the process, for both.
- The numbers are medians, of 10 runs for the engine and 3 for the package.
  The package had a single run wherever one takes over a minute (200 and 500 subgraphs with checks), and was stopped after 600 s.
- CPU time includes all threads. The engine has one, while Node also collects garbage and compiles on others.
- Each run of the package is a fresh process.
  Up to 100 subgraphs, and without checks up to 500, the benchmark also composes the same graph five times in one process and takes the best.
  Without checks, the engine is 27 to 30 times as fast as that.

`harness/benchmark-results.json` has the raw numbers.
To repeat them, build as below and run `python3 harness/benchmark.py --runs 3 --limit 600` on an idle machine, with Node 22 in `PATH`.

## Building

Rattle runs on x86-64 Linux only.
Clone it, build its compiler from source as its `rattle/README.md` describes (this takes hours),
and link the inner `rattle` directory here.

```sh
cd engine
ln -s /path/to/rattle/rattle rattle
bazel build //cli:cli.o3 //reprint   # checks all proofs, and builds the release binary
bazel-bin/cli/cli.o3 CALLS RESULTS   # one JSON call per line in, one result per line out
./build.sh                           # a build without proofs, for development
```

## Design

- **One syntax tree for all subgraphs.**
  It consists of flat vectors, with ranges in place of nested lists, and every name is a number.
- **Subgraphs are parsed and normalized one at a time,**
  so the parts of the tree that only normalization needs are reused for the next one.
- **The merged graph refers to what each subgraph declares** instead of copying it.
- **Resolvability is checked on states, not on paths.**
  A state is a type and the set of subgraphs at hand.
  It is fine if each field has a resolver after following all keys, and if the states below it are fine too.
  A state whose set is the union of sets that are fine needs no check.
  Paths are only computed to explain a failure.
- **The result is written while it is serialized,** so its JSON is never in memory as a whole.

## Checking correctness

Build the package first with `pnpm --filter @wundergraph/composition build`, and use Node 22 or later.

| Command, in `harness/`                                                       | What it checks                                                                             |
| ---------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------ |
| `node run-vitest.mjs`                                                        | The package's unmodified test suite, run against the engine                                |
| `node expected.mjs CALLS EXPECTED`, then `compare.mjs CALLS EXPECTED ACTUAL` | Each result, value by value                                                                |
| `node mutate.mjs SEED COUNT OUTPUT CALLS...`                                 | Makes random, mostly invalid variants of recorded calls                                    |
| `node classify.mjs CALLS EXPECTED ACTUAL`                                    | Groups the differences by their nature                                                     |
| `node oracle.mjs CALLS RESULTS`                                              | Whether each field that the engine calls unresolvable really is, judged from the SDL alone |
| `node compare-syntax.mjs COUNT CALLS...`                                     | The parser and printer against `graphql-js`                                                |

`vitest-exceptions.json` lists the tests that are expected to fail, with a reason for each group.

The last full run gave these results:

- 1,337 tests of the package's suite pass and 16 fail, all of them listed in the exceptions.
- Of the 1,272 recorded calls, 2 differ.
- The factory's graphs with 50, 100 and 200 subgraphs give the same result with checks, and those with 200 and 500 without them.
  There is no result of the package for 500 subgraphs with checks, so that one could not be compared.
- Of 3 calls with 50 subgraphs and contracts, 1 differs.
- Another 80 random valid graphs of 4 to 12 subgraphs give the same result.
- About 4.5% of 180,000 mutated calls differ.
  They were sorted into groups and samples of each were read, but not every call.
  In most of them the package throws, or names another path.
- The oracle agrees with all but 28 of about 18,700 errors on unresolvable fields.
  In those 28 the oracle is wrong, or the package reports the same error.
- Bugs planted in the engine are found by at least one of these sets, if they change any result.
  Some are only found by the mutated calls or by `corpus/cases.jsonl`, so run those too.

### What is proved

Rattle proves that every crate of the engine is memory safe.
For `scopes`, which combines the alternatives of `@requiresScopes`, it also proves the result:
merging by "or" grants access exactly when one side does, and merging by "and" exactly when both do.
The contracts are in `engine/scopes/src/lib.rt`.

Nothing else about composition is proved.
That the engine follows the federation rules rests on the comparisons above.
A verified program may still stop because of a panic, or for lack of memory or stack.

## Where the engine differs on purpose

These are examples, not a complete list.
In each of them the package crashes, accepts an invalid graph, rejects a valid one or drops information.

**The package throws, and the engine returns a composition error**

- A type that only an argument, an `implements` or the `schema` definition names is undefined.
- A `@key` has no `fields` argument.
- A `@composeDirective` has a name that isn't a string.
- The braces of a field set close too early.

**The package accepts an invalid graph**

- Some unresolvable fields aren't found, since the package stops at places that it has seen before with other subgraphs at hand.
- A `@provides` or `@requires` lacks a selection set, and an inline fragment follows.
- `@oneOf` on an input is only considered in the first subgraph, which can give a one-of input with a required field.

**The package rejects a valid graph**

- One subgraph returns an object where another returns an interface or union of it.

**The package drops something**

- The default value of a composed directive's argument, if it is an enum value written as a string.

**Both report an error, in other words**

- The engine may name another path to an unresolvable field, and reports the first error of a key's field set only.

**Both do this, although it looks wrong**

- The warning on an invalid `consumerInactiveThreshold` lacks its first part, because of an operator precedence mistake in the package.
- A field of an interface object isn't reachable if the concrete type has another key than the interface.

Neither checks the types of nested input values in a composed directive's arguments.
