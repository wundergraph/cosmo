// Groups the differences between two engines by their nature:
// node classify.mjs <calls.jsonl> <expected.jsonl> <actual.jsonl> [group to show] [how many]
import { readFileSync } from 'node:fs';
import { comparable, differences } from './compare.mjs';

const [callsPath, expectedPath, actualPath, group, count = '5'] = process.argv.slice(2);
const read = (path) =>
  readFileSync(path, 'utf8')
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line));
const [calls, expected, actual] = [callsPath, expectedPath, actualPath].map(read);
if (expected.length !== calls.length || actual.length !== calls.length) {
  console.error(`${calls.length} calls, but ${expected.length} expected and ${actual.length} actual results`);
  process.exit(2);
}
const PATH_ERROR = /^The field "([^"]+)" is unresolvable at the following path/;
const isPathError = (error) => PATH_ERROR.test(error);
const unresolvable = (errors) =>
  [...new Set(errors.map((error) => /The field "([^"]+)" is defined/.exec(error)?.[1]))].sort().join();

function groupOf(wanted, given) {
  if (wanted.thrown !== undefined) {
    return `throws, ${given.success ? 'accepted' : 'rejected'}: ${wanted.thrown.replace(/"[^"]*"/g, '"…"').slice(0, 90)}`;
  }
  if (wanted.success !== given.success) {
    const errors = wanted.success ? given.errors : wanted.errors;
    return `${wanted.success ? 'only the engine rejects' : 'ONLY TYPESCRIPT REJECTS'}${errors.every(isPathError) ? ' (unresolvable)' : ''}`;
  }
  if (wanted.success) {
    return 'other output';
  }
  const [first, second] = [wanted.errors, given.errors];
  if (first.every(isPathError) && second.every(isPathError)) {
    return unresolvable(first) === unresolvable(second)
      ? 'same unresolvable fields, other paths'
      : 'other unresolvable fields';
  }
  if (first.some(isPathError) || second.some(isPathError)) {
    return 'unresolvable fields against other errors';
  }
  if (JSON.stringify([...first].sort()) === JSON.stringify([...second].sort())) {
    return 'other order of errors or other warnings';
  }
  return 'other errors';
}

const groups = new Map();
calls.forEach((call, index) => {
  let given;
  let found;
  try {
    given = comparable(actual[index]);
    found = differences(expected[index], given);
  } catch (error) {
    given = actual[index];
    found = [{ path: `invalid schema: ${error.message}` }];
  }
  if (found.length > 0) {
    const name = groupOf(expected[index], given);
    groups.set(name, [...(groups.get(name) ?? []), { call, found, number: index + 1 }]);
  }
});
for (const [name, members] of [...groups].sort(([, first], [, second]) => second.length - first.length)) {
  if (group === undefined) {
    console.log(
      `${String(members.length).padStart(6)}  ${name}  (line ${members
        .slice(0, 4)
        .map(({ number }) => number)
        .join(', ')})`,
    );
  } else if (name.includes(group)) {
    for (const { call, found, number } of members.slice(0, Number(count))) {
      console.log(`--- ${name}: line ${number}: ${call.test}`);
      for (const { path, expected, actual } of found.slice(0, 3)) {
        console.log(
          `${path}\n  expected ${JSON.stringify(expected)?.slice(0, 1500)}\n  actual   ${JSON.stringify(actual)?.slice(0, 1500)}`,
        );
      }
    }
  }
}
if (group === undefined) {
  console.log(`${calls.length} calls, ${[...groups.values()].reduce((sum, { length }) => sum + length, 0)} different`);
}
