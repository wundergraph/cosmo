// Runs the unmodified test suite of `composition` against the engine: node run-vitest.mjs
// Passes if exactly the tests in `vitest-exceptions.json` fail, which lists a reason for each group of them.
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const harness = import.meta.dirname;
const composition = join(harness, '../../composition');
const read = (path) => JSON.parse(readFileSync(path, 'utf8'));

const directory = mkdtempSync(join(tmpdir(), 'vitest-'));
const report = join(directory, 'report.json');
spawnSync(
  process.execPath,
  [
    join(composition, 'node_modules/vitest/vitest.mjs'),
    'run',
    '--config',
    join(harness, 'vitest.capture.config.mjs'),
    '--reporter=json',
    `--outputFile=${report}`,
  ],
  { cwd: composition, env: { ...process.env, ENGINE_SHIM: 'engine-shim.ts' }, stdio: 'ignore' },
);
const tests = read(report).testResults.flatMap(({ name, assertionResults }) =>
  assertionResults.map(({ fullName, status }) => ({ name: `${name.split('/tests/')[1]} > ${fullName}`, status })),
);
rmSync(directory, { recursive: true });

// Tests that never reach the engine say nothing about it.
const recorded = new Set(
  readFileSync(join(harness, '../corpus/tests.jsonl'), 'utf8')
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line).test.replaceAll(' > ', ' ')),
);
const usesEngine = ({ name }) => recorded.has(name.replaceAll(' > ', ' '));
const expected = new Set(read(join(harness, 'vitest-exceptions.json')).flatMap((group) => group.tests));
const failed = tests.filter(({ status }) => status === 'failed').map(({ name }) => name);
const passed = tests.filter(({ status }) => status === 'passed');
const unexpected = failed.filter((name) => !expected.has(name));
const fixed = [...expected].filter((name) => !failed.includes(name));
console.log({
  passed: passed.length,
  passedWithTheEngine: passed.filter(usesEngine).length,
  failed: failed.length,
  unexpected,
  fixed,
});
process.exitCode = unexpected.length || fixed.length ? 1 : 0;
