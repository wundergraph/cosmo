import type { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { pino } from 'pino';
import { setupServer } from 'msw/node';
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, test, vi } from 'vitest';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { Client } from '@connectrpc/connect';
import type Redlock from 'redlock';
import {
  EnsureSchemaResponseSchema,
  PromptToQueryService as PtQService,
  SchemaStatus,
  GetSchemaResponseSchema,
  ResolveResponseSchema,
  OperationType,
} from '@wundergraph/cosmo-connect/dist/yoko/v1/prompt_to_query_pb';
import { create } from '@bufbuild/protobuf';
import { FederatedGraphRepository } from '../src/core/repositories/FederatedGraphRepository.js';
import { OrganizationRepository } from '../src/core/repositories/OrganizationRepository.js';
import { PromptToQueryAllotmentRepository } from '../src/core/repositories/PromptToQueryAllotmentRepository.js';
import { PromptToQueryService } from '../src/core/services/PromptToQueryService.js';
import type { GraphKeyAuthContext } from '../src/core/services/GraphApiTokenAuthenticator.js';
import type { AuthContext, FederatedGraphDTO } from '../src/types/index.js';
import * as schema from '../src/db/schema.js';

const schemaVersion = '00000000-0000-4000-8000-000000000001';
const schemaId = `sha256:${'a'.repeat(64)}`;
const routerAuthContext: GraphKeyAuthContext = {
  organizationId: 'organization-id',
  federatedGraphId: 'federated-graph-id',
};

const createMockService = (overrides: Partial<Client<typeof PtQService>> = {}) => {
  return new PromptToQueryService(
    {} as PostgresJsDatabase<typeof schema>,
    pino({ level: 'silent' }),
    {
      ensureSchema: vi.fn(() =>
        Promise.resolve(
          create(EnsureSchemaResponseSchema, {
            schema: {
              schemaId,
              status: SchemaStatus.READY,
            },
          }),
        ),
      ),
      getSchema: vi.fn(() =>
        Promise.resolve(
          create(GetSchemaResponseSchema, {
            schema: {
              schemaId,
              status: SchemaStatus.READY,
            },
          }),
        ),
      ),
      listSchemas: vi.fn(),
      deleteSchema: vi.fn(),
      resolve: vi.fn(),
      ...overrides,
    } as unknown as Client<typeof PtQService>,
    {} as Redlock,
    'organization-id',
    undefined,
  );
};

const reservation = { usageId: 'usage-id', allotmentId: null, windowStartedAt: new Date(), remaining: 9 };

const resolvedQuery = () =>
  Promise.resolve(
    create(ResolveResponseSchema, {
      query: {
        document: 'query ListEmployees { employees }',
        operationName: 'ListEmployees',
        operationType: OperationType.QUERY,
      },
    }),
  );

const schemaWithStatus = (status: SchemaStatus) => ({ schema: { schemaId, status, lastError: 'index build failed' } });

const generateQueryWithFakeTimers = async (service: PromptToQueryService) => {
  vi.useFakeTimers();
  try {
    const pending = service.generateQuery('federated-graph-id', schemaVersion, 'List all employees', routerAuthContext);
    await vi.runAllTimersAsync();
    return await pending;
  } finally {
    vi.useRealTimers();
  }
};

