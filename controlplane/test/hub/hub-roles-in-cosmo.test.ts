import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { ProposalNamingConvention, ProposalOrigin } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { joinLabel } from '@wundergraph/cosmo-shared';
import { afterAll, beforeAll, describe, expect, test, vi } from 'vitest';
import { ClickHouseClient } from '../../src/core/clickhouse/index.js';
import { OrganizationGroupRepository } from '../../src/core/repositories/OrganizationGroupRepository.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { RBACEvaluator } from '../../src/core/services/RBACEvaluator.js';
import {
  afterAllSetup,
  beforeAllSetup,
  createTestGroup,
  createTestRBACEvaluator,
  genID,
  genUniqueLabel,
} from '../../src/core/test-util.js';
import type { OrganizationRole } from '../../src/db/models.js';
import {
  createFederatedGraph,
  createNamespace,
  createOrganizationGroup,
  createThenPublishSubgraph,
  DEFAULT_ROUTER_URL,
  DEFAULT_SUBGRAPH_URL_ONE,
  SetupTest,
} from '../test-util.js';

vi.mock('../../src/core/clickhouse/index.js', () => {
  const ClickHouseClient = vi.fn();
  ClickHouseClient.prototype.queryPromise = vi.fn();

  return { ClickHouseClient };
});

const hubRoles = ['hub-admin', 'hub-editor', 'hub-viewer'] as const;

let dbname = '';
let setup: Awaited<ReturnType<typeof SetupTest>>;

const createGraph = async (namespace: string) => {
  const subgraphName = genID('subgraph');
  const graphName = genID('graph');
  const label = genUniqueLabel('label');
  await createThenPublishSubgraph(
    setup.client,
    subgraphName,
    namespace,
    'type Query { hello: String! }',
    [label],
    DEFAULT_SUBGRAPH_URL_ONE,
  );
  await createFederatedGraph(setup.client, graphName, namespace, [joinLabel(label)], DEFAULT_ROUTER_URL);
  const { graph } = await setup.client.getFederatedGraphByName({ name: graphName, namespace });

  return { graphName, subgraphName, namespace, targetId: graph!.targetId };
};

const createOwnNamespace = async () => {
  const name = genID('ns').toLowerCase();
  await createNamespace(setup.client, name);
  const { namespaces } = await setup.client.getNamespaces({});

  return { name, id: namespaces.find((namespace) => namespace.name === name)!.id };
};

const actWith = (rbac: RBACEvaluator) => {
  setup.authenticator.changeUserWithSuppliedContext({
    ...setup.users.adminAliceCompanyA,
    auth: 'cookie',
    rbac,
    isFromHub: true,
  });
};

const actAsAdmin = () => {
  setup.authenticator.changeUserWithSuppliedContext(setup.users.adminAliceCompanyA);
};

const rulesOf = async (groupId: string) => {
  const group = await new OrganizationGroupRepository(setup.server.db).byId({
    groupId,
    organizationId: setup.users.adminAliceCompanyA.organizationId,
  });
  return group!.rules;
};

const propose = async (rules: Parameters<typeof createTestGroup>, origin = ProposalOrigin.EXTERNAL) => {
  actAsAdmin();
  const namespace = await createOwnNamespace();
  const graph = await createGraph(namespace.name);
  await setup.client.enableProposalsForNamespace({ namespace: namespace.name, enableProposals: true });
  const scoped = rules.map((rule) => ({
    ...rule,
    namespaces: rule.namespaces ? [namespace.id] : [],
    resources: rule.resources ? [graph.targetId] : [],
  }));
  actWith(createTestRBACEvaluator(createTestGroup(...scoped)));

  const answer = await setup.client.createProposal({
    federatedGraphName: graph.graphName,
    namespace: namespace.name,
    name: genID('proposal'),
    namingConvention: ProposalNamingConvention.NORMAL,
    origin,
    subgraphs: [
      {
        name: graph.subgraphName,
        schemaSDL: 'type Query { hello: String! world: String! }',
        isDeleted: false,
        isNew: false,
        labels: [],
      },
    ],
  });
  return { graph, answer };
};

