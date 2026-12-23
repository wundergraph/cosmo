# What composition has to get right

This is the specification behind the proofs in `engine/`.
It covers three questions:

1. [Resolvability](#1-resolvability): is a graph accepted exactly if every field that a query can reach has a resolver?
2. [Authorization and contracts](#2-authorization-and-contracts): is every requirement kept, and does every excluded part stay hidden?
3. [Merging](#3-merging): do types, arguments, input fields and enum values combine so that clients and subgraphs both get what they expect?

Each section has the rules, the file that states them formally, what the proof leaves open,
and what we concluded where the sources are silent.

Everything else that composition does is not specified here and not proved.
That includes parsing, validating a single subgraph, choosing between descriptions, printing, and the wording of errors.
[The README](README.md#checking-correctness) describes how those are tested.

## Sources

| Source                                                                                        | Used for                                          | License    |
| --------------------------------------------------------------------------------------------- | ------------------------------------------------- | ---------- |
| `composition/` in this repository                                                             | The rules themselves, since the engine follows it | Apache-2.0 |
| Public documentation of federation, and the GraphQL specification, linked where they are used | Rules that the code leaves unclear                | Facts only |

No code was copied from any of them.
We didn't read or use code whose license doesn't allow it.

## What a proof means here

Rattle checks that a function's result meets its contract for every input, not only for tested ones.
Three limits apply:

- **The proofs say nothing about termination.**
  If a function returns, its result is right.
  It could also stop with a panic, for example when memory runs out.
- **The verified crates work on plain numbers and lists.**
  Unverified code reads those from the subgraphs and puts the results into the merged graph.
  A mistake there isn't caught by a proof, only by the tests.
- **The rules are ours.**
  A proof shows that the code follows this document, not that this document describes federation well.

## 1. Resolvability

Formal version: `engine/reachability/specs/Paths.antt`. Code: `engine/reachability/src/lib.rt`.

### Rules

A query starts at a field of a root type and goes down one step at a time.
A step leads from a type to one that a field of it returns, or from an interface or union to an object behind it.

- A subgraph **holds** the place at the end of a path if it can take the last step and is at hand just before it.
  For the first step, being able to take it is enough.
- A subgraph is **at hand** at an object if it holds the object, or if it can be entered from there.
- A subgraph can be **entered** from another one with a key that the first can provide and that the second can continue from.
  Any number of such moves may follow each other.
- A field is **resolved** at a place if a subgraph that is at hand there can resolve it.

A root field is fine if every field is resolved at every place that some subgraph holds below it.
The engine's search returns the first root field that isn't, and nothing exactly if all are.

That second part matters in both directions.
If the search accepts a graph, no query can reach a field without a resolver.
If it rejects one, such a path exists.

### What the directives change

These facts are read by unverified code in `engine/resolvability/src/routes.rs`:

- `@key(resolvable: false)`: the subgraph can provide the key, but can't be entered with it.
- A key whose fields are still `@external` in a subgraph after normalization can't be provided by it.
  Normalization marks the `@external` key fields of an entity extension as provided,
  unless the subgraph is event-driven, so such an extension can provide its key.
- `@interfaceObject`: its fields and keys count for every object behind the interface.
- A field that a subgraph only declares as part of an `@external` key has no resolver there.
- `@inaccessible` fields and objects aren't checked, since clients can't ask for them.

### Conclusions where the sources are silent

- **Chains of keys.**
  Federation's documentation doesn't say whether a query can go through several subgraphs to reach another.
  Cosmo's package allows it, and so do we.
- **Different return types.**
  If one subgraph returns an object and another an interface or union of it, each of them can be asked for the object.
  So the check looks at the objects, and each subgraph counts for those that it can return.
  This grouping is proved too, in `engine/reachability/specs/Collecting.antt`.
- **Root fields** count as resolved, because some subgraph defines each of them.
- **Root types as return types** aren't followed, since they have no data of their own.

## 2. Authorization and contracts

### Authorization

Formal version: `engine/authorization/specs/Lib.antt` and `engine/scopes/specs/Lib.antt`.

A requirement says whether a viewer has to be authenticated, and which scopes they need.
The scopes are alternatives, and within an alternative all scopes are needed.
No alternatives mean that no scopes are needed.

A field lets in exactly those viewers who meet all of these:

- each requirement that any subgraph puts on the field,
- each requirement on the field of an interface object that adds this field to the object,
- each requirement on a type that the field returns in any subgraph.

So a subgraph can't weaken what another one demands, and merging never demands more than that.
The whole chain is one theorem, `at_all` in `engine/authorization/proofs/Whole.antt`.

Subgraphs combine by "and".
That is what [Cosmo's documentation](https://cosmo-docs.wundergraph.com/federation/directives/requiresscopes) describes for `@requiresScopes`.
For `@authenticated`, "and" is the same as "if any subgraph says so".
Cosmo's documentation also says that a type's requirement applies to the fields that return it.

Not proved:

- The limit of 16 alternatives.
  If merging exceeds it, the crate names the field, the engine reports an error, and the theorem doesn't apply.
- `requiredScopesByOR` in the result, which says what would suffice if one subgraph's requirement were enough.
  It is for information.

### Contracts

Formal version: `engine/contracts/specs/Lib.antt`.

A contract has tags to include, tags to exclude, or both.
Includes come first, then excludes.

- **Nothing excluded stays visible.**
  No visible type has an excluded tag, and neither has a visible field, enum value, input field or argument of a visible type.
- **Only what is included stays visible,** when the contract has at least one tag to include.
  If a type has no included tag itself, each child of it that stays visible does.
  If it has one, its children stay without a tag of their own.
- **Nothing is hidden without a reason.**
  A child is only hidden if it was before, if it has an excluded tag, or if neither it nor its type has an included one.
  A type is only hidden if it was before, if it has an excluded tag, or if each of its children has such a reason.
- Tags stay as they are, and what was hidden stays hidden.

Conclusions:

- **Excludes win** over includes on the same element.
  [Cosmo's documentation](https://cosmo-docs.wundergraph.com/cli/schema-contracts/create) asks for disjoint sets of tags,
  so this only matters where a type and its child carry different ones.
- **A type without visible children** isn't always hidden.
  The package keeps it if a child without any tags was hidden by the includes and the rest by the excludes.
  Composition then fails because the type has no fields left, so nothing leaks, but the contract can't be built.
  The engine does the same.
  It would be better to hide the type.

Not proved: that a subgraph's tags all reach the merged graph.

## 3. Merging

Formal version: `engine/merging/specs/Lib.antt`. Code: `engine/merging/src/lib.rt`.

### Types

The rules are about the values that a type allows, at each level of its lists: `null`, a list, or a value of the named type.

- **For arguments and input fields**, the merged type allows exactly the values that both types allow.
  So clients can't send anything that a subgraph would reject, and can send everything that all accept.
- **For fields**, the merged type allows exactly the values that at least one of the types allows.
  So clients are ready for every answer, and aren't told to expect `null` if no subgraph returns it.
- **Two types can't be merged** exactly if each of them allows a value that the other doesn't.

`Int!` and `Int` become `Int!` for an argument and `Int` for a field.
The levels inside of lists follow the same rule, one level at a time.

Conclusions:

- **`[Int!]` and `[Int]!` are rejected.**
  A merged type would exist for both directions, `[Int!]!` for arguments and `[Int]` for fields,
  but the package rejects the pair, and the engine follows it.
- **For arguments and input fields, the order of the subgraphs can matter.**
  With `[Int!]`, `[Int]!` and `[Int!]!` in three subgraphs, the package and the engine accept four of the six orders.
  They compare each type with the result so far, and `[Int!]!` can be compared with everything.
  Whenever they accept, the merged type is the right one.

The proof covers one merge of two types.
The engine applies it once per subgraph.
Which named type a field gets if subgraphs return different ones isn't proved.

### Arguments, input fields and enum values

| Part                                         | Known to all subgraphs with the parent | Not known to all         |
| -------------------------------------------- | -------------------------------------- | ------------------------ |
| Argument or input field that nobody requires | Kept                                   | Dropped                  |
| Argument or input field that one requires    | Kept                                   | Error                    |
| Value of an enum that no input uses          | Kept                                   | Kept                     |
| Value of an enum that only inputs use        | Kept                                   | Dropped                  |
| Value of an enum that inputs and outputs use | Kept                                   | Error, if clients see it |

The proof shows that a kept argument or input field is known to every subgraph that gets it,
that a dropped one wasn't required by anyone,
that clients can't send an enum value that a subgraph doesn't know,
and that no value is dropped that a subgraph can return.

Conclusions:

- **An enum that nothing uses** keeps all its values.
- **Default values** are compared with the one in the first subgraph, and a different one is an error.
  If any subgraph has none, the merged graph has none either.
  No documentation that we read covers this, and it isn't proved.
