// Composes the first call of a file with the TypeScript package and prints what that cost as JSON:
// node compose-once.mjs <calls.jsonl> [times]
// `first` is the first composition in the process. `best` is the fastest one, after the JIT has warmed up.
// Only the composition itself is measured: the subgraphs are parsed before, and the results aren't written anywhere.
import { readFileSync } from 'node:fs';
import { compose, parseSubgraphs } from './typescript-engine.mjs';

const [path, times = '1'] = process.argv.slice(2);
const call = JSON.parse(readFileSync(path, 'utf8').split('\n')[0]);
const runs = [];
for (let index = 0; index < Number(times); index += 1) {
  const subgraphs = parseSubgraphs(call);
  const cpuBefore = process.cpuUsage();
  const before = performance.now();
  const { errors, success } = compose(call, subgraphs);
  const wall = (performance.now() - before) / 1000;
  const { system, user } = process.cpuUsage(cpuBefore);
  if (!success) {
    throw errors[0];
  }
  runs.push({ cpu: (system + user) / 1e6, wall });
}
const best = runs.reduce((left, right) => (right.wall < left.wall ? right : left));
console.log(JSON.stringify({ best, first: runs[0] }));
