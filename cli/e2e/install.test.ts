import { execFile, spawn } from 'node:child_process';
import { chmodSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { after, afterEach, before, beforeEach, describe, test } from 'node:test';
import assert from 'node:assert/strict';
import { promisify } from 'node:util';
import { gzipSync } from 'node:zlib';

const script = path.join(import.meta.dirname, '..', 'install.sh');
const systemPath = '/usr/bin:/bin:/usr/sbin:/sbin';
const platform = `${process.platform}-${process.arch}`;
const otherArch = process.arch === 'arm64' ? 'x64' : 'arm64';
const execFileAsync = promisify(execFile);

// Stands in for the wgc binary. Like `wgc --version`, it prints its version.
const fakeWgc = (version: string) => `#!/bin/sh\necho ${version}\n`;

// Bodies the fixture server returns, keyed by URL path. Any other path is a 404.
const responses = new Map<string, string | Buffer>();
const requestedPaths: string[] = [];
let server: Server;
let serverUrl: string;

let workDir: string;
let home: string;
let installDir: string;
let tempDir: string;

// Unlike assert.ok(text.includes(part)), the failure message shows the text that was searched.
const assertIncludes = (text: string, part: string) => {
  assert.ok(text.includes(part), `Expected to find ${JSON.stringify(part)} in:\n${text}`);
};

const publishRelease = (version: string, binary = fakeWgc(version), assetPlatform = platform) => {
  responses.set(`/releases/wgc@${version}/wgc-${assetPlatform}.gz`, gzipSync(binary));
};

const publishLatest = (content: string) => {
  responses.set('/latest', content);
};

const runInstaller = async (args: string[] = [], env: Record<string, string> = {}) => {
  const installer = spawn('/bin/sh', [script, ...args], {
    env: {
      PATH: systemPath,
      HOME: home,
      TMPDIR: tempDir,
      WGC_RELEASES_URL: `${serverUrl}/releases`,
      WGC_LATEST_URL: `${serverUrl}/latest`,
      ...env,
    },
  });
  let stdout = '';
  let stderr = '';
  installer.stdout.setEncoding('utf8').on('data', (chunk: string) => {
    stdout += chunk;
  });
  installer.stderr.setEncoding('utf8').on('data', (chunk: string) => {
    stderr += chunk;
  });
  const exitCode = await new Promise<number | null>((resolve) => installer.on('close', resolve));
  return { stdout, stderr, exitCode };
};

const installedVersion = async (binary = path.join(installDir, 'wgc')) => {
  const { stdout } = await execFileAsync(binary, ['--version']);
  return stdout.trim();
};

const installOldWgc = () => {
  mkdirSync(installDir, { recursive: true });
  writeFileSync(path.join(installDir, 'wgc'), fakeWgc('0.1.0'));
  chmodSync(path.join(installDir, 'wgc'), 0o755);
};

before(async () => {
  server = createServer((request, response) => {
    const { pathname } = new URL(request.url ?? '/', 'http://localhost');
    requestedPaths.push(pathname);
    const body = responses.get(pathname);
    if (body === undefined) {
      response.writeHead(404).end('Not Found');
      return;
    }
    response.writeHead(200).end(body);
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const address = server.address();
  assert.ok(address !== null && typeof address === 'object');
  serverUrl = `http://127.0.0.1:${address.port}`;
});

after(() => {
  server.closeAllConnections();
  server.close();
});

beforeEach(() => {
  workDir = mkdtempSync(path.join(tmpdir(), 'wgc-install-test-'));
  home = path.join(workDir, 'home');
  installDir = path.join(workDir, 'bin');
  tempDir = path.join(workDir, 'tmp');
  mkdirSync(home);
  mkdirSync(tempDir);
  responses.clear();
  requestedPaths.length = 0;
});

afterEach(() => {
  rmSync(workDir, { recursive: true, force: true });
});

describe('install.sh installs', () => {
  test('the version in the latest file when no version is given', async () => {
    publishLatest('0.140.0\n');
    publishRelease('0.140.0');

    const { stdout, exitCode } = await runInstaller(['--install-dir', installDir]);

    assert.equal(exitCode, 0);
    assertIncludes(stdout, `Installed wgc 0.140.0 to ${installDir}/wgc`);
    assert.equal(await installedVersion(), '0.140.0');
  });

  test('the version given with --version', async () => {
    publishRelease('0.139.0');

    const { exitCode } = await runInstaller(['--version', '0.139.0', '--install-dir', installDir]);

    assert.equal(exitCode, 0);
    assert.equal(await installedVersion(), '0.139.0');
    assert.ok(!requestedPaths.includes('/latest'));
  });

  test('the version given with --version=v0.139.0, ignoring the leading v', async () => {
    publishRelease('0.139.0');

    const { exitCode } = await runInstaller(['--version=v0.139.0', '--install-dir', installDir]);

    assert.equal(exitCode, 0);
    assert.equal(await installedVersion(), '0.139.0');
  });

  test('the version given in WGC_VERSION into the directory given in WGC_INSTALL_DIR', async () => {
    publishRelease('0.139.0');

    const { exitCode } = await runInstaller([], { WGC_VERSION: '0.139.0', WGC_INSTALL_DIR: installDir });

    assert.equal(exitCode, 0);
    assert.equal(await installedVersion(), '0.139.0');
  });

  test(
    'into ~/.local/bin when no install directory is given and prints how to add it to PATH',
    { skip: process.getuid?.() === 0 },
    async () => {
      publishRelease('0.140.0');

      const { stdout, exitCode } = await runInstaller(['--version', '0.140.0']);

      assert.equal(exitCode, 0);
      assert.equal(await installedVersion(path.join(home, '.local', 'bin', 'wgc')), '0.140.0');
      assertIncludes(stdout, 'export PATH="$HOME/.local/bin:$PATH"');
    },
  );

  test('the binary for the architecture given with --arch instead of the architecture of this machine', async () => {
    publishRelease('0.140.0', fakeWgc('0.140.0'), `${process.platform}-${otherArch}`);

    const { exitCode } = await runInstaller(['--version', '0.140.0', '--arch', otherArch, '--install-dir', installDir]);

    assert.equal(exitCode, 0);
    assert.ok(requestedPaths.includes(`/releases/wgc@0.140.0/wgc-${process.platform}-${otherArch}.gz`));
  });

  test('the same wgc and leaves no temporary files when run twice with the same version', async () => {
    publishRelease('0.140.0');

    const first = await runInstaller(['--version', '0.140.0', '--install-dir', installDir]);
    const second = await runInstaller(['--version', '0.140.0', '--install-dir', installDir]);

    assert.deepEqual([first.exitCode, second.exitCode], [0, 0]);
    assert.equal(await installedVersion(), '0.140.0');
    assert.deepEqual(readdirSync(installDir), ['wgc']);
    assert.deepEqual(readdirSync(tempDir), []);
  });

  test('a newer version over an older installed wgc', async () => {
    installOldWgc();
    publishRelease('0.140.0');

    const { exitCode } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir]);

    assert.equal(exitCode, 0);
    assert.equal(await installedVersion(), '0.140.0');
  });
});

describe('install.sh rejects', () => {
  test('a version that is not a release version like 0.140.0', async () => {
    const { stderr, exitCode } = await runInstaller(['--version', '0.140', '--install-dir', installDir]);

    assert.equal(exitCode, 2);
    assertIncludes(stderr, "--version must be a version like 0.140.0 or 'latest', got '0.140'");
    assert.deepEqual(requestedPaths, []);
  });

  test('an architecture other than x64 and arm64', async () => {
    const { stderr, exitCode } = await runInstaller(['--arch', 'mips', '--install-dir', installDir]);

    assert.equal(exitCode, 2);
    assertIncludes(stderr, "--arch must be x64 or arm64, got 'mips'");
  });

  test('an unknown option', async () => {
    const { stderr, exitCode } = await runInstaller(['--prefix', installDir]);

    assert.equal(exitCode, 2);
    assertIncludes(stderr, "unknown option '--prefix'");
  });

  test('a latest file that does not hold a release version', async () => {
    publishLatest('<html>Not a version</html>');

    const { stderr, exitCode } = await runInstaller(['--install-dir', installDir]);

    assert.equal(exitCode, 1);
    assertIncludes(stderr, 'instead of a wgc version');
  });
});

describe('install.sh fails without changing the installed wgc when', () => {
  test('the release has no binary for this platform', async () => {
    installOldWgc();

    const { stderr, exitCode } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir]);

    assert.equal(exitCode, 1);
    assertIncludes(stderr, `wgc 0.140.0 has no ${platform} binary`);
    assert.equal(await installedVersion(), '0.1.0');
  });

  test('the downloaded archive is not a gzip archive', async () => {
    installOldWgc();
    responses.set(`/releases/wgc@0.140.0/wgc-${platform}.gz`, 'not a gzip archive');

    const { stderr, exitCode } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir]);

    assert.equal(exitCode, 1);
    assertIncludes(stderr, 'archive is corrupted');
    assert.equal(await installedVersion(), '0.1.0');
    assert.deepEqual(readdirSync(tempDir), []);
  });

  test('the downloaded archive is truncated', async () => {
    installOldWgc();
    const archive = gzipSync(fakeWgc('0.140.0'));
    responses.set(`/releases/wgc@0.140.0/wgc-${platform}.gz`, archive.subarray(0, archive.length - 8));

    const { stderr, exitCode } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir]);

    assert.equal(exitCode, 1);
    assertIncludes(stderr, 'archive is corrupted');
    assert.equal(await installedVersion(), '0.1.0');
  });
});

