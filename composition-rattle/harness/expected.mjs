// Usage: node expected.mjs <calls.jsonl> <expected.jsonl> [calls per process] [processes]
// The package keeps state between calls (shared directive definitions), so each process runs few calls.
import { spawn } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const self = fileURLToPath(import.meta.url);

if (process.argv[2] === '--child') {
  const { run } = await import('./typescript-engine.mjs');
  const calls = JSON.parse(readFileSync(0, 'utf8'));
  process.stdout.write(calls.map((call) => JSON.stringify(run(call))).join('\n') + '\n');
} else {
  const [input, output, ...controls] = process.argv.slice(2);
  const [size, processes] = [controls[0] ?? '1', controls[1] ?? '8'].map(Number);
  if (![size, processes].every((count) => Number.isSafeInteger(count) && count > 0)) {
    console.error('calls per process and processes must be positive whole numbers');
    process.exit(2);
  }
  const calls = readFileSync(input, 'utf8')
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line));
  const results = new Array(calls.length);
  let next = 0;
  async function work() {
    while (next < calls.length) {
      const start = next;
      next += size;
      const batch = calls.slice(start, start + size);
      const lines = await new Promise((resolve, reject) => {
        const child = spawn(process.execPath, ['--max-old-space-size=16000', self, '--child'], {
          stdio: ['pipe', 'pipe', 'inherit'],
        });
        let text = '';
        child.stdout.setEncoding('utf8').on('data', (chunk) => (text += chunk));
        child.on('close', (code) =>
          code === 0 ? resolve(text.trim().split('\n')) : reject(new Error(`call ${start}: exit ${code}`)),
        );
        child.stdin.end(JSON.stringify(batch));
      });
      lines.forEach((line, index) => (results[start + index] = line));
    }
  }
  await Promise.all(Array.from({ length: processes }, work));
  writeFileSync(output, results.join('\n') + '\n');
}
