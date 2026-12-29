// Compares the engine's parser and printer with graphql-js on the SDL of recorded calls and on random mutations of it.
// node compare-syntax.mjs <mutations per document> <calls.jsonl>...
import { createRequire } from 'node:module';
import { readFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { randomSource } from './factory.mjs';

const require = createRequire(new URL('../../composition/package.json', import.meta.url));
const { parse, print } = require('graphql');
const [mutations, ...files] = process.argv.slice(2);

const documents = new Set();
for (const file of files) {
  for (const line of readFileSync(file, 'utf8').split('\n').filter(Boolean)) {
    for (const { sdl } of JSON.parse(line).subgraphs) {
      documents.add(sdl);
    }
  }
}
const fragments = [
  '"',
  '"""',
  '\\"""',
  '{',
  '}',
  '(',
  ')',
  '[',
  ']',
  '!',
  ':',
  '=',
  '|',
  '&',
  '@',
  '$',
  '.',
  '...',
  '\n',
  '\r\n',
  '\r',
  '\t  ',
  '\\',
  '\\u00e9',
  '\\u{1F600}',
  '\\uD83D\\uDE00',
  '\\uD83D',
  '\\n',
  'é',
  '😀',
  '\u0085',
  '\ufeff',
  "'",
  '0',
  '01',
  '-1.5e3',
  '1.',
  'true',
  'null',
  'type',
  'extend ',
  'on ',
  'repeatable',
  ' a',
  '""" x\n   y\n\n  z """',
  '"a\\tb"',
  'query Q($a: [Int!]! = 3) { a: b(c: $a) @d ... on X { y } ...F }',
  '\u0001',
];
const random = randomSource(7);
const pick = random.below;
const originals = [...documents];
for (const document of originals) {
  for (let index = 0; index < Number(mutations); index++) {
    let text = document;
    for (let edit = 0; edit <= pick(3); edit++) {
      const start = pick(text.length + 1);
      const end = Math.min(text.length, start + (pick(2) ? 0 : pick(12)));
      text = text.slice(0, start) + (pick(4) ? fragments[pick(fragments.length)] : '') + text.slice(end);
    }
    // Half of a surrogate pair can't be written to the engine's input.
    if (text.isWellFormed()) {
      documents.add(text);
    }
  }
}
const inputs = [...documents];
const engine = new URL('../engine/bazel-bin/reprint/reprint', import.meta.url).pathname;
const run = spawnSync(engine, { input: inputs.join('\0'), maxBuffer: 2 ** 31 });
if (run.status !== 0) {
  throw new Error(`The engine failed: ${run.signal ?? run.status} ${run.stderr}`);
}
const outputs = run.stdout.toString().split('\0');
let syntaxErrors = 0;
let differences = 0;
inputs.forEach((source, index) => {
  let expected;
  try {
    const document = parse(source, { noLocation: true });
    // The engine doesn't print operations and fragments.
    if (document.definitions.some(({ kind }) => kind === 'OperationDefinition' || kind === 'FragmentDefinition')) {
      expected = undefined;
    } else {
      expected = print(document);
    }
  } catch (error) {
    expected = error.message;
    syntaxErrors++;
  }
  if (expected === undefined ? outputs[index].startsWith('Syntax Error') : outputs[index] !== expected) {
    if (differences++ < 5) {
      console.log(
        JSON.stringify(
          { source: source.slice(0, 600), expected: expected?.slice(0, 600), actual: outputs[index].slice(0, 600) },
          null,
          1,
        ),
      );
    }
  }
});
console.log({ documents: inputs.length, syntaxErrors, differences });
process.exit(differences ? 1 : 0);
