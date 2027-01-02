import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { ProposalNamingConvention, ProposalOrigin } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { hubServiceSecret } from '../signed-in-server.js';
import {
  createFederatedGraph,
  createNamespace,
  createThenPublishSubgraph,
  DEFAULT_ROUTER_URL,
  DEFAULT_SUBGRAPH_URL_ONE,
} from '../test-util.js';
import { bearer, inDays, startHubServer, type HubServer } from './hub-server.js';

type Client = ReturnType<HubServer['platform']>;

type Answer = { response?: { code: EnumStatusCode } };

let dbname = '';
let app: HubServer;

const createSubgraph = async (namespace = 'default') => {
  const name = genID('subgraph');
  const label = { key: 'team', value: genID('team') };
  await createThenPublishSubgraph(
    app.setup.client,
    name,
    namespace,
    'type Query { hello: String! }',
    [label],
    DEFAULT_SUBGRAPH_URL_ONE,
  );
  return { name, label };
};

const createMonograph = async () => {
  const name = genID('monograph');
  const created = await app.setup.client.createMonograph({
    name,
    namespace: 'default',
    routingUrl: DEFAULT_ROUTER_URL,
    graphUrl: DEFAULT_SUBGRAPH_URL_ONE,
  });
  expect(created.response?.code).toBe(EnumStatusCode.OK);
  return name;
};

const createGraphForProposals = async () => {
  const namespace = genID('ns').toLowerCase();
  await createNamespace(app.setup.client, namespace);
  const { name: subgraph, label } = await createSubgraph(namespace);
  const graph = genID('graph');
  await createFederatedGraph(app.setup.client, graph, namespace, [`team=${label.value}`], DEFAULT_ROUTER_URL);
  await app.setup.client.enableProposalsForNamespace({ namespace, enableProposals: true });
  return { namespace, graph, subgraph };
};

const changed = (name: string, field: string) => [
  { name, schemaSDL: `type Query { hello: String! ${field}: String! }`, isDeleted: false, isNew: false, labels: [] },
];

const proposalFor = ({ namespace, graph, subgraph }: Awaited<ReturnType<typeof createGraphForProposals>>) => ({
  federatedGraphName: graph,
  namespace,
  name: genID('proposal'),
  namingConvention: ProposalNamingConvention.NORMAL,
  origin: ProposalOrigin.EXTERNAL,
  subgraphs: changed(subgraph, 'world'),
});

const createProposal = async () => {
  const target = await createGraphForProposals();
  const { proposalName } = await app.setup.client.createProposal(proposalFor(target));
  return { ...target, proposalName };
};

const table: {
  call: string;
  entry: string;
  isOpenToAgents: boolean;
  prepare: () => Promise<(client: Client) => Promise<Answer>>;
}[] = [
  {
    call: 'createProposal',
    entry: 'proposal.created',
    isOpenToAgents: true,
    prepare: async () => {
      const target = await createGraphForProposals();
      return (client) => client.createProposal(proposalFor(target));
    },
  },
  {
    call: 'updateProposal with new subgraphs',
    entry: 'proposal.updated',
    isOpenToAgents: true,
    prepare: async () => {
      const { namespace, graph, subgraph, proposalName } = await createProposal();
      return (client) =>
        client.updateProposal({
          namespace,
          proposalName,
          federatedGraphName: graph,
          updateAction: { case: 'updatedSubgraphs', value: { subgraphs: changed(subgraph, 'moon') } },
        });
    },
  },
  {
    call: 'updateProposal with a new state',
    entry: 'proposal.closed',
    isOpenToAgents: true,
    prepare: async () => {
      const { namespace, graph, proposalName } = await createProposal();
      return (client) =>
        client.updateProposal({
          namespace,
          proposalName,
          federatedGraphName: graph,
          updateAction: { case: 'state', value: 'CLOSED' },
        });
    },
  },
  {
    call: 'createFederatedGraph',
    entry: 'federated_graph.created',
    isOpenToAgents: false,
    prepare: () =>
      Promise.resolve((client) =>
        client.createFederatedGraph({
          name: genID('graph'),
          namespace: 'default',
          routingUrl: DEFAULT_ROUTER_URL,
          labelMatchers: ['team=nobody'],
        }),
      ),
  },
  {
    call: 'deleteFederatedGraph',
    entry: 'federated_graph.deleted',
    isOpenToAgents: false,
    prepare: async () => {
      const name = genID('graph');
      await createFederatedGraph(app.setup.client, name, 'default', ['team=nobody'], DEFAULT_ROUTER_URL);
      return (client) => client.deleteFederatedGraph({ name, namespace: 'default' });
    },
  },
  {
    call: 'createMonograph',
    entry: 'monograph.created',
    isOpenToAgents: false,
    prepare: () =>
      Promise.resolve((client) =>
        client.createMonograph({
          name: genID('monograph'),
          namespace: 'default',
          routingUrl: DEFAULT_ROUTER_URL,
          graphUrl: DEFAULT_SUBGRAPH_URL_ONE,
        }),
      ),
  },
  {
    call: 'publishMonograph',
    entry: 'monograph.updated',
    isOpenToAgents: false,
    prepare: async () => {
      const name = await createMonograph();
      return (client) =>
        client.publishMonograph({ name, namespace: 'default', schema: 'type Query { hello: String! }' });
    },
  },
  {
    call: 'deleteMonograph',
    entry: 'monograph.deleted',
    isOpenToAgents: false,
    prepare: async () => {
      const name = await createMonograph();
      return (client) => client.deleteMonograph({ name, namespace: 'default' });
    },
  },
  {
    call: 'createFederatedSubgraphs',
    entry: 'subgraph.created',
    isOpenToAgents: false,
    prepare: () =>
      Promise.resolve((client) =>
        client.createFederatedSubgraphs({
          namespace: 'default',
          subgraphs: [{ name: genID('subgraph'), routingUrl: DEFAULT_SUBGRAPH_URL_ONE, labels: [] }],
        }),
      ),
  },
  {
    call: 'publishFederatedSubgraphs',
    entry: 'subgraph.updated',
    isOpenToAgents: false,
    prepare: async () => {
      const { name } = await createSubgraph();
      return (client) =>
        client.publishFederatedSubgraphs({
          namespace: 'default',
          subgraphs: [{ name, schema: 'type Query { hello: String! world: String! }' }],
        });
    },
  },
  {
    call: 'deleteFederatedSubgraph',
    entry: 'subgraph.deleted',
    isOpenToAgents: false,
    prepare: async () => {
      const { name } = await createSubgraph();
      return (client) => client.deleteFederatedSubgraph({ subgraphName: name, namespace: 'default' });
    },
  },
  {
    call: 'createOrganizationWebhookConfig',
    entry: 'webhook_config.created',
    isOpenToAgents: false,
    prepare: () =>
      Promise.resolve((client) =>
        client.createOrganizationWebhookConfig({ endpoint: 'http://localhost:9/created', key: 'key', events: [] }),
      ),
  },
  {
    call: 'deleteOrganizationWebhookConfig',
    entry: 'webhook_config.deleted',
    isOpenToAgents: false,
    prepare: async () => {
      const { client: admin } = app.setup;
      const endpoint = `http://localhost:9/${genID('deleted')}`;
      await admin.createOrganizationWebhookConfig({ endpoint, key: 'key', events: [] });
      const { configs } = await admin.getOrganizationWebhookConfigs({});
      const { id } = configs.find((config) => config.endpoint === endpoint)!;
      return (client) => client.deleteOrganizationWebhookConfig({ id });
    },
  },
];

