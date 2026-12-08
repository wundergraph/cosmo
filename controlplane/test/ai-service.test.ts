import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { Client, ConnectError } from '@connectrpc/connect';
import { audiences, signJwtHS256 } from '../src/core/crypto/jwt.js';
import { afterAllSetup, beforeAllSetup, genID } from '../src/core/test-util.js';
import { DEFAULT_ROUTER_URL, SetupTest } from './test-util.js';

let dbname = '';

async function generateGraphToken(client: Client<typeof PlatformService>) {
  const namespace = genID('namespace').toLowerCase();
  const graphName = genID('graph');

  // Create a namespace
  const createNamespaceResp = await client.createNamespace({ name: namespace });
  expect(createNamespaceResp.response?.code).toBe(EnumStatusCode.OK);

  // Create a federated graph
  const createGraphResp = await client.createFederatedGraph({
    name: graphName,
    namespace,
    routingUrl: DEFAULT_ROUTER_URL,
  });

  expect(createGraphResp.response?.code).toBe(EnumStatusCode.OK);

  // Generate a router token for the graph
  const genRouterTokenResp = await client.generateRouterToken({
    namespace,
    fedGraphName: graphName,
  });

  expect(genRouterTokenResp.response?.code).toBe(EnumStatusCode.OK);

  return genRouterTokenResp.token;
}

describe('AIService', (ctx) => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  describe('GenerateQuery', () => {
    test('a request with a graph token that is not signed by the control plane is rejected', async (testContext) => {
      const { aiClient, server } = await SetupTest({ dbname });
      testContext.onTestFinished(() => server.close());

      const forgedToken = await signJwtHS256({
        secret: 'not-the-control-plane-secret',
        token: { federated_graph_id: randomUUID(), organization_id: randomUUID(), aud: audiences.cosmoGraphKey },
      });
      const headers = new Headers();
      headers.set('authorization', `bearer ${forgedToken}`);

      await expect(
        aiClient.generateQuery({ prompt: 'List all employees', version: 'v1' }, { headers }),
      ).rejects.toThrow(ConnectError);
    });

    test('a request without a graph token is authenticated as the user of the session', async (testContext) => {
      const { aiClient, server } = await SetupTest({ dbname });
      testContext.onTestFinished(() => server.close());

      const resp = await aiClient.generateQuery({ prompt: 'List all employees', version: 'v1' });

      // The service is not configured in tests, so the request gets this far only if the user was authenticated.
      expect(resp.response?.code).toBe(EnumStatusCode.ERR);
      expect(resp.response?.details).toBe('The Prompt to Query service have not been configured');
    });

    test('should return error when service not configured', async (testContext) => {
      const { client, aiClient, server } = await SetupTest({ dbname });
      testContext.onTestFinished(() => server.close());

      const token = await generateGraphToken(client);

      const headers = new Headers();
      headers.set('authorization', `bearer ${token}`);

      const resp = await aiClient.generateQuery(
        {
          prompt: 'List all employees',
          version: 'v1',
        },
        { headers },
      );

      expect(resp.response?.code).toBe(EnumStatusCode.ERR);
      expect(resp.response?.details).toBe('The Prompt to Query service have not been configured');
    });
  });
});
