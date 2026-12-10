import { compressionBrotli, compressionGzip, createConnectTransport } from '@connectrpc/connect-node';
import { createClient, Client as ConnectClient } from '@connectrpc/connect';
import { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { NodeService } from '@wundergraph/cosmo-connect/dist/node/v1/node_pb';
import { HttpsProxyAgent } from 'https-proxy-agent';
import { createRetryInterceptor, type RetryOptions } from './retry.js';

export interface ClientOptions {
  baseUrl: string;
  apiKey?: string;
  proxyUrl?: string;
  // Retries calls that fail because the server is unavailable. Calls are not retried when omitted.
  retry?: RetryOptions;
}

export interface Client {
  platform: ConnectClient<typeof PlatformService>;
  node?: ConnectClient<typeof NodeService>;
}

export const CreateClient = (opts: ClientOptions): Client => {
  const transport = createConnectTransport({
    // Requests will be made to <baseUrl>/<package>.<service>/method
    baseUrl: opts.baseUrl,
    // You have to tell the Node.js http API which HTTP version to use.
    httpVersion: '1.1',
    nodeOptions: {
      ...(opts.proxyUrl ? { agent: new HttpsProxyAgent(opts.proxyUrl) } : {}),
    },
    // Avoid compression for small requests
    compressMinBytes: 1024,

    acceptCompression: [compressionBrotli, compressionGzip],

    // The default limit is the maximum supported value of ~4GiB
    // We go with 32MiB to avoid allocating too much memory for large requests
    writeMaxBytes: 32 * 1024 * 1024,

    sendCompression: compressionBrotli,

    // Interceptors apply to all calls running through this transport.
    interceptors: opts.retry ? [createRetryInterceptor(opts.retry)] : [],
    defaultTimeoutMs: 120_000,
  });

  return {
    platform: createClient(PlatformService, transport),
    node: createClient(NodeService, transport),
  };
};
