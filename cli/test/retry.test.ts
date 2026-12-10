import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { afterEach, beforeEach, describe, expect, test, vi, type MockInstance } from 'vitest';
import { Code, ConnectError, createClient, createRouterTransport } from '@connectrpc/connect';
import { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { CreateClient } from '../src/core/client/client.js';
import {
  createRetryInterceptor,
  defaultMaxRetries,
  parseMaxRetries,
  type RetryOptions,
} from '../src/core/client/retry.js';

/**
 * Creates a platform client whose publishFederatedSubgraph call fails `failures` times
 * with the given error before it succeeds.
 */
function createFailingClient(failures: number, error: ConnectError, retry: RetryOptions) {
  const calls = { count: 0 };
  const transport = createRouterTransport(
    ({ service }) => {
      service(PlatformService, {
        publishFederatedSubgraph: () => {
          calls.count++;
          if (calls.count <= failures) {
            throw error;
          }
          return { response: { code: EnumStatusCode.OK } };
        },
      });
    },
    { transport: { interceptors: [createRetryInterceptor(retry)] } },
  );
  return { calls, platform: createClient(PlatformService, transport) };
}

const unavailable = () => new ConnectError('HTTP 502', Code.Unavailable);

let consoleError: MockInstance;

beforeEach(() => {
  consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
});

describe('Retry interceptor', () => {
  test('A unary call that fails twice with Code.Unavailable succeeds on the second retry', async () => {
    const { calls, platform } = createFailingClient(2, unavailable(), { maxRetries: 3, baseDelayMs: 1 });

    const resp = await platform.publishFederatedSubgraph({ name: 'wg.orders' });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);
    expect(calls.count).toBe(3);
  });

  test('A unary call that always fails with Code.Unavailable is rejected after the last retry', async () => {
    const { calls, platform } = createFailingClient(Number.POSITIVE_INFINITY, unavailable(), {
      maxRetries: 2,
      baseDelayMs: 1,
    });

    await expect(platform.publishFederatedSubgraph({ name: 'wg.orders' })).rejects.toMatchObject({
      code: Code.Unavailable,
    });
    expect(calls.count).toBe(3);
  });

  test('A unary call that fails with Code.PermissionDenied is not retried', async () => {
    const { calls, platform } = createFailingClient(1, new ConnectError('HTTP 403', Code.PermissionDenied), {
      maxRetries: 3,
      baseDelayMs: 1,
    });

    await expect(platform.publishFederatedSubgraph({ name: 'wg.orders' })).rejects.toMatchObject({
      code: Code.PermissionDenied,
    });
    expect(calls.count).toBe(1);
    expect(consoleError).not.toHaveBeenCalled();
  });

  test('A unary call that fails with Code.Unavailable is not retried when maxRetries is 0', async () => {
    const { calls, platform } = createFailingClient(1, unavailable(), { maxRetries: 0, baseDelayMs: 1 });

    await expect(platform.publishFederatedSubgraph({ name: 'wg.orders' })).rejects.toMatchObject({
      code: Code.Unavailable,
    });
    expect(calls.count).toBe(1);
  });

  test('The delay doubles with every retry and each retry is reported on stderr', async () => {
    const { platform } = createFailingClient(3, unavailable(), { maxRetries: 3, baseDelayMs: 2 });

    await platform.publishFederatedSubgraph({ name: 'wg.orders' });

    expect(consoleError.mock.calls.map(([message]) => message)).toEqual([
      expect.stringContaining('(HTTP 502). Retrying in 0.002s (retry 1 of 3).'),
      expect.stringContaining('(HTTP 502). Retrying in 0.004s (retry 2 of 3).'),
      expect.stringContaining('(HTTP 502). Retrying in 0.008s (retry 3 of 3).'),
    ]);
  });

  test('A unary call whose timeout passes while it waits for a retry is rejected with Code.DeadlineExceeded', async () => {
    const { calls, platform } = createFailingClient(Number.POSITIVE_INFINITY, unavailable(), {
      maxRetries: 3,
      baseDelayMs: 60_000,
    });

    await expect(platform.publishFederatedSubgraph({ name: 'wg.orders' }, { timeoutMs: 50 })).rejects.toMatchObject({
      code: Code.DeadlineExceeded,
    });
    expect(calls.count).toBe(1);
  });
});

describe('Platform client retries', () => {
  let server: Server;
  let requests: number;

  beforeEach(async () => {
    requests = 0;
    server = createServer((_, res) => {
      requests++;
      res.writeHead(502, { 'content-type': 'text/plain' });
      res.end('error code: 502');
    });
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  });

  afterEach(async () => {
    await new Promise((resolve) => server.close(resolve));
  });

  const baseUrl = () => `http://127.0.0.1:${(server.address() as AddressInfo).port}`;

  test('A call that receives HTTP 502 is retried when the client is created with retry options', async () => {
    const client = CreateClient({ baseUrl: baseUrl(), retry: { maxRetries: 2, baseDelayMs: 1 } });

    await expect(client.platform.publishFederatedSubgraph({ name: 'wg.orders' })).rejects.toMatchObject({
      code: Code.Unavailable,
    });
    expect(requests).toBe(3);
  });

  test('A call that receives HTTP 502 is not retried when the client is created without retry options', async () => {
    const client = CreateClient({ baseUrl: baseUrl() });

    await expect(client.platform.publishFederatedSubgraph({ name: 'wg.orders' })).rejects.toMatchObject({
      code: Code.Unavailable,
    });
    expect(requests).toBe(1);
  });
});

describe('parseMaxRetries', () => {
  test('A missing or empty value falls back to the default number of retries', () => {
    expect(parseMaxRetries(undefined)).toBe(defaultMaxRetries);
    expect(parseMaxRetries('')).toBe(defaultMaxRetries);
  });

  test('A non-negative integer is used as the number of retries', () => {
    expect(parseMaxRetries('0')).toBe(0);
    expect(parseMaxRetries('5')).toBe(5);
  });

  test('A value that is not a non-negative integer falls back to the default number of retries', () => {
    expect(parseMaxRetries('-1')).toBe(defaultMaxRetries);
    expect(parseMaxRetries('1.5')).toBe(defaultMaxRetries);
    expect(parseMaxRetries('many')).toBe(defaultMaxRetries);
  });
});
