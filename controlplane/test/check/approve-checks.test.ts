import { Client } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  PlatformService,
  ProposalNamingConvention,
  ProposalOrigin,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { joinLabel } from '@wundergraph/cosmo-shared';
import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  onTestFinished,
  test,
  type Mock,
  vi,
} from 'vitest';
import { ClickHouseClient } from '../../src/core/clickhouse/index.js';
import {
  afterAllSetup,
  beforeAllSetup,
  createTestGroup,
  createTestRBACEvaluator,
  genID,
  genUniqueLabel,
} from '../../src/core/test-util.js';
import { createFederatedGraph, createThenPublishSubgraph, DEFAULT_NAMESPACE, SetupTest } from '../test-util.js';

let dbname = '';

vi.mock('../../src/core/clickhouse/index.js', () => {
  const ClickHouseClient = vi.fn();
  ClickHouseClient.prototype.queryPromise = vi.fn();

  return { ClickHouseClient };
});

const employeesChange = { changeType: 'FIELD_TYPE_CHANGED', path: 'Query.employees' };

async function approveCheck(client: Client<typeof PlatformService>, graphName: string, checkId: string) {
  const graph = { graphName, namespace: DEFAULT_NAMESPACE };
  const operation = { ...graph, operationHash: 'hash1', changes: [employeesChange], checkId };

  const responses = [
    await client.createOperationOverrides({ ...operation, operationName: 'op1' }),
    await client.removeOperationOverrides(operation),
    await client.toggleChangeOverridesForAllOperations({ ...graph, checkId, isSafe: true }),
    await client.forceCheckSuccess({ ...graph, checkId }),
  ];

  return responses.map((r) => r.response?.code);
}

async function ignoreOperations(client: Client<typeof PlatformService>, graphName: string, checkId: string) {
  const graph = { graphName, namespace: DEFAULT_NAMESPACE };
  const operation = { ...graph, operationHash: 'hash1' };

  const responses = [
    await client.createOperationIgnoreAllOverride({ ...operation, operationName: 'op1' }),
    await client.removeOperationIgnoreAllOverride(operation),
    await client.createIgnoreOverridesForAllOperations({ ...graph, checkId }),
  ];

  return responses.map((r) => r.response?.code);
}

async function forceCheckSuccess(client: Client<typeof PlatformService>, graphName: string, checkId: string) {
  const response = await client.forceCheckSuccess({ graphName, namespace: DEFAULT_NAMESPACE, checkId });
  return response.response?.code;
}

async function permissionFlags(client: Client<typeof PlatformService>, graphName: string, checkId: string) {
  const graph = { graphName, namespace: DEFAULT_NAMESPACE };
  const summary = await client.getCheckSummary({ ...graph, checkId });
  const operations = await client.getCheckOperations({ ...graph, checkId, limit: 10, offset: 0 });
  const overrides = await client.getOperationOverrides({ ...graph, operationHash: 'hash1' });

  return {
    summaryCanOverrideCheckChanges: summary.canOverrideCheckChanges,
    operationsCanOverrideCheckChanges: operations.canOverrideCheckChanges,
    operationsCanIgnoreOperations: operations.canIgnoreOperations,
    overridesCanManageOverrides: overrides.canManageOverrides,
  };
}

