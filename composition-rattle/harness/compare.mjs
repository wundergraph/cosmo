// Compares recorded results of the TypeScript package with those of the engine, value by value:
// node compare.mjs <calls.jsonl> <expected.jsonl> <actual.jsonl> [kinds, comma separated]
// The engine writes schemas as SDL. They are built and printed the way the TypeScript schemas are.
import { createReadStream } from 'node:fs';
import { createRequire } from 'node:module';
import { createInterface } from 'node:readline';
import { isDeepStrictEqual } from 'node:util';
import { schemaText } from './serialize.mjs';

const require = createRequire(new URL('../../composition/package.json', import.meta.url));
const { buildASTSchema, parse } = require('graphql');

const schemaOf = (sdl) =>
  sdl === null
    ? null
    : schemaText(
        buildASTSchema(parse(sdl, { noLocation: true }), {
          addInvalidExtensionOrphans: true,
          assumeValid: true,
          assumeValidSDL: true,
        }),
      );

// Object keys in alphabetical order, as in the recorded results.
export function comparable(result) {
  if (!result.success) {
    return result;
  }
  const output = { ...result };
  for (const key of ['schema', 'clientSchema']) {
    if (key in output) {
      output[key] = schemaOf(output[key]);
    }
  }
  if (output.subgraphs) {
    output.subgraphs = output.subgraphs.map((subgraph) => ({ ...subgraph, schema: schemaOf(subgraph.schema) }));
  }
  if (output.contracts) {
    output.contracts = output.contracts.map(({ name, result }) => ({ name, result: comparable(result) }));
  }
  return output;
}

export function differences(expected, actual, path = '') {
  if (isDeepStrictEqual(expected, actual)) {
    return [];
  }
  const isNested = (value) => value !== null && typeof value === 'object';
  if (!isNested(expected) || !isNested(actual) || Array.isArray(expected) !== Array.isArray(actual)) {
    return [{ path, expected, actual }];
  }
  const keys = new Set([...Object.keys(expected), ...Object.keys(actual)]);
  return [...keys].flatMap((key) => differences(expected[key], actual[key], `${path}/${key}`));
}

async function* lines(path) {
  yield* createInterface({ input: createReadStream(path), crlfDelay: Infinity });
}

if (import.meta.filename === process.argv[1]) {
  const [callsPath, expectedPath, actualPath, kinds] = process.argv.slice(2);
  const wanted = kinds?.split(',');
  const shown = Number(process.env.SHOW ?? 10);
  const [expectedLines, actualLines] = [lines(expectedPath), lines(actualPath)];
  let [compared, different, number] = [0, 0, 0];
  // A result missing or left over is an error, not a difference.
  const fail = (message) => {
    console.error(message);
    process.exit(2);
  };
  for await (const line of lines(callsPath)) {
    number += 1;
    const [expectedLine, actualLine] = [await expectedLines.next(), await actualLines.next()];
    if (expectedLine.done || actualLine.done) {
      fail(`line ${number}: the ${expectedLine.done ? 'expected' : 'actual'} results end early`);
    }
    const expected = JSON.parse(expectedLine.value);
    const call = JSON.parse(line);
    const raw = JSON.parse(actualLine.value);
    if (wanted && !wanted.includes(call.kind)) {
      continue;
    }
    compared += 1;
    let found;
    try {
      found = differences(expected, comparable(raw));
    } catch (error) {
      found = [{ path: `invalid schema: ${error.message}`, expected: '', actual: raw.schema }];
    }
    if (found.length === 0) {
      continue;
    }
    different += 1;
    if (different <= shown) {
      console.log(`--- line ${number}: ${call.test ?? ''}`);
      for (const { path, expected, actual } of found.slice(0, 4)) {
        console.log(
          `${path}\n  expected ${JSON.stringify(expected)?.slice(0, 900)}\n  actual   ${JSON.stringify(actual)?.slice(0, 900)}`,
        );
      }
    }
  }
  for (const [name, rest] of [
    ['expected', expectedLines],
    ['actual', actualLines],
  ]) {
    if (!(await rest.next()).done) {
      fail(`the ${name} results have more lines than the ${number} calls`);
    }
  }
  console.log(`${compared} compared, ${different} different`);
  process.exitCode = different ? 1 : 0;
}
