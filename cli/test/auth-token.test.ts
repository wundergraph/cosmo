import { readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import { type AddressInfo } from 'node:net';
import { createClient, createRouterTransport } from '@connectrpc/connect';
import { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { Command, program } from 'commander';
import yaml from 'js-yaml';
import { afterAll, afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import AuthCommands from '../src/commands/auth/index.js';
import { config, configDir, configFile } from '../src/core/config.js';
import { type ConfigData } from '../src/utils.js';

vi.mock('env-paths', async () => {
  const { mkdtempSync } = await import('node:fs');
  const { tmpdir } = await import('node:os');
  const directory = mkdtempSync(`${tmpdir()}/wgc-auth-token-`);
  return { default: () => ({ config: directory, data: directory, cache: directory }) };
});

const inSeconds = (seconds: number) => new Date(Date.now() + seconds * 1000);

function saveLogin(changes: ConfigData = {}) {
  const login: ConfigData = {
    accessToken: 'saved-token',
    refreshToken: 'saved-refresh-token',
    expiresAt: inSeconds(3600),
    refreshExpiresAt: inSeconds(7200),
    organizationSlug: 'acme',
    ...changes,
  };
  writeFileSync(configFile, yaml.dump(login));
}

const readLogin = () => yaml.load(readFileSync(configFile, 'utf8')) as ConfigData;

async function runToken() {
  const stdout: string[] = [];
  const stderr: string[] = [];
  vi.spyOn(console, 'log').mockImplementation((line) => stdout.push(line));
  vi.spyOn(console, 'error').mockImplementation((line) => stderr.push(line));
  program.exitOverride();
  program.configureOutput({ writeErr: (text) => stderr.push(text.trim()) });

  const platform = createClient(
    PlatformService,
    createRouterTransport(({ service }) => service(PlatformService, {})),
  );
  const wgc = new Command().addCommand(AuthCommands({ client: { platform } }));

  try {
    await wgc.parseAsync(['auth', 'token'], { from: 'user' });
    return { stdout, stderr, exitCode: 0 };
  } catch (e: any) {
    return { stdout, stderr, exitCode: e.exitCode };
  }
}

describe('wgc auth token', () => {
  let identityServer: Server;
  let renewals: string[];
  let renewalStatus: number;

  beforeEach(async () => {
    renewals = [];
    renewalStatus = 200;
    identityServer = createServer(async (request, response) => {
      const chunks: Buffer[] = [];
      for await (const chunk of request) {
        chunks.push(chunk);
      }
      renewals.push(`${request.url} ${Buffer.concat(chunks)}`);
      response.writeHead(renewalStatus, { 'content-type': 'application/json' });
      response.end(
        JSON.stringify({
          access_token: 'renewed-token',
          refresh_token: 'renewed-refresh-token',
          expires_in: 3600,
          refresh_expires_in: 7200,
        }),
      );
    });
    await new Promise<void>((resolve) => identityServer.listen(0, '127.0.0.1', resolve));
    config.kcApiURL = `http://127.0.0.1:${(identityServer.address() as AddressInfo).port}/auth`;
    config.apiKey = undefined;
  });

  afterEach(async () => {
    rmSync(configFile, { force: true });
    await new Promise((resolve) => identityServer.close(resolve));
  });

  afterAll(() => {
    rmSync(configDir, { recursive: true, force: true });
  });

  test('An access token that is still valid is printed alone and is not renewed', async () => {
    saveLogin();

    expect(await runToken()).toEqual({ stdout: ['saved-token'], stderr: [], exitCode: 0 });
    expect(renewals).toEqual([]);
  });

  test.each([
    { title: 'An access token that expired an hour ago', expiresIn: -3600 },
    { title: 'An access token that expired 30 seconds ago', expiresIn: -30 },
    { title: 'An access token that expires in 30 seconds', expiresIn: 30 },
  ])('$title is renewed, printed and saved', async ({ expiresIn }) => {
    saveLogin({ expiresAt: inSeconds(expiresIn) });

    expect(await runToken()).toEqual({ stdout: ['renewed-token'], stderr: [], exitCode: 0 });
    expect(renewals).toEqual([
      '/auth/realms/cosmo/protocol/openid-connect/token grant_type=refresh_token&client_id=cosmo-cli&refresh_token=saved-refresh-token',
    ]);
    expect(readLogin()).toMatchObject({
      accessToken: 'renewed-token',
      refreshToken: 'renewed-refresh-token',
      organizationSlug: 'acme',
    });
  });

  test('An access token is renewed by the identity server of the login when KC_API_URL names another one', async () => {
    saveLogin({ expiresAt: inSeconds(-3600), kcApiURL: config.kcApiURL });
    config.kcApiURL = 'http://127.0.0.1:1/auth';

    expect(await runToken()).toEqual({ stdout: ['renewed-token'], stderr: [], exitCode: 0 });
    expect(renewals).toHaveLength(1);
  });

  test('Without a login the command prints no token and says how to log in', async () => {
    const { stdout, stderr, exitCode } = await runToken();

    expect(stdout).toEqual([]);
    expect(stderr.join('\n')).toContain('You are not logged in. Please run `wgc auth login`.');
    expect(exitCode).toBe(1);
  });

  test('With an expired access token and an expired refresh token the command prints no token', async () => {
    saveLogin({ expiresAt: inSeconds(-3600), refreshExpiresAt: inSeconds(-60) });

    const { stdout, stderr, exitCode } = await runToken();

    expect(stdout).toEqual([]);
    expect(stderr.join('\n')).toContain('Your login has expired. Please run `wgc auth login`.');
    expect(exitCode).toBe(1);
    expect(renewals).toEqual([]);
  });

  test('When the identity server refuses the refresh token the command prints no token', async () => {
    renewalStatus = 400;
    saveLogin({ expiresAt: inSeconds(-3600) });

    const { stdout, stderr, exitCode } = await runToken();

    expect(stdout).toEqual([]);
    expect(stderr.join('\n')).toContain('Could not renew your login. Please run `wgc auth login`.');
    expect(exitCode).toBe(1);
  });

  test('With COSMO_API_KEY set the command prints neither the API key nor the access token', async () => {
    config.apiKey = 'cosmo_api_key';
    saveLogin();

    const { stdout, stderr, exitCode } = await runToken();

    expect(stdout).toEqual([]);
    expect(stderr.join('\n')).toContain('COSMO_API_KEY is set.');
    expect(stderr.join('\n')).not.toContain('cosmo_api_key');
    expect(exitCode).toBe(1);
  });
});
