// Small graphs for rules that the recorded tests and the generated graphs hardly touch: node cases.mjs > cases.jsonl
const LINK =
  'extend schema @link(url: "https://specs.apollo.dev/federation/v2.7", import: ["@key", "@shareable", "@external", "@override", "@interfaceObject"])\n';
const cases = {
  'A union member that only a larger set of subgraphs returns has a field without a resolver': [
    'type Query { a: U u: U @shareable } union U = X type X { x: Int @shareable }',
    'type Query { u: U @shareable } union U = X | Y type X { x: Int @shareable } type Y { y: Int }',
    'type Y { z: Int }',
  ],
  'A union member that only a larger set of subgraphs returns has a resolver for each field': [
    'type Query { a: U u: U @shareable } union U = X type X { x: Int @shareable }',
    'type Query { u: U @shareable } union U = X | Y type X { x: Int @shareable } type Y @key(fields: "y") { y: Int }',
    'type Y @key(fields: "y") { y: Int z: Int }',
  ],
  'An interface object field is overridden in another interface object': [
    'type Query { i: I } interface I @key(fields: "id") { id: ID! } type X implements I @key(fields: "id") { id: ID! }',
    'type I @key(fields: "id") @interfaceObject { id: ID! f: Int }',
    'type I @key(fields: "id") @interfaceObject { id: ID! f: Int @override(from: "s1") }',
  ],
  'A field of an interface is overridden in one subgraph and external in the two others': [
    'type Query { x: X } interface N { f: Int } type X implements N @key(fields: "id") { id: ID! f: Int @external }',
    'interface N { f: Int } type X implements N @key(fields: "id") { id: ID! f: Int }',
    'interface N { f: Int } type X implements N @key(fields: "id") { id: ID! f: Int @external @override(from: "s1") }',
  ],
  'A key field is declared by two subgraphs without @shareable': [
    'type Query { x: X } type X @key(fields: "id") { id: ID! a: Int }',
    'type X @key(fields: "id") { id: ID! b: Int }',
  ],
  'A nested key field is declared by two subgraphs without @shareable': [
    'type Query { x: X } type X @key(fields: "o { id }") { o: O a: Int } type O { id: ID! }',
    'type X @key(fields: "o { id }") { o: O b: Int } type O { id: ID! }',
  ],
  'A key field of a key that is not resolvable is declared by two subgraphs without @shareable': [
    'type Query { x: X } type X @key(fields: "id", resolvable: false) { id: ID! }',
    'type Query { y: X } type X @key(fields: "id") { id: ID! b: Int }',
  ],
  'A key field of an interface is declared by two subgraphs without @shareable': [
    'type Query { i: I } interface I @key(fields: "id") { id: ID! } type X implements I @key(fields: "id") { id: ID! }',
    'type I @key(fields: "id") @interfaceObject { id: ID! b: Int }',
  ],
  'The only subgraph that returns an entity declares one field of its key as external': [
    'type Query { x: X } type X @key(fields: "a id") { a: Int id: ID! @external c: Int }',
    'type X @key(fields: "a id") { a: Int id: ID! b: Int }',
  ],
  'An entity whose key has an external field is the only member of a union': [
    'type Query { m: M x: X } union M = X type X @key(fields: "a id") { a: Int id: ID! @external c: Int }',
    'type X @key(fields: "a id") { a: Int id: ID! b: Int }',
  ],
  'Two subgraphs extend an entity whose key has an external field in the subgraph that returns it': [
    'type Query { x: X } type X @key(fields: "a id") { a: Int id: ID! @external c: Int }',
    'type X @key(fields: "a id") { a: Int id: ID! b: Int }',
    'type X @key(fields: "a id") { a: Int id: ID! d: Int }',
  ],
};
for (const [test, sdls] of Object.entries(cases)) {
  const subgraphs = sdls.map((sdl, index) => ({ name: `s${index}`, sdl: LINK + sdl, url: `http://s${index}` }));
  console.log(JSON.stringify({ kind: 'federate', subgraphs, test }));
}
