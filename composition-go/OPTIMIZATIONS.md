# Go-only optimizations

Each change keeps the Go code a twin of the Rattle engine (see the last section of CONVENTIONS.md) and leaves difftest.sh byte-identical.

## Optimizations in the parse area

Packages: `syntax`, `interchange` and `cmd/compose`.
Numbers are from `pbench.sh` (in-process ms and MB per composition), for g500 / g200 / g500-nochecks.
Noise is about ±2%, and other agents shared the machine, so single steps are approximate.

| Step | g500 | g200 | g500-nochecks |
| --- | --- | --- | --- |
| Baseline | 329.9 ms, 161.6 MB | 94.2 ms, 58.8 MB | 220.3 ms, 144.7 MB |
| Final | 267.7 ms, 143.3 MB | 71.5 ms, 49.3 MB | 165.5 ms, 126.5 MB |

### Changes

1. `cmd/compose.run`: reads the call through `unsafe.String` over `line` instead of `string(line)`, as Rattle borrows `&line`.
   No value of the call keeps part of the text after `call` is dropped, so the memory can still become `room`.
   `runNormalize` does the same for the decoded schema, which the parser only interns.
   About -3.9 MB per g500 composition, and the copy of a 4 MB line.
2. `interchange.WriteSubgraph`: writes the schema through `unsafe.String` over the range of `schemas`, instead of copying it into a string first.
   About -4 MB per g500 composition.
3. `interchange.Encoded.Decode`: finds the next backslash with `strings.IndexByte` instead of a byte loop.
4. `interchange.Reader.Encoded` and `interchange.escape`: `skipPlain` steps over eight bytes at a time that are neither control characters, quotes nor backslashes,
   and lands on the first one that is (SWAR test plus trailing zeros).
   The byte loops remain for the byte found and the last seven bytes.
   Steps 1 to 4 together: -15 ms and -9 MB on g500, -16 ms on g500-nochecks.
5. `syntax.Printer.Definitions`: before each definition, `reserve` makes room for 4 KiB by doubling the capacity, as a Rattle `String` grows.
   `append` grows a long slice by only a quarter, so the subgraph schemas, which every subgraph's normalization appends to, were copied about four times as often.
   -7 MB per composition, about -10 ms on g500.
6. `syntax.complete`: the same doubling `reserve` for the AST tables that the pending lists move to (members, arguments, items, selections).
   -2.4 MB per composition; time within noise.
   The same for the direct appends to `Ast.Names` and `Ast.Directives` changed nothing, since those stay within their initial capacity, and was reverted.
7. `cmd/compose/default.pgo`: regenerated from fresh CPU profiles of the three benchmarks (60 iterations each, merged with `go tool pprof -proto`).
   -15 ms on g500, -4 ms on g200 and g500-nochecks, and 15,000 fewer allocations per g500 composition from better inlining.

### Tried without effect

- Doubling `reserve` for the direct appends to `Ast.Names` and `Ast.Directives` (see step 6).
- `GOGC=400` with a soft memory limit of 1 GiB: about -20 ms per composition in a benchmark loop, but no measurable change for one call in a fresh process, at 10 MB more peak memory on 500 subgraphs and twice the peak on files of many calls. Removed; the CLI uses Go's defaults.

## Optimizations: normalize and subgraph

Baseline (pbench, median of 3):
g500 327.5 ms, 161.6 MB, 443116 allocs;
g200 92.6 ms, 58.8 MB, 177255 allocs;
g500-nochecks 217.1 ms, 144.7 MB, 371968 allocs.

Final:
g500 317.6 ms, 149.4 MB, 408259 allocs;
g200 87.2 ms, 52.6 MB, 163448 allocs;
g500-nochecks 198.3 ms, 132.5 MB, 337111 allocs.
Times vary by about 5% between runs here because other agents share the machine;
the memory and allocation numbers are exact.

### Kept changes

- `normalize.(*Normalizer).PrintSchema` (finish.go): before printing, the shared schemas buffer doubles its capacity while less than an eighth of it is free.
  Go's `append` grows a large slice by only about a quarter, so the buffer was moved over and over as 500 subgraphs were added (`Printer.name`, `PrintString` and `pushIndented` together allocated about 17 MB per composition).
  Rust's `String` doubles, so this only brings the Go growth in line with Rattle's.
  CPU in `PrintSchema` went from 0.74 s to 0.46 s of the 30-call profile (about 2.5% of total time); about 4 MB less allocated per g500 composition.
- `PrintSchema`: `definitions` starts with room for every directive, then grows once by the dependencies, the schema and all types before they are added.
  This saves the repeated growth of a slice of large `Definition` values: about 2 MB per g500 composition.
