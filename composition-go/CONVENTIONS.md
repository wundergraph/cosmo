# The Go twin of the Rattle engine

This module is a line-by-line twin of the Rattle engine in `../composition-rattle/engine`.
The Rattle engine is the reference: its proved kernels say what is right, and the Go code must give byte-identical output for every input.
A change is made in Rattle first, proved there, and then made the same way here.
So the Go code follows the Rattle code's structure exactly, even where Go would usually do something else, because a reviewer has to be able to put both side by side.

## Layout

- One Go package per Rattle crate, with the same name, in a folder of that name: `syntax`, `messages`, `subgraph`, `normalize`, `merge`, `supergraph`, `resolvability`, `compose`, `interchange`, and the proved kernels `bitsets`, `scopes`, `contracts`, `merging`, `authorization`, `reachability`.
  The CLI is `cmd/compose`.
  The crate `lists` has no code and no twin.
- One Go file per Rattle file, with the same base name: `parser.rs` becomes `parser.go`, `lib.rs` or `lib.rt` becomes `lib.go`.
  A Rattle submodule (`pub mod ast;`) is a file of the same package; module paths such as `crate::ast::Span` become plain `Span`.
- Items stay in the same order as in the Rattle file.
- Every comment is carried over with its words unchanged, as `//`; a doc comment stays above the item it documents.

## Names

- `snake_case` becomes `camelCase`, with the same words in the same order: `merge_types` becomes `mergeTypes`.
- Anything `pub` (including `pub(crate)` used from another crate) is exported: `MergeTypes`.
  Anything used only inside its crate stays unexported.
  When in doubt, export: other packages are translated in parallel and rely on this rule to guess names.
- Types, enum variants and fields keep their names: `struct Span { start, end }` becomes `type Span struct { Start, End uint32 }`.
  Fields are exported whenever the struct is used outside its crate.
- Constants: `KNOWN_DIRECTIVES_END` becomes `KnownDirectivesEnd` (exported) or `knownDirectivesEnd`.
- A name that is a Go keyword or clashes gets a trailing underscore: `type` becomes `type_`, `range` becomes `range_`.
- Initialisms follow Go: `id` becomes `ID` only in the exported position of a word, as in `NodeID`; keep `Sym` as `Sym`.

## Types

| Rattle | Go |
| --- | --- |
| `u8`, `u16`, `u32`, `u64`, `i32`, `i64` | `uint8`, `uint16`, `uint32`, `uint64`, `int32`, `int64` |
| `usize`, `isize` | `int` |
| `f64` | `float64` |
| `bool`, `char` | `bool`, `rune` |
| `&str`, `String` | `string` (use `[]byte` or `strings.Builder` only where the Rattle code builds text in place, such as a printer's output) |
| `Vec<T>`, `&[T]`, `&mut [T]`, `[T; N]` | `[]T` (arrays stay arrays: `[N]T`) |
| `Box<T>` | `*T` or `T` |
| `struct` | `struct`; `#[derive(Copy)]` structs are passed by value, others by pointer |
| `enum` without data | `type X uint8` with `const ( XFirst X = iota; XSecond … )` in the same order; the constant is the type name plus the variant: `KindObject` |
| `enum` with data | one struct: a `Kind` field of such a `uint8` type, plus one field per payload, shared where variants carry the same type. `Value::Int(Sym)` becomes `Value{Kind: ValueInt, Sym: s}`. Never interfaces. |
| `Option<T>` | for a return: `(T, bool)`; for a field or parameter: `T` plus `HasT bool`, or `*T` if the Rattle code moves a large value |
| `Result<T, E>` | return `(T, E, bool)`: the value, the failure, and `true` for `Ok` |
| `impl Iterator<Item = X>` | `iter.Seq[X]` or `iter.Seq2` |
| `Box<dyn Write>` | `io.Writer` behind a `*bufio.Writer` |
| Closures | Go closures |
| Methods in `impl X` | methods on `X`: a pointer receiver if the method takes `&mut self` or the struct is not `Copy`, else a value receiver |
| `impl Default`, `fn new()` | `func NewX() X` or `func NewX() *X` |

## Behaviour that must match exactly

- **No maps.** The Rattle code has none; its tables are slices indexed by numbers, and its own hash tables (the interner) are written out by hand. Translate those by hand too, with the same hash function and probing, so that symbol numbers and every iteration order are the same.
- **No goroutines.** The engine is single-threaded.
- **Sorting is stable** in Rust: `sort_by` and `sort_by_key` become `slices.SortStableFunc`. `sort_unstable*` would become `slices.SortFunc`.
- `retain` becomes `slices.DeleteFunc` with the condition negated; `dedup` becomes `slices.Compact`.
- Integers wrap the same way: `wrapping_mul` is plain `*` on the same width; `rotate_left` is `bits.RotateLeft64`; `checked_*` and `saturating_*` are written out.
- Text is UTF-8 and indexed by bytes in both languages. `chars()` becomes `for _, r := range s` (the input is valid UTF-8). `is_ascii_digit` and the like are byte tests; translate `char::is_alphanumeric` and other Unicode predicates with `unicode.IsLetter`/`unicode.IsDigit` only if the Rattle code uses the Unicode ones.
- `text.parse::<f64>()` becomes `strconv.ParseFloat(text, 64)`; where Rust's and Go's accepted syntax could differ for the inputs at hand, comment on it.
- Number formatting must give the same digits as the Rattle code; translate its formatting code rather than reaching for `fmt`.
- `panic!`, `assert!`, `unreachable!`, `.unwrap()` and `.expect(m)` become `panic` with the same message.
- `roomy()` (a table of the whole graph) becomes `syntax.Roomy[T]()`, the same capacity in bytes.
- `Vec::with_capacity(n)` becomes `make([]T, 0, n)`.

## Proved kernels

The kernels (`.rt` files) carry `requires` and `ensures` clauses.
Translate the code, and above each function put its clauses verbatim as a comment that starts with `// Rattle proves:`.
Their `_test.go` files check those clauses on many values, so a translation slip shows as a failed test.

## Style

- Go 1.27: `min`, `max`, `for i := range n`, `slices`, `strings.Builder`, `iter`.
- `gofmt` and `go vet` clean.
- No new abstractions, configuration or error handling the Rattle code doesn't have.

## Optimizing the Go code

The Go code may be made faster than a literal translation, but only in ways that keep it a twin.
A change to what the engine computes, or to the algorithm that computes it, is made in Rattle first and proved there.

Allowed without a change in Rattle:

- Bounds-check elimination, loop forms and inlining, with the same iterations and the same early exits.
- Fewer allocations: reusing buffers, giving slices their final capacity, building text in a byte buffer, `unsafe.String` over bytes that are never changed again, keeping values instead of pointers.
- Changing a Go representation that Rattle has no counterpart for, such as how an `Option` or an enum is laid out, as long as each Rattle function still has one Go function.
- Runtime settings: `GOGC`, the memory limit and profile-guided optimization (`cmd/compose/default.pgo`).

Not allowed: skipping work that Rattle does, caching results across calls that Rattle recomputes, changing an iteration order, or merging and splitting functions so that they no longer line up.

Every change must leave `difftest.sh` byte-identical on all inputs, and is listed in `OPTIMIZATIONS.md` with the function, what changed and what it saved.
