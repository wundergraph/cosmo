/*
Package astjson provides fast JSON parsing with optional arena allocation.

Arbitrary JSON may be parsed without creating structs or generating Go code.
Just parse JSON and get the required fields with Get* functions.

# Heap Mode vs Arena Mode

The library operates in two memory modes depending on whether an [arena.Arena]
is provided:

Heap mode (nil arena): All Value structs and their backing data are allocated
on the Go heap. The garbage collector tracks all references normally. Use
[Parse], [ParseBytes], or [Parser.Parse] / [Parser.ParseBytes] for this mode.
Parsed values remain valid until the next call to any Parse method on the same
Parser, or indefinitely when using the package-level convenience functions.

Arena mode (non-nil arena): By default, Value structs, string bytes and slice
backing arrays are allocated on the arena. [ParseWithArena], [ParseBytesWithArena],
[Parser.ParseWithArena] and [Parser.ParseBytesWithArena] copy the input so
the caller can release it immediately after parsing. Parsed values remain
valid until the arena is reset or released. Borrowed input must also remain
valid as described below.

Both modes use pooled heap slices for pending fields and array elements.
A parse may allocate scratch space when the pool is empty or a stack grows.
Completed containers have independent storage. The parser clears scratch
references before returning the slices to the pool, including on errors.

# GC Safety Invariant

By default, arena-allocated Values own their string data.

This is critical because the GC does not scan arena memory for pointers. If an
arena-allocated Value.s field pointed to a heap string's backing array, the GC
could collect that string (since it cannot see the reference in arena memory),
causing a use-after-free. The library prevents this by:

  - Copying the entire input string/bytes onto the arena before parsing, so all
    parsed substrings (number literals, string values, object keys) point into
    arena memory.
  - Copying string arguments onto the arena in value constructors like
    [StringValue], [IntValue], etc.
  - Copying object keys onto the arena in [Object.Set].

[ParseBytesWithArenaNoCopy], [Parser.ParseBytesWithArenaNoCopy] and
[Object.SetStableKey] explicitly borrow input bytes or keys. Keep the owner
reachable outside the arena and the data immutable until all uses finish,
including uses through other objects after a merge. For example, call
[runtime.KeepAlive] on the owner after the last use. Resetting the arena
invalidates its values as usual.

[RowDecoder.ParseBytesWithArenaNoCopy] borrows input in the same way.
Reuse or pool decoders. Call [RowDecoder.Reset] after the last use in each
request, even on errors. Matched arenas and layouts are retained until then.

When using heap mode (nil arena), all Values live on the heap where the GC can
see them, so heap string references are safe.

# Mixing Arena and Heap Values

The noscan property extends beyond string data to all pointer fields within
arena-allocated structs. Because arena buffers are raw []byte allocations, the
GC does not trace pointers to object and array storage, field values, or array
elements inside arena memory.

This means storing a heap-allocated *Value into an arena-allocated container is
unsafe if no other GC-visible reference to that heap Value exists. The GC may
collect the heap Value since it cannot see the reference in arena memory,
resulting in a use-after-free.

Affected APIs (when the container is arena-allocated and the value is
heap-allocated):

  - [Object.Set] / [Object.SetStableKey] / [Value.Set]: the value argument is stored directly.
  - [Value.SetArrayItem]: the value argument is stored directly.
  - [AppendToArray] / [Value.AppendArrayItems]: elements are stored directly.
  - [MergeValues] / [MergeValuesWithPath]: values from b may be stored in a.

Safe patterns:

  - All values from a single arena with any borrowed input kept alive.
  - All values on the heap (nil arena): always safe.
  - Package-level singletons (valueTrue, valueFalse, valueNull, [NullValue]):
    always safe because they are GC-visible global variables.
  - Using [DeepCopy] to copy a heap value onto the arena before storing it:
    always safe because the copy lives entirely in arena memory.

Unsafe pattern:

	arenaObj := ObjectValue(a)            // arena-allocated
	heapVal := StringValue(nil, "hello")  // heap-allocated
	arenaObj.Set(a, "key", heapVal)       // UNSAFE if heapVal has no other reference
	heapVal = nil                         // GC may now collect the heap Value

Safe pattern using DeepCopy:

	arenaObj := ObjectValue(a)
	heapVal := StringValue(nil, "hello")  // heap-allocated
	arenaObj.Set(a, "key", DeepCopy(a, heapVal))  // safe: copy lives in a
	heapVal = nil                                  // GC collects original, copy is in a

# Value Constructors

Use [StringValue], [IntValue], [FloatValue], [NumberValue], [TrueValue],
[FalseValue], [ObjectValue], and [ArrayValue] to create new values. These
accept an [arena.Arena] parameter: pass nil for heap allocation or a non-nil
arena for arena allocation. All string data is automatically copied onto the
arena when a non-nil arena is provided.

# Concurrency

[Parser], [Value], [Object], and [Scanner] cannot be used from concurrent
goroutines. Use per-goroutine instances.
[RowLayout] is safe for concurrent use. Use one [RowDecoder] per goroutine.
*/
package astjson