- `PrintSchema`: `Out.SchemaSdl` shares the printer's output through `unsafe.String` instead of copying it, since that output is not changed again.
- `normalize.(*Normalizer).checkKey` and `provideFields` (keys.go): `parent` is passed by value rather than by pointer (`TypeDef` is `Copy` in Rattle).
  The pointer to the local copy that each recursive call passed moved that copy to the heap, once per key field.
  About 25,000 allocations and 1.5 MB less per g500 composition.

Together: -12.2 MB (-7.5%) and -35,000 allocations (-8%) per g500 composition, -6.2 MB (-10.5%) for g200, -12.2 MB (-8.4%) for g500-nochecks.

### Tried, not kept

- `SymMap.Push` starting a new key slice with room for four keys instead of growing through one, two and four:
  7,000 fewer allocations per composition, with no change in time or memory.
- `Normalizer.FindField` scanning one subslice of the fields so that the loop has no bounds checks: no measurable change.

## Optimizations in the merge area (`merge`, `supergraph`)

Baseline (pbench, before any change):
g500 329.6 ms 161.6 MB, g200 92.9 ms 58.8 MB, g500-nochecks 219.2 ms 144.7 MB.
Final:
g500 ~304 ms 145.4 MB, g200 ~87 ms 56.1 MB, g500-nochecks ~198 ms 128.5 MB.
Times were taken under load from other sessions;
an interleaved run of the original and this copy on g500 gave 313 ms against 302 ms (about 3%).

### Big flat vectors grow by doubling

`merge.reserve` and `supergraph.reserve` make room for `count` more elements by at least doubling the capacity,
as Rust's `Vec` does.
Go's `append` grows large slices by a quarter,
so the big vectors were allocated and copied about five times their final size.

- `Supergraph.AddInstance` (`Instances`), `Merger.AddInput` (`Inputs`), `Merger.addField` (`Fields`),
  `Merger.addType` (`Types`), `builder.configuration` (`configurations`),
  and `builder.printType` (the client's schema text).
- Saved 14.4 MB per composition on g500 (161.6 to 147.2), 1.9 MB on g200, 14.4 MB on g500-nochecks.
  Time within noise in pbench, about 3% faster in the interleaved run together with the changes below.

### `EntityInterfaces.InterfacesOf` iterates by position

`range e.interfaces.Values()` copied every 120-byte `mergedInterface` per object.
Indexing with `ValueAt` reads them in place.
Its CPU time went from 0.25 s to 0.11 s of a 10.5 s profile (about 1% of the total).

### `supergraph.Build` keeps the client's schema text

The client's printer has a buffer of its own that nothing changes again,
so `Schemas.Client` is an `unsafe.String` over it instead of a copy.
The router's text is still copied, because it is printed to `room`, the caller's reused input line.
Saved 1.8 MB per composition on g500 (147.2 to 145.4), 0.8 MB on g200.

### Tried and reverted

- `builder.takeBody` writing bodies into one reused byte buffer (offsets in `body`) instead of strings of their own:
  the bodies of implementing types stay until the end, so the shared buffer grew as large as all of them,
  and the result was 1.7 MB worse than plain strings.

## Optimizations in reach (`reachability`, `bitsets`, `resolvability`, `compose`)

Baseline (`pbench.sh`): g500 329.3 ms, 161.6 MB; g200 92.9 ms, 58.8 MB; g500-nochecks 220.3 ms, 144.7 MB.
Final: g500 309.5 ms, 156.1 MB; g200 83.1 ms, 57.9 MB; g500-nochecks 192.4 ms, 144.7 MB.
The machine was shared, so the time figures moved by up to 10% between runs with no change (g500-nochecks never runs this code and moved from 220 to 192 ms).
Only the memory figures are a clear result.

### Kept

### `bitsets.(*Sets).Add`: the store doubles its capacity when it grows

`append` grows a long slice by about a quarter at a time, so the store of sets allocated about five times its final size.
`Add` now grows it to twice its capacity (or to what it needs, if that is more), which is what a Rust `Vec` does.
The same sets are stored in the same places.
This affects `search.reached` in `reachability` and the graph's own sets that `resolvability` builds through `AddAmong` and `readType`.
Saved: 5.5 MB per composition at 500 subgraphs (161.6 to 156.1 MB, -3.4%), 0.9 MB at 200.
In isolation, `FindUnresolvable` on the g500 graph went from 5.56 MB to 2.44 MB per call and from about 88 ms to about 80 ms.

## Algorithm changes, made in Rattle first

These change what the code does, so they were made and proved in Rattle before being carried over; see `README.md`.

1. `reachability` `search.reach`: returns as soon as the visited sets it has united cover the new set.
2. `merge` `EntityInterfaces.InterfacesOf`: reads a lookup by object that `NewEntityInterfaces` builds once.