describe('install.sh reports PATH changes', () => {
  test('by printing how to add the install directory when it is not on PATH', async () => {
    publishRelease('0.140.0');

    const { stdout } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir]);

    assertIncludes(stdout, `${installDir} is not on your PATH`);
    assertIncludes(stdout, `export PATH="${installDir}:$PATH"`);
  });

  test('with nothing beyond the install location when the installed wgc is the first wgc on PATH', async () => {
    publishRelease('0.140.0');

    const { stdout } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir], {
      PATH: `${installDir}:${systemPath}`,
    });

    assert.equal(stdout.trim().split('\n').at(-1), `Installed wgc 0.140.0 to ${installDir}/wgc`);
  });

  test('by warning when another wgc comes earlier on PATH', async () => {
    publishRelease('0.140.0');
    const npmBin = path.join(workDir, 'npm-bin');
    mkdirSync(npmBin);
    writeFileSync(path.join(npmBin, 'wgc'), fakeWgc('0.130.0'));
    chmodSync(path.join(npmBin, 'wgc'), 0o755);

    const { stdout } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir], {
      PATH: `${npmBin}:${installDir}:${systemPath}`,
    });

    assertIncludes(stdout, `Warning: wgc currently runs ${npmBin}/wgc, which comes earlier on your PATH.`);
  });

  test('by adding the install directory to GITHUB_PATH on GitHub Actions', async () => {
    publishRelease('0.140.0');
    const githubPath = path.join(workDir, 'github-path');
    writeFileSync(githubPath, '');

    const { stdout } = await runInstaller(['--version', '0.140.0', '--install-dir', installDir], {
      GITHUB_PATH: githubPath,
    });

    assert.equal(readFileSync(githubPath, 'utf8'), `${installDir}\n`);
    assert.ok(!stdout.includes('is not on your PATH'));
  });
});
