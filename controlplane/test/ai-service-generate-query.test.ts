import { create } from '@bufbuild/protobuf';
import { createContextValues, type HandlerContext } from '@connectrpc/connect';
import { GenerateQueryRequestSchema, GenerateQueryResponseSchema } from '@wundergraph/cosmo-connect/dist/ai/v1/ai_pb';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { pino } from 'pino';
import { afterEach, describe, expect, test, vi } from 'vitest';
import AIServiceImpl from '../src/core/bufservices/AIService.js';
import { audiences, signJwtHS256 } from '../src/core/crypto/jwt.js';
import { AuthenticationError } from '../src/core/errors/errors.js';
import { FederatedGraphRepository } from '../src/core/repositories/FederatedGraphRepository.js';
import type { RouterOptions } from '../src/core/routes.js';
import type { Authenticator } from '../src/core/services/Authentication.js';
import { PromptToQueryService } from '../src/core/services/PromptToQueryService.js';
import type { AuthContext, FederatedGraphDTO } from '../src/types/index.js';

const federatedGraphId = '00000000-0000-4000-8000-000000000001';
const version = '00000000-0000-4000-8000-000000000002';

const notAuthenticated = (message: string) =>
  Promise.reject(new AuthenticationError(EnumStatusCode.ERROR_NOT_AUTHENTICATED, message));

const routerAuthenticator = {
  authenticateRouter: () => Promise.resolve({ organizationId: 'organization-id', federatedGraphId }),
  authenticate: () => notAuthenticated('Not authenticated'),
} as unknown as Authenticator;

const userAuthenticator = (hasFederatedGraphReadAccess = true) =>
  ({
    authenticateRouter: () => notAuthenticated('Graph token is invalid'),
    authenticate: () =>
      Promise.resolve({
        organizationId: 'organization-id',
        rbac: { hasFederatedGraphReadAccess: () => hasFederatedGraphReadAccess },
      } as unknown as AuthContext),
  }) as unknown as Authenticator;

const graphTokenHeaders = async () =>
  new Headers({
    authorization: `Bearer ${await signJwtHS256({
      secret: 'secret',
      token: { federated_graph_id: federatedGraphId, organization_id: 'organization-id', aud: audiences.cosmoGraphKey },
    })}`,
  });

const generateQuery = (
  authenticator: Authenticator,
  { request = {}, headers = new Headers() }: { request?: { federatedGraphId?: string }; headers?: Headers } = {},
) => {
  const service = AIServiceImpl({
    authenticator,
    db: {},
    logger: pino({ level: 'silent' }),
    promptToQueryClient: {},
  } as unknown as RouterOptions);

  return service.generateQuery!(
    create(GenerateQueryRequestSchema, { version, prompt: 'List all employees', ...request }),
    {
      requestHeader: headers,
      values: createContextValues(),
      service: { typeName: 'wg.cosmo.ai.v1.AIService' },
      method: { name: 'GenerateQuery' },
    } as unknown as HandlerContext,
  );
};

const mockGeneration = () =>
  vi
    .spyOn(PromptToQueryService.prototype, 'generateQuery')
    .mockResolvedValue(create(GenerateQueryResponseSchema, { response: { code: EnumStatusCode.OK } }));

const mockFederatedGraph = (federatedGraph: Partial<FederatedGraphDTO> | undefined) =>
  vi.spyOn(FederatedGraphRepository.prototype, 'byId').mockResolvedValue(federatedGraph as FederatedGraphDTO);

describe('AIService GenerateQuery', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  test('a request with a router token succeeds without a federated graph ID', async () => {
    const generation = mockGeneration();
    const byId = mockFederatedGraph(undefined);

    const response = await generateQuery(routerAuthenticator, { headers: await graphTokenHeaders() });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(generation).toHaveBeenCalledExactlyOnceWith(federatedGraphId, version, 'List all employees', undefined);
    expect(byId).not.toHaveBeenCalled();
  });

  test('a request of a user without a federated graph ID is a bad request', async () => {
    const generation = mockGeneration();

    const response = await generateQuery(userAuthenticator());

    expect(response.response?.code).toBe(EnumStatusCode.ERR_BAD_REQUEST);
    expect(generation).not.toHaveBeenCalled();
  });

  test('a request of a user for a federated graph that is not in the organization of the user is not found', async () => {
    const generation = mockGeneration();
    mockFederatedGraph(undefined);

    const response = await generateQuery(userAuthenticator(), { request: { federatedGraphId } });

    expect(response.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
    expect(generation).not.toHaveBeenCalled();
  });

  test('a request of a user without read access to the federated graph is not authorized', async () => {
    const generation = mockGeneration();
    mockFederatedGraph({ id: federatedGraphId });

    const response = await generateQuery(userAuthenticator(false), { request: { federatedGraphId } });

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    expect(generation).not.toHaveBeenCalled();
  });

  test('a request of a user with read access generates a query for the federated graph ID and version of the request', async () => {
    const generation = mockGeneration();
    const byId = mockFederatedGraph({ id: federatedGraphId });

    const response = await generateQuery(userAuthenticator(), { request: { federatedGraphId } });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(byId).toHaveBeenCalledWith(federatedGraphId);
    expect(generation).toHaveBeenCalledExactlyOnceWith(federatedGraphId, version, 'List all employees', undefined);
  });

  test('a request with an API key in the Authorization header is authenticated as a user, not as a router', async () => {
    const generation = mockGeneration();
    mockFederatedGraph({ id: federatedGraphId });
    const authenticateRouter = vi.fn();
    const authenticate = vi.fn().mockResolvedValue({
      organizationId: 'organization-id',
      rbac: { hasFederatedGraphReadAccess: () => true },
    });

    const response = await generateQuery({ authenticateRouter, authenticate } as unknown as Authenticator, {
      request: { federatedGraphId },
      headers: new Headers({ authorization: 'Bearer cosmo_0123456789abcdef' }),
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(authenticate).toHaveBeenCalledOnce();
    expect(authenticateRouter).not.toHaveBeenCalled();
    expect(generation).toHaveBeenCalledOnce();
  });

  test('a request with an invalid graph token is not authenticated and is not retried as a user', async () => {
    const generation = mockGeneration();
    const authenticate = vi.fn();

    const response = await generateQuery(
      {
        authenticateRouter: () => notAuthenticated('Graph token is invalid'),
        authenticate,
      } as unknown as Authenticator,
      { headers: await graphTokenHeaders() },
    );

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
    expect(authenticate).not.toHaveBeenCalled();
    expect(generation).not.toHaveBeenCalled();
  });

  test('a request without a graph token and without a valid user session is not authenticated', async () => {
    const generation = mockGeneration();

    const response = await generateQuery({
      authenticateRouter: vi.fn(),
      authenticate: () => notAuthenticated('Not authenticated'),
    } as unknown as Authenticator);

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
    expect(generation).not.toHaveBeenCalled();
  });
});
