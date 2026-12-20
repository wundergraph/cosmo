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

[SPECIFICATION.md](SPECIFICATION.md) has the rules that the engine is proved to follow, and [What is proved](#what-is-proved) the limits of that.

## Performance

With resolvability checks, the package's default, on generated graphs:

| Subgraphs | Package: time, CPU, memory       | Engine: time, CPU, memory | Speedup     | Less CPU | Less memory |
| --------- | -------------------------------- | ------------------------- | ----------- | -------- | ----------- |
| 50        | 5.65 s, 7.95 s, 681 MB           | 0.019 s, 0.019 s, 9.0 MB  | 290x        | 99.8%    | 98.7%       |
| 100       | 35.4 s, 43.7 s, 3,281 MB         | 0.036 s, 0.036 s, 15.5 MB | 985x        | 99.9%    | 99.5%       |
| 200       | 297 s, 337 s, 16,382 MB          | 0.078 s, 0.077 s, 26.7 MB | 3,791x      | 99.98%   | 99.8%       |
| 500       | stopped after 600 s at 27,205 MB | 0.282 s, 0.279 s, 56.7 MB | over 2,100x |          |             |

Without them (`disableResolvabilityValidation`):

| Subgraphs | Package: time, CPU, memory | Engine: time, CPU, memory | Speedup | Less CPU | Less memory |
| --------- | -------------------------- | ------------------------- | ------- | -------- | ----------- |
| 50        | 0.71 s, 1.42 s, 187 MB     | 0.017 s, 0.017 s, 8.8 MB  | 42x     | 98.8%    | 95.3%       |
| 100       | 1.23 s, 2.42 s, 272 MB     | 0.034 s, 0.034 s, 15.1 MB | 36x     | 98.6%    | 94.4%       |
| 200       | 2.39 s, 4.50 s, 439 MB     | 0.066 s, 0.065 s, 26.0 MB | 36x     | 98.6%    | 94.1%       |
| 500       | 5.56 s, 9.31 s, 962 MB     | 0.171 s, 0.171 s, 50.4 MB | 32x     | 98.2%    | 94.8%       |

The goals were 20 times the speed, and 95% less CPU time and memory.
All are met with the checks wherever the package finishes.
Without the checks, memory misses its goal by up to 0.9 points at 100 subgraphs and more.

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
  Without checks, the engine is 27 to 28 times as fast as that.

`harness/benchmark-results.json` has the raw numbers.
[Reproducing the benchmarks](#reproducing-the-benchmarks) describes how to repeat them.

## Reproducing the benchmarks

Use an x86-64 Linux machine with AVX2; for comparable numbers, take an `n4-standard-16` on Google Cloud with Ubuntu 24.04.
Building Rattle's compiler needs 32 GB of memory, and so does the package, which used 28 GB on the largest graph before it was stopped.
We used 62 GB.
Allow at least 20 GB of disk.

1. Install the tools: a C compiler, Python 3, GNU `time`, Node 22 with pnpm, [rustup](https://rustup.rs),
   and [Bazelisk](https://bazel.build/install/bazelisk) under the name `bazel`.

   ```sh
   sudo apt install build-essential curl git python3 time
   corepack enable   # provides pnpm, once Node 22 is installed
   ```

2. Build Rattle's compiler from source.
   This took about three hours on our machine, and Rattle's documentation says four to six on 12 cores.
   It can be silent for an hour.

   ```sh
   git clone https://github.com/anthropics/rattle ~/rattle
   cd ~/rattle && git checkout 3237c1496bb7566637d2bacf51c67d8c984d4e56
   (cd antt && rustup target add x86_64-unknown-linux-musl)
   cd rattle && ./bootstrap.sh   # writes build/rattle
   ```

3. Build the package as of the commit that the engine follows. Run this in the root of this repository.

   ```sh
   git fetch origin 2804f5a89587d9d16f57dd1b238d0b5b7427b1b8
   git restore --source 2804f5a89587d9d16f57dd1b238d0b5b7427b1b8 composition
   pnpm install --frozen-lockfile --filter @wundergraph/composition...
   pnpm --filter @wundergraph/composition build
   ```

   `git restore composition` brings the current version back afterwards.

4. Build the engine. The first build also checks the proofs of Rattle's standard library, which takes a few minutes.

   ```sh
   cd composition-rattle/engine
   ln -s ~/rattle/rattle rattle
   bazel build //cli:cli.o3 //reprint
   bazel shutdown   # so that its server doesn't run during the benchmark
   ```

5. Try the setup with the smallest graph, which takes about a minute, and then run everything, which takes about 20.
   Nothing else should run on the machine meanwhile.

   ```sh
   cd ../harness
   python3 benchmark.py --sizes 50 --runs 1
   python3 benchmark.py --runs 3 --limit 600 --output results.json
   ```

The graphs are the same each time, so differences come from the machine.
Times of the engine at 50 subgraphs are close to the cost of starting a process, and vary the most.

To run the engine on other input, use `bazel-bin/cli/cli.o3 CALLS RESULTS` in `engine/`,
with one JSON call per line in, and one result per line out.
For development, `./build.sh` builds in seconds without checking proofs.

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
- **What decides about correctness is in small crates of its own,**
  which work on numbers and lists and know nothing about GraphQL.
  That keeps the proofs short, and the engine as fast as without them.
- **The result is written while it is serialized,** so its JSON is never in memory as a whole.

## Checking correctness

Set up the package and the engine first, with steps 1 to 4 [above](#reproducing-the-benchmarks).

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

The comparisons of mutated calls and random graphs with the package, and the oracle's count, are from before most proofs were added.
The engine of that time and the current one give identical results on 96,000 mutated calls,
all recorded ones, 40 random graphs and the four large ones.

### What is proved

Rattle proves that every crate of the engine is memory safe.
For the decisions below, it also proves that the result follows [the specification](SPECIFICATION.md):

| Crate                     | What its proof says                                                                                                                         |
| ------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| `reachability`, `bitsets` | The search finds a field without a resolver exactly if a query can reach one                                                                |
| `authorization`, `scopes` | A field lets in exactly those who meet every requirement that applies to it, from any subgraph                                              |
| `contracts`               | No visible part has an excluded tag, only included parts stay visible, and nothing is hidden without a reason                               |
| `merging`                 | Two types merge into one that allows exactly the right values, and arguments, input fields and enum values are kept or dropped by the rules |

The rest of composition isn't proved and rests on the comparisons above:

- the code that reads the facts for these crates from the subgraphs, and the code that uses their results,
- parsing, validating a single subgraph, default values, printing and the wording of errors.

To test the proofs, we planted 34 bugs in `reachability`, `authorization`, `contracts` and `merging`, and the build rejected 33.
The other one changed when a type without visible children is hidden, which the specification leaves open.
Some were rejected because a proof step no longer fits the code, which can also happen with a correct change.

The proofs don't cover termination.
A verified program may also stop because of a panic, or for lack of memory or stack.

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