describe('PromptToQueryService', () => {
  const mockServer = setupServer();

  beforeAll(() => mockServer.listen({ onUnhandledRequest: 'error' }));
  beforeEach(() => {
    vi.spyOn(PromptToQueryAllotmentRepository.prototype, 'reserveRequest').mockResolvedValue({
      ok: true,
      reservation: undefined,
    });
    vi.spyOn(PromptToQueryAllotmentRepository.prototype, 'refundRequest').mockResolvedValue();
  });
  afterEach(() => {
    mockServer.resetHandlers();
    vi.restoreAllMocks();
  });
  afterAll(() => mockServer.close());

  test('waits for the schema index before generating a query', async () => {
    const schemaSDL = 'type Query { employees: [String!]! }';
    const requests: ('ensure' | 'get' | 'prompt')[] = [];

    const service = createMockService({
      ensureSchema(req) {
        requests.push('ensure');
        expect(req.sdl).toEqual(schemaSDL);
        return Promise.resolve(
          create(EnsureSchemaResponseSchema, {
            schema: {
              schemaId,
              status: SchemaStatus.INDEXING,
            },
          }),
        );
      },
      getSchema(req) {
        requests.push('get');
        expect(req.schemaId).toEqual(schemaId);
        return Promise.resolve(
          create(GetSchemaResponseSchema, {
            schema: {
              schemaId,
              status: SchemaStatus.READY,
            },
          }),
        );
      },
      resolve(req) {
        requests.push('prompt');
        expect(req.schemaId).toBe(schemaId);
        expect(req.prompt).toEqual('List all employees');
        return Promise.resolve(
          create(ResolveResponseSchema, {
            query: {
              description: 'Lists employees',
              document: 'query ListEmployees { employees }',
              operationName: 'ListEmployees',
              operationType: OperationType.QUERY,
              variablesSchema: '{}',
            },
          }),
        );
      },
    });

    vi.spyOn(OrganizationRepository.prototype, 'getEffectiveFeature').mockResolvedValue({
      id: 'prompt-to-query',
      enabled: true,
      limit: undefined,
      source: 'override',
    });
    vi.spyOn(FederatedGraphRepository.prototype, 'byId').mockResolvedValue({
      targetId: 'target-id',
    } as FederatedGraphDTO);
    vi.spyOn(FederatedGraphRepository.prototype, 'getSdlBasedOnSchemaVersion').mockResolvedValue({
      sdl: schemaSDL,
      clientSchema: schemaSDL,
    });

    vi.spyOn(OrganizationRepository.prototype, 'isFeatureTermsAccepted').mockResolvedValueOnce(true);

    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(requests).toEqual(['ensure', 'get', 'prompt']);
    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(response.query?.operationName).toBe('ListEmployees');
  });

  test('does not call the service when the organization feature is disabled', async () => {
    vi.spyOn(OrganizationRepository.prototype, 'getEffectiveFeature').mockResolvedValue({
      id: 'prompt-to-query',
      enabled: false,
      limit: undefined,
      source: 'override',
    });

    const service = createMockService();
    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(response.response?.code).toBe(EnumStatusCode.ERR_UPGRADE_PLAN);
  });

  const schemaSDL = 'type Query { employees: [String!]! }';

  const mockEnabledOrganizationWithGraph = () => {
    vi.spyOn(OrganizationRepository.prototype, 'getEffectiveFeature').mockResolvedValue({
      id: 'prompt-to-query',
      enabled: true,
      limit: undefined,
      source: 'override',
    });
    vi.spyOn(OrganizationRepository.prototype, 'isFeatureTermsAccepted').mockResolvedValue(true);
    vi.spyOn(FederatedGraphRepository.prototype, 'byId').mockResolvedValue({
      targetId: 'target-id',
    } as FederatedGraphDTO);
    vi.spyOn(FederatedGraphRepository.prototype, 'getSdlBasedOnSchemaVersion').mockResolvedValue({
      sdl: schemaSDL,
      clientSchema: schemaSDL,
    });
  };

  test('waits for indexing to finish when the schema is still indexing on the first status check', async () => {
    mockEnabledOrganizationWithGraph();
    const statuses = [SchemaStatus.INDEXING, SchemaStatus.INDEXING, SchemaStatus.READY];
    const getSchema = vi.fn(() =>
      Promise.resolve(create(GetSchemaResponseSchema, schemaWithStatus(statuses.shift()!))),
    );
    const resolve = vi.fn(() =>
      Promise.resolve(
        create(ResolveResponseSchema, {
          query: {
            document: 'query ListEmployees { employees }',
            operationName: 'ListEmployees',
            operationType: OperationType.QUERY,
          },
        }),
      ),
    );
    const service = createMockService({
      ensureSchema: () => Promise.resolve(create(EnsureSchemaResponseSchema, schemaWithStatus(SchemaStatus.INDEXING))),
      getSchema,
      resolve,
    });

    const response = await generateQueryWithFakeTimers(service);

    expect(getSchema).toHaveBeenCalledTimes(3);
    expect(resolve).toHaveBeenCalledOnce();
    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(response.query?.operationName).toBe('ListEmployees');
  });

  test('returns "Schema is being indexed" when indexing does not finish within 5 status checks', async () => {
    mockEnabledOrganizationWithGraph();
    const getSchema = vi.fn(() =>
      Promise.resolve(create(GetSchemaResponseSchema, schemaWithStatus(SchemaStatus.INDEXING))),
    );
    const resolve = vi.fn();
    const service = createMockService({
      ensureSchema: () => Promise.resolve(create(EnsureSchemaResponseSchema, schemaWithStatus(SchemaStatus.INDEXING))),
      getSchema,
      resolve,
    });

    const response = await generateQueryWithFakeTimers(service);

    expect(getSchema).toHaveBeenCalledTimes(5);
    expect(resolve).not.toHaveBeenCalled();
    expect(response.response?.code).toBe(EnumStatusCode.ERR);
    expect(response.response?.details).toBe('Schema is being indexed');
  });

  test('returns an index failure without resolving the prompt when indexing the schema failed', async () => {
    mockEnabledOrganizationWithGraph();
    const getSchema = vi.fn(() =>
      Promise.resolve(create(GetSchemaResponseSchema, schemaWithStatus(SchemaStatus.FAILED))),
    );
    const resolve = vi.fn();
    const service = createMockService({
      ensureSchema: () => Promise.resolve(create(EnsureSchemaResponseSchema, schemaWithStatus(SchemaStatus.INDEXING))),
      getSchema,
      resolve,
    });

    const response = await generateQueryWithFakeTimers(service);

    expect(getSchema).toHaveBeenCalledOnce();
    expect(resolve).not.toHaveBeenCalled();
    expect(response.response?.code).toBe(EnumStatusCode.ERR);
    expect(response.response?.details).toBe('Prompt to Query could not index the schema');
  });

  test('returns an index failure without resolving the prompt when the existing index of the schema failed', async () => {
    mockEnabledOrganizationWithGraph();
    const getSchema = vi.fn();
    const resolve = vi.fn();
    const service = createMockService({
      ensureSchema: () => Promise.resolve(create(EnsureSchemaResponseSchema, schemaWithStatus(SchemaStatus.FAILED))),
      getSchema,
      resolve,
    });

    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(getSchema).not.toHaveBeenCalled();
    expect(resolve).not.toHaveBeenCalled();
    expect(response.response?.details).toBe('Prompt to Query could not index the schema');
  });

  test('returns the generic failure without retrying when checking the index status throws an unexpected error', async () => {
    mockEnabledOrganizationWithGraph();
    const getSchema = vi.fn(() => Promise.reject(new TypeError('unexpected')));
    const resolve = vi.fn();
    const service = createMockService({
      ensureSchema: () => Promise.resolve(create(EnsureSchemaResponseSchema, schemaWithStatus(SchemaStatus.INDEXING))),
      getSchema,
      resolve,
    });

    const response = await generateQueryWithFakeTimers(service);

    expect(getSchema).toHaveBeenCalledOnce();
    expect(resolve).not.toHaveBeenCalled();
    expect(response.response?.details).toBe('Failed to generate query from the provided prompt');
  });

  test('returns the limit reached error without resolving the prompt when the allotment has no requests left', async () => {
    mockEnabledOrganizationWithGraph();
    vi.spyOn(PromptToQueryAllotmentRepository.prototype, 'reserveRequest').mockResolvedValue({
      ok: false,
      details: 'Prompt to Query limit of 10 requests reached. It resets at 2026-12-15T00:00:00.000Z.',
    });

    const resolve = vi.fn(resolvedQuery);
    const service = createMockService({ resolve });

    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(resolve).not.toHaveBeenCalled();
    expect(response.response?.code).toBe(EnumStatusCode.ERR_LIMIT_REACHED);
    expect(response.response?.details).toBe(
      'Prompt to Query limit of 10 requests reached. It resets at 2026-12-15T00:00:00.000Z.',
    );
  });

  test('reserves a request of the organization limit when a router generates a query', async () => {
    mockEnabledOrganizationWithGraph();
    const service = createMockService({ resolve: vi.fn(resolvedQuery) });

    await service.generateQuery('federated-graph-id', schemaVersion, 'List all employees', routerAuthContext);

    expect(PromptToQueryAllotmentRepository.prototype.reserveRequest).toHaveBeenCalledWith(undefined);
  });

  test('reserves a request of the allotment of the authenticated user when a user generates a query', async () => {
    mockEnabledOrganizationWithGraph();
    const service = createMockService({ resolve: vi.fn(resolvedQuery) });

    await service.generateQuery('federated-graph-id', schemaVersion, 'List all employees', {
      auth: 'cookie',
      organizationId: 'organization-id',
      userId: 'user-id',
    } as AuthContext);

    expect(PromptToQueryAllotmentRepository.prototype.reserveRequest).toHaveBeenCalledWith('user-id');
  });

  test('does not reserve a request of the allotment when the schema version does not exist', async () => {
    mockEnabledOrganizationWithGraph();
    vi.spyOn(FederatedGraphRepository.prototype, 'getSdlBasedOnSchemaVersion').mockResolvedValue(undefined);
    const service = createMockService();

    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(response.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
    expect(PromptToQueryAllotmentRepository.prototype.reserveRequest).not.toHaveBeenCalled();
  });

  test('refunds the reserved request when the Prompt to Query service throws while resolving the prompt', async () => {
    mockEnabledOrganizationWithGraph();
    vi.spyOn(PromptToQueryAllotmentRepository.prototype, 'reserveRequest').mockResolvedValue({ ok: true, reservation });
    const service = createMockService({ resolve: vi.fn(() => Promise.reject(new Error('unavailable'))) });

    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(response.response?.details).toBe('Failed to generate query from the provided prompt');
    expect(PromptToQueryAllotmentRepository.prototype.refundRequest).toHaveBeenCalledWith(reservation);
  });

  test('keeps the reserved request when the Prompt to Query service answers without a query', async () => {
    mockEnabledOrganizationWithGraph();
    vi.spyOn(PromptToQueryAllotmentRepository.prototype, 'reserveRequest').mockResolvedValue({ ok: true, reservation });
    const service = createMockService({
      resolve: vi.fn(() =>
        Promise.resolve(create(ResolveResponseSchema, { errors: [{ message: 'The prompt is ambiguous' }] })),
      ),
    });

    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(response.response?.code).toBe(EnumStatusCode.ERR);
    expect(PromptToQueryAllotmentRepository.prototype.refundRequest).not.toHaveBeenCalled();
  });

  test('returns the generic failure when refunding the reserved request also fails after the service throws', async () => {
    mockEnabledOrganizationWithGraph();
    vi.spyOn(PromptToQueryAllotmentRepository.prototype, 'reserveRequest').mockResolvedValue({ ok: true, reservation });
    vi.spyOn(PromptToQueryAllotmentRepository.prototype, 'refundRequest').mockRejectedValue(
      new Error('lock unavailable'),
    );
    const service = createMockService({ resolve: vi.fn(() => Promise.reject(new Error('unavailable'))) });

    const response = await service.generateQuery(
      'federated-graph-id',
      schemaVersion,
      'List all employees',
      routerAuthContext,
    );

    expect(response.response?.details).toBe('Failed to generate query from the provided prompt');
  });
});