describe('Check approval RBAC', () => {
  let chClient: ClickHouseClient;

  beforeEach(() => {
    chClient = new ClickHouseClient();
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  // A graph composed of the employees and teams subgraphs, with a failed check of the employees subgraph
  // that breaks the operation hash1.
  async function setup() {
    const { client, server, authenticator, users } = await SetupTest({
      dbname,
      chClient,
      setupBilling: { plan: 'enterprise' },
      enabledFeatures: ['proposals'],
    });
    onTestFinished(() => server.close());

    const graphName = genID('fedGraph');
    const employeesName = genID('employees');
    const teamsName = genID('teams');
    const label = genUniqueLabel();

    await createThenPublishSubgraph(
      client,
      employeesName,
      DEFAULT_NAMESPACE,
      'type Query { employees: [Employee!]! } type Employee { id: Int! }',
      [label],
      'http://localhost:4001',
    );
    await createThenPublishSubgraph(
      client,
      teamsName,
      DEFAULT_NAMESPACE,
      'type Query { teams: [Team!]! } type Team { id: Int! }',
      [label],
      'http://localhost:4002',
    );
    await createFederatedGraph(client, graphName, DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:3002');

    (chClient.queryPromise as Mock).mockResolvedValue([
      {
        operationHash: 'hash1',
        operationName: 'op1',
        operationType: 'query',
        firstSeen: Date.now() / 1000,
        lastSeen: Date.now() / 1000,
      },
    ]);

    const checkResp = await client.checkSubgraphSchema({
      subgraphName: employeesName,
      namespace: DEFAULT_NAMESPACE,
      schema: Buffer.from('type Query { employees: [Employee] } type Employee { id: Int! }'),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);

    const enableProposalsResp = await client.enableProposalsForNamespace({
      namespace: DEFAULT_NAMESPACE,
      enableProposals: true,
    });
    expect(enableProposalsResp.response?.code).toBe(EnumStatusCode.OK);

    const graph = await client.getFederatedGraphByName({ name: graphName, namespace: DEFAULT_NAMESPACE });
    const employees = await client.getSubgraphByName({ name: employeesName, namespace: DEFAULT_NAMESPACE });
    const teams = await client.getSubgraphByName({ name: teamsName, namespace: DEFAULT_NAMESPACE });

    const namespaces = await client.getNamespaces({});
    const namespaceId = namespaces.namespaces.find((n) => n.name === DEFAULT_NAMESPACE)!.id;

    const graphTargetId = graph.graph!.targetId;
    const employeesTargetId = employees.graph!.targetId;
    const teamsTargetId = teams.graph!.targetId;

    // Must run before switching away from the admin, since only graph writers can create proposals.
    async function createProposalCheck(subgraphs: { name: string; schemaSDL: string; isNew: boolean }[]) {
      const response = await client.createProposal({
        federatedGraphName: graphName,
        namespace: DEFAULT_NAMESPACE,
        name: genID('proposal'),
        namingConvention: ProposalNamingConvention.INCREMENTAL,
        origin: ProposalOrigin.INTERNAL,
        subgraphs: subgraphs.map((s) => ({ ...s, isDeleted: false, labels: s.isNew ? [label] : [] })),
      });
      expect(response.response?.code).toBe(EnumStatusCode.OK);
      return response.checkId;
    }

    return {
      client,
      graphName,
      employeesName,
      teamsName,
      checkId: checkResp.checkId,
      graphTargetId,
      employeesTargetId,
      teamsTargetId,
      createProposalCheck,
      loginAs: (...rules: Parameters<typeof createTestGroup>) =>
        authenticator.changeUserWithSuppliedContext({
          ...users.adminAliceCompanyA,
          rbac: createTestRBACEvaluator(createTestGroup(...rules)),
        }),
      graphViewer: { role: 'graph-viewer', resources: [graphTargetId] },
      graphAdmin: { role: 'graph-admin', resources: [graphTargetId] },
      approverOf: (...targetIds: string[]) => ({ role: 'subgraph-check-approver', resources: targetIds }),
      namespaceApprover: { role: 'subgraph-check-approver', namespaces: [namespaceId] },
      everyNamespaceApprover: { role: 'subgraph-check-approver' },
    };
  }

  const allowed = [EnumStatusCode.OK, EnumStatusCode.OK, EnumStatusCode.OK, EnumStatusCode.OK];
  const denied = [
    EnumStatusCode.ERROR_NOT_AUTHORIZED,
    EnumStatusCode.ERROR_NOT_AUTHORIZED,
    EnumStatusCode.ERROR_NOT_AUTHORIZED,
    EnumStatusCode.ERROR_NOT_AUTHORIZED,
  ];
  const ignoreAllowed = [EnumStatusCode.OK, EnumStatusCode.OK, EnumStatusCode.OK];
  const ignoreDenied = [
    EnumStatusCode.ERROR_NOT_AUTHORIZED,
    EnumStatusCode.ERROR_NOT_AUTHORIZED,
    EnumStatusCode.ERROR_NOT_AUTHORIZED,
  ];

  test('Check approver of the checked subgraph with graph read access can approve the check', async () => {
    const { client, graphName, checkId, employeesTargetId, graphViewer, approverOf, loginAs } = await setup();

    loginAs(graphViewer, approverOf(employeesTargetId));

    expect(await approveCheck(client, graphName, checkId)).toEqual(allowed);
  });

  test('Check approver cannot approve a check through a graph the check does not belong to', async () => {
    const { client, checkId, employeesTargetId, approverOf, loginAs } = await setup();

    const otherGraphName = genID('otherFedGraph');
    await createFederatedGraph(
      client,
      otherGraphName,
      DEFAULT_NAMESPACE,
      [joinLabel(genUniqueLabel())],
      'http://localhost:3003',
    );
    const otherGraph = await client.getFederatedGraphByName({ name: otherGraphName, namespace: DEFAULT_NAMESPACE });

    loginAs({ role: 'graph-viewer', resources: [otherGraph.graph!.targetId] }, approverOf(employeesTargetId));

    expect(await approveCheck(client, otherGraphName, checkId)).toEqual([
      EnumStatusCode.ERROR_NOT_AUTHORIZED,
      EnumStatusCode.ERROR_NOT_AUTHORIZED,
      EnumStatusCode.ERR_NOT_FOUND,
      EnumStatusCode.ERR_NOT_FOUND,
    ]);
  });

  test('Check approver without read access to a graph cannot tell which checks belong to it', async () => {
    const { client, checkId, employeesTargetId, graphViewer, approverOf, loginAs } = await setup();

    const otherGraphName = genID('otherFedGraph');
    await createFederatedGraph(
      client,
      otherGraphName,
      DEFAULT_NAMESPACE,
      [joinLabel(genUniqueLabel())],
      'http://localhost:3003',
    );

    loginAs(graphViewer, approverOf(employeesTargetId));

    expect(await approveCheck(client, otherGraphName, checkId)).toEqual(denied);
  });

  test('Check approver without graph read access cannot approve the check', async () => {
    const { client, graphName, checkId, employeesTargetId, approverOf, loginAs } = await setup();

    loginAs(approverOf(employeesTargetId));

    expect(await approveCheck(client, graphName, checkId)).toEqual(denied);
  });

  test('Check approver of another subgraph cannot approve the check', async () => {
    const { client, graphName, checkId, teamsTargetId, graphViewer, approverOf, loginAs } = await setup();

    loginAs(graphViewer, approverOf(teamsTargetId));

    expect(await approveCheck(client, graphName, checkId)).toEqual(denied);
  });

  test('Subgraph admin of the checked subgraph cannot approve the check', async () => {
    const { client, graphName, checkId, employeesTargetId, teamsTargetId, graphViewer, loginAs } = await setup();

    loginAs(graphViewer, { role: 'subgraph-admin', resources: [employeesTargetId, teamsTargetId] });

    expect(await approveCheck(client, graphName, checkId)).toEqual(denied);
    expect(await ignoreOperations(client, graphName, checkId)).toEqual(ignoreDenied);
  });

  test('Check approver must approve operation overrides through a check that reports them', async () => {
    const { client, graphName, checkId, employeesTargetId, graphViewer, approverOf, loginAs } = await setup();
    const operation = { graphName, namespace: DEFAULT_NAMESPACE, operationHash: 'hash1', operationName: 'op1' };

    loginAs(graphViewer, approverOf(employeesTargetId));

    const withoutCheck = await client.createOperationOverrides({ ...operation, changes: [employeesChange] });
    const removeWithoutCheck = await client.removeOperationOverrides({ ...operation, changes: [employeesChange] });
    const changeNotInCheck = await client.createOperationOverrides({
      ...operation,
      checkId,
      changes: [{ changeType: 'FIELD_REMOVED', path: 'Query.teams' }],
    });
    const operationNotInCheck = await client.createOperationOverrides({
      ...operation,
      operationHash: 'hash2',
      checkId,
      changes: [employeesChange],
    });

    expect(withoutCheck.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    expect(removeWithoutCheck.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    expect(changeNotInCheck.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    expect(operationNotInCheck.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('Check approver granted specific subgraphs cannot ignore operations, even when they are every subgraph of the namespace', async () => {
    const { client, graphName, checkId, employeesTargetId, teamsTargetId, graphViewer, approverOf, loginAs } =
      await setup();

    loginAs(graphViewer, approverOf(employeesTargetId, teamsTargetId));

    expect(await ignoreOperations(client, graphName, checkId)).toEqual(ignoreDenied);
  });

  test('Graph admin can ignore operations', async () => {
    const { client, graphName, checkId, graphAdmin, loginAs } = await setup();

    loginAs(graphAdmin);

    expect(await ignoreOperations(client, graphName, checkId)).toEqual(ignoreAllowed);
  });

  test('Check approver granted the namespace of the graph with graph read access can ignore operations', async () => {
    const { client, graphName, checkId, graphViewer, namespaceApprover, loginAs } = await setup();

    loginAs(graphViewer, namespaceApprover);

    expect(await ignoreOperations(client, graphName, checkId)).toEqual(ignoreAllowed);
  });

  test('Check approver granted every namespace with graph read access can ignore operations', async () => {
    const { client, graphName, checkId, graphViewer, everyNamespaceApprover, loginAs } = await setup();

    loginAs(graphViewer, everyNamespaceApprover);

    expect(await ignoreOperations(client, graphName, checkId)).toEqual(ignoreAllowed);
  });

  test('Check approver granted the namespace of the graph without graph read access cannot ignore operations', async () => {
    const { client, graphName, checkId, namespaceApprover, loginAs } = await setup();

    loginAs(namespaceApprover);

    expect(await ignoreOperations(client, graphName, checkId)).toEqual(ignoreDenied);
  });

  test('Check approver granted another namespace cannot ignore operations or approve checks of the graph', async () => {
    const { client, graphName, checkId, graphViewer, loginAs } = await setup();

    const otherNamespace = genID('namespace').toLowerCase();
    const createNamespaceResp = await client.createNamespace({ name: otherNamespace });
    expect(createNamespaceResp.response?.code).toBe(EnumStatusCode.OK);
    const namespaces = await client.getNamespaces({});
    const otherNamespaceId = namespaces.namespaces.find((n) => n.name === otherNamespace)!.id;

    loginAs(graphViewer, { role: 'subgraph-check-approver', namespaces: [otherNamespaceId] });

    expect(await ignoreOperations(client, graphName, checkId)).toEqual(ignoreDenied);
    expect(await approveCheck(client, graphName, checkId)).toEqual(denied);
  });

  test('Check approver granted the namespace of the graph can approve the check', async () => {
    const { client, graphName, checkId, graphViewer, namespaceApprover, loginAs } = await setup();

    loginAs(graphViewer, namespaceApprover);

    expect(await approveCheck(client, graphName, checkId)).toEqual(allowed);
  });

  test('Check approver granted the namespace of the graph can manage operation overrides without a check', async () => {
    const { client, graphName, graphViewer, namespaceApprover, loginAs } = await setup();
    // An operation and a change that no check reported, as on the Overrides page of the graph.
    const operation = { graphName, namespace: DEFAULT_NAMESPACE, operationHash: 'hash2' };
    const teamsChange = { changeType: 'FIELD_REMOVED', path: 'Query.teams' };

    loginAs(graphViewer, namespaceApprover);

    const created = await client.createOperationOverrides({
      ...operation,
      operationName: 'op2',
      changes: [teamsChange],
    });
    expect(created.response?.code).toBe(EnumStatusCode.OK);

    const overrides = await client.getOperationOverrides(operation);
    expect(overrides.changes.map((c) => ({ changeType: c.changeType, path: c.path }))).toEqual([teamsChange]);

    const removed = await client.removeOperationOverrides({ ...operation, changes: [teamsChange] });
    expect(removed.response?.code).toBe(EnumStatusCode.OK);
  });

  test('Ignoring all operations of a check through a graph the check does not belong to is not found', async () => {
    const { client, checkId, loginAs } = await setup();

    const otherGraphName = genID('otherFedGraph');
    await createFederatedGraph(
      client,
      otherGraphName,
      DEFAULT_NAMESPACE,
      [joinLabel(genUniqueLabel())],
      'http://localhost:3003',
    );

    loginAs({ role: 'graph-admin' });

    const response = await client.createIgnoreOverridesForAllOperations({
      graphName: otherGraphName,
      namespace: DEFAULT_NAMESPACE,
      checkId,
    });
    expect(response.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
  });

  test('Check approver must be granted every subgraph of a multi-subgraph check', async () => {
    const {
      client,
      graphName,
      employeesName,
      teamsName,
      employeesTargetId,
      teamsTargetId,
      graphViewer,
      approverOf,
      createProposalCheck,
      loginAs,
    } = await setup();
    const checkId = await createProposalCheck([
      {
        name: employeesName,
        schemaSDL: 'type Query { employees: [Employee] } type Employee { id: Int! }',
        isNew: false,
      },
      { name: teamsName, schemaSDL: 'type Query { teams: [Team] } type Team { id: Int! }', isNew: false },
    ]);

    loginAs(graphViewer, approverOf(employeesTargetId));
    expect(await forceCheckSuccess(client, graphName, checkId)).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);

    loginAs(graphViewer, approverOf(employeesTargetId, teamsTargetId));
    expect(await forceCheckSuccess(client, graphName, checkId)).toBe(EnumStatusCode.OK);
  });

  test('Check approver must be granted every subgraph of a multi-subgraph check that stopped early', async () => {
    const {
      client,
      graphName,
      employeesName,
      teamsName,
      employeesTargetId,
      teamsTargetId,
      graphViewer,
      approverOf,
      loginAs,
    } = await setup();
    // The check stops at the invalid schema of the first subgraph, before it gets to the second one.
    const proposal = await client.createProposal({
      federatedGraphName: graphName,
      namespace: DEFAULT_NAMESPACE,
      name: genID('proposal'),
      namingConvention: ProposalNamingConvention.INCREMENTAL,
      origin: ProposalOrigin.INTERNAL,
      subgraphs: [
        { name: teamsName, schemaSDL: 'type Query { teams: [Team }', isNew: false, isDeleted: false, labels: [] },
        {
          name: employeesName,
          schemaSDL: 'type Query { employees: [Employee] } type Employee { id: Int! }',
          isNew: false,
          isDeleted: false,
          labels: [],
        },
      ],
    });
    expect(proposal.checkId).not.toBe('');

    loginAs(graphViewer, approverOf(teamsTargetId));
    expect(await forceCheckSuccess(client, graphName, proposal.checkId)).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);

    loginAs(graphViewer, approverOf(employeesTargetId, teamsTargetId));
    expect(await forceCheckSuccess(client, graphName, proposal.checkId)).toBe(EnumStatusCode.OK);
  });

  test('Check approver granted specific subgraphs cannot approve a check that includes a new subgraph', async () => {
    const {
      client,
      graphName,
      employeesName,
      employeesTargetId,
      teamsTargetId,
      graphViewer,
      graphAdmin,
      approverOf,
      createProposalCheck,
      loginAs,
    } = await setup();
    const checkId = await createProposalCheck([
      {
        name: employeesName,
        schemaSDL: 'type Query { employees: [Employee] } type Employee { id: Int! }',
        isNew: false,
      },
      { name: genID('products'), schemaSDL: 'type Query { products: [String!]! }', isNew: true },
    ]);

    loginAs(graphViewer, approverOf(employeesTargetId, teamsTargetId));
    expect(await forceCheckSuccess(client, graphName, checkId)).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);

    loginAs(graphAdmin);
    expect(await forceCheckSuccess(client, graphName, checkId)).toBe(EnumStatusCode.OK);
  });

  test('Check approver granted the namespace of the graph can approve a check that includes a new subgraph', async () => {
    const { client, graphName, employeesName, graphViewer, namespaceApprover, createProposalCheck, loginAs } =
      await setup();
    const checkId = await createProposalCheck([
      {
        name: employeesName,
        schemaSDL: 'type Query { employees: [Employee] } type Employee { id: Int! }',
        isNew: false,
      },
      { name: genID('products'), schemaSDL: 'type Query { products: [String!]! }', isNew: true },
    ]);

    loginAs(graphViewer, namespaceApprover);

    expect(await forceCheckSuccess(client, graphName, checkId)).toBe(EnumStatusCode.OK);
    const summary = await client.getCheckSummary({ graphName, namespace: DEFAULT_NAMESPACE, checkId });
    expect(summary.canOverrideCheckChanges).toBe(true);
    expect(summary.check?.isForcedSuccess).toBe(true);
  });

  test('Check responses report what the user can do with the check', async () => {
    const {
      client,
      graphName,
      checkId,
      employeesTargetId,
      graphViewer,
      graphAdmin,
      approverOf,
      namespaceApprover,
      loginAs,
    } = await setup();
    const everythingAllowed = {
      summaryCanOverrideCheckChanges: true,
      operationsCanOverrideCheckChanges: true,
      operationsCanIgnoreOperations: true,
      overridesCanManageOverrides: true,
    };
    const checkApprover = {
      summaryCanOverrideCheckChanges: true,
      operationsCanOverrideCheckChanges: true,
      operationsCanIgnoreOperations: false,
      overridesCanManageOverrides: false,
    };
    const reader = {
      summaryCanOverrideCheckChanges: false,
      operationsCanOverrideCheckChanges: false,
      operationsCanIgnoreOperations: false,
      overridesCanManageOverrides: false,
    };

    loginAs({ role: 'organization-admin' });
    expect(await permissionFlags(client, graphName, checkId)).toEqual(everythingAllowed);

    loginAs(graphAdmin);
    expect(await permissionFlags(client, graphName, checkId)).toEqual(everythingAllowed);

    loginAs(graphViewer, approverOf(employeesTargetId));
    expect(await permissionFlags(client, graphName, checkId)).toEqual(checkApprover);

    loginAs(graphViewer, namespaceApprover);
    expect(await permissionFlags(client, graphName, checkId)).toEqual(everythingAllowed);

    loginAs(graphViewer);
    expect(await permissionFlags(client, graphName, checkId)).toEqual(reader);
  });
});