const close = (graph: { graphName: string; namespace: string }, proposalName: string, client: string) =>
  setup.client.updateProposal(
    {
      proposalName,
      federatedGraphName: graph.graphName,
      namespace: graph.namespace,
      updateAction: { case: 'state', value: 'CLOSED' },
    },
    { headers: { 'x-cosmo-client': client } },
  );

const lists = async (rules: Parameters<typeof createTestGroup>) => {
  const rbac = createTestRBACEvaluator(createTestGroup(...rules));
  actWith(rbac);
  const { namespaces } = await setup.client.getNamespaces({});
  const { namespaces: workspace } = await setup.client.getWorkspace({});
  const { graphs } = await setup.client.getFederatedGraphs({});
  const { graphs: subgraphs } = await setup.client.getSubgraphs({});
  const { organizations } = await setup.client.listOrganizations({});
  const resources = await setup.client.getUserAccessibleResources({});
  return {
    namespaces: namespaces.map(({ name }) => name).sort(),
    workspace: workspace.map(({ name }) => name).sort(),
    graphs: graphs.map(({ name }) => name).sort(),
    subgraphs: subgraphs.map(({ name }) => name).sort(),
    organizations: organizations.map(({ roles }) => roles),
    resources: [resources.namespaces, resources.federatedGraphs, resources.subgraphs].map((items) => items.length),
    roles: rbac.roles,
    scope: [rbac.namespaces, rbac.resources],
  };
};

const save = async (rules: { role: string; namespaces?: string[]; resources?: string[] }[]) => {
  const created = await createOrganizationGroup(setup.client, genID('group'), { role: 'graph-viewer' });
  const { response } = await setup.client.updateOrganizationGroup({ groupId: created.groupId, rules });
  return { code: response?.code, rules: await rulesOf(created.groupId) };
};