const entriesOf = (agentName: string) =>
  app.db.select().from(schema.auditLogs).where(eq(schema.auditLogs.agentName, agentName));

const clientWithGrant = async (kind: 'agent' | 'work', name: string) => {
  const { email, organizationId } = app.setup.users.adminAliceCompanyA;
  const { cookie } = await app.signIn(email);
  const limits = kind === 'agent' ? { actions: ['read', 'edit', 'propose'], graphs: { kind: 'all' } } : {};
  const made = await app.createGrant({ cookie }, { kind, organizationId, name, expiresAt: inDays(1), ...limits });
  expect(made.status).toBe(201);
  return app.platform({
    'cosmo-hub-service-secret': hubServiceSecret,
    ...(kind === 'agent' ? bearer(made.secret) : { 'cosmo-hub-grant': made.grant.id }),
  });
};

describe('The name of the agent in the audit log of Cosmo', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startHubServer({ dbname, enabledFeatures: ['proposals'] });
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  test.each(table)('$call for work that names an agent writes $entry with the person and the agent', async (row) => {
    const { adminAliceCompanyA: alice } = app.setup.users;
    const name = genID('agent');
    const call = await row.prepare();

    const answer = await call(await clientWithGrant('work', name));

    expect(answer.response?.code).toBe(EnumStatusCode.OK);
    expect(await entriesOf(name)).toMatchObject([
      { auditAction: row.entry, actorId: alice.userId, actorDisplayName: alice.email, actorType: 'user' },
    ]);
  });

  test.each(table.filter((row) => row.isOpenToAgents))(
    '$call with the token of an agent writes $entry with the person and the agent',
    async (row) => {
      const { adminAliceCompanyA: alice } = app.setup.users;
      const name = genID('agent');
      const call = await row.prepare();

      const answer = await call(await clientWithGrant('agent', name));

      expect(answer.response?.code).toBe(EnumStatusCode.OK);
      expect(await entriesOf(name)).toMatchObject([
        { auditAction: row.entry, actorId: alice.userId, actorDisplayName: alice.email, actorType: 'user' },
      ]);
    },
  );

  test.each(table.filter((row) => !row.isOpenToAgents))(
    '$call with the token of an agent is refused and writes nothing',
    async (row) => {
      const name = genID('agent');
      const call = await row.prepare();
      const before = await app.db.$count(
        schema.auditLogs,
        eq(schema.auditLogs.auditAction, row.entry as 'api_key.created'),
      );

      const answer = await call(await clientWithGrant('agent', name));

      expect(answer.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      expect(await entriesOf(name)).toEqual([]);
      const after = await app.db.$count(
        schema.auditLogs,
        eq(schema.auditLogs.auditAction, row.entry as 'api_key.created'),
      );
      expect(after).toBe(before);
    },
  );
});