describe('The roles for Hub in Cosmo', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    setup = await SetupTest({
      dbname,
      chClient: new ClickHouseClient(),
      setupBilling: { plan: 'enterprise' },
      enabledFeatures: ['proposals', 'rbac'],
    });
    await new OrganizationRepository(setup.server.log, setup.server.db).updateFeature({
      organizationId: setup.users.adminAliceCompanyA.organizationId,
      id: 'federated-graphs',
      enabled: true,
      limit: 1000,
    });
  }, 60_000);

  afterAll(async () => {
    await setup.server.close();
    await afterAllSetup(dbname);
  });

  describe('A rule that is limited to one namespace or graph', () => {
    test.each(hubRoles)('The rule of %s goes when its last namespace is deleted', async (role) => {
      actAsAdmin();
      const kept = await createOwnNamespace();
      const deleted = await createOwnNamespace();
      const group = await createOrganizationGroup(setup.client, genID('group'), {
        role,
        namespaces: [kept.id, deleted.id],
      });

      await setup.client.deleteNamespace({ name: deleted.name });
      expect(await rulesOf(group.groupId)).toEqual([{ role, namespaces: [kept.id], resources: [] }]);

      await setup.client.deleteNamespace({ name: kept.name });
      expect(await rulesOf(group.groupId)).toEqual([]);
    });

    test.each(hubRoles)('The rule of %s goes when its last graph is deleted', async (role) => {
      actAsAdmin();
      const { graphName, namespace, targetId } = await createGraph('default');
      const group = await createOrganizationGroup(setup.client, genID('group'), { role, resources: [targetId] });

      const deleted = await setup.client.deleteFederatedGraph({ name: graphName, namespace });

      expect(deleted.response?.code).toBe(EnumStatusCode.OK);
      expect(await rulesOf(group.groupId)).toEqual([]);
    });

    test('The rule of a role of Cosmo stays when its last namespace is deleted, as before', async () => {
      actAsAdmin();
      const namespace = await createOwnNamespace();
      const group = await createOrganizationGroup(setup.client, genID('group'), {
        role: 'graph-viewer',
        namespaces: [namespace.id],
      });

      await setup.client.deleteNamespace({ name: namespace.name });

      expect(await rulesOf(group.groupId)).toEqual([{ role: 'graph-viewer', namespaces: [], resources: [] }]);
    });
  });

  describe('Saving a group', () => {
    test('A role for Hub keeps its namespaces and its graphs', async () => {
      actAsAdmin();
      const namespace = await createOwnNamespace();
      const { targetId } = await createGraph('default');

      const saved = await save([{ role: 'hub-editor', namespaces: [namespace.id], resources: [targetId] }]);

      expect(saved.rules).toEqual([{ role: 'hub-editor', namespaces: [namespace.id], resources: [targetId] }]);
    });

    test('A role for Hub on everything stays on everything beside the same role on one graph', async () => {
      actAsAdmin();
      const { targetId } = await createGraph('default');

      const saved = await save([{ role: 'hub-editor' }, { role: 'hub-editor', resources: [targetId] }]);

      expect(saved.rules).toEqual([{ role: 'hub-editor', namespaces: [], resources: [] }]);
    });

    test('An unknown role is refused before anything changes', async () => {
      actAsAdmin();

      const saved = await save([{ role: 'organization-viewer' }, { role: 'hub-owner' }]);

      expect(saved.code).toBe(EnumStatusCode.ERR_BAD_REQUEST);
      expect(saved.rules).toEqual([{ role: 'graph-viewer', namespaces: [], resources: [] }]);
    });
  });

  describe('What a person sees in Studio', () => {
    test.each(
      hubRoles.flatMap((role) => ['everything', 'another namespace', 'another graph'].map((scope) => [role, scope])),
    )('The lists stay the same when %s on %s is added', async (role, scope) => {
      actAsAdmin();
      const own = await createOwnNamespace();
      const other = await createOwnNamespace();
      await createGraph(own.name);
      const { targetId } = await createGraph(other.name);
      const cosmoRules = [
        { role: 'namespace-viewer', namespaces: [own.id] },
        { role: 'graph-viewer', namespaces: [own.id] },
        { role: 'subgraph-viewer', namespaces: [own.id] },
      ];
      const hubRule = {
        role,
        namespaces: scope === 'another namespace' ? [other.id] : [],
        resources: scope === 'another graph' ? [targetId] : [],
      };
      const before = await lists(cosmoRules);
      const after = await lists([...cosmoRules, hubRule]);

      expect(before.namespaces).toEqual([own.name]);
      expect(before.graphs).toHaveLength(1);
      expect(after).toEqual(before);
    });
  });

  describe('A proposal', () => {
    test.each<{ role: OrganizationRole; namespaces?: string[]; resources?: string[] }>([
      { role: 'hub-admin' },
      { role: 'hub-editor' },
      { role: 'hub-editor', namespaces: ['its own'] },
      { role: 'hub-editor', resources: ['the graph'] },
      { role: 'namespace-admin', namespaces: ['its own'] },
    ])('A person who may edit in Hub through %o can create and close a proposal that comes from Hub', async (rule) => {
      const { graph, answer } = await propose([rule]);
      expect(answer.response?.code).toBe(EnumStatusCode.OK);

      const closed = await close(graph, answer.proposalName, 'cosmo-hub');

      expect(closed.response?.code).toBe(EnumStatusCode.OK);
    });

    test.each<OrganizationRole>(['hub-viewer', 'subgraph-publisher', 'organization-viewer'])(
      'A person with only %s cannot create a proposal',
      async (role) => {
        const { answer } = await propose([{ role }]);

        expect(answer.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      },
    );

    test('An editor in Hub cannot create or close a proposal of Cosmo', async () => {
      const refused = await propose([{ role: 'hub-editor' }], ProposalOrigin.INTERNAL);
      expect(refused.answer.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);

      const { graph, answer } = await propose([{ role: 'graph-admin' }], ProposalOrigin.INTERNAL);
      actWith(createTestRBACEvaluator(createTestGroup({ role: 'hub-editor' })));
      const closed = await close(graph, answer.proposalName, 'cosmo-cli');

      expect(closed.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    });
  });
});
