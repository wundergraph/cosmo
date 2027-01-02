import { randomUUID } from 'node:crypto';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  PlatformService,
  ProposalNamingConvention,
  ProposalOrigin,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { desc, eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, onTestFinished, test } from 'vitest';
import { serviceCalls } from '../../src/core/services/HubGrantCalls.js';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { hubServiceSecret } from '../signed-in-server.js';
import {
  createFederatedGraph,
  createThenPublishSubgraph,
  DEFAULT_ROUTER_URL,
  DEFAULT_SUBGRAPH_URL_ONE,
} from '../test-util.js';
import { bearer, inDays, startHubServer, type HubServer } from './hub-server.js';

type Headers = Record<string, string>;
type Client = ReturnType<HubServer['platform']>;

const shop = { name: genID('graph'), subgraph: genID('subgraph') };

let dbname = '';
let app: HubServer;
let analytics: Awaited<ReturnType<typeof startEmptyAnalytics>>;

const alice = () => app.setup.users.adminAliceCompanyA;
const jim = () => app.setup.users.adminJimCompanyB!;

const asHub = (organizationId: string, headers: Headers = {}) =>
  app.platform({
    'cosmo-hub-service-secret': hubServiceSecret,
    'cosmo-hub-organization-id': organizationId,
    ...headers,
  });

async function startEmptyAnalytics() {
  const server = createServer((_, res) => {
    res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ meta: [], data: [], rows: 0 }));
  });
  await new Promise<void>((resolve) => server.listen(0, resolve));
  return {
    dsn: `http://default:changeme@localhost:${(server.address() as AddressInfo).port}?database=cosmo`,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

const proposal = () => ({
  federatedGraphName: shop.name,
  namespace: 'default',
  name: genID('proposal'),
  namingConvention: ProposalNamingConvention.NORMAL,
  origin: ProposalOrigin.EXTERNAL,
  subgraphs: [
    {
      name: shop.subgraph,
      schemaSDL: 'type Query { hello: String! world: String! }',
      isDeleted: false,
      isNew: false,
      labels: [],
    },
  ],
});

const stateOf = (proposalName: string, value: string) => ({
  proposalName,
  federatedGraphName: shop.name,
  namespace: 'default',
  updateAction: { case: 'state' as const, value },
});

const listOfProposals = () => ({
  federatedGraphName: shop.name,
  namespace: 'default',
  startDate: inDays(-1),
  endDate: inDays(1),
});

const latestAuditLog = async (auditAction: 'proposal.created' | 'proposal.approved') => {
  const [entry] = await app.db
    .select()
    .from(schema.auditLogs)
    .where(eq(schema.auditLogs.auditAction, auditAction))
    .orderBy(desc(schema.auditLogs.createdAt))
    .limit(1);
  return entry;
};

const codeOf = async (client: Client) =>
  (await client.getNamespaceProposalConfig({ namespace: 'default' })).response?.code;

describe('Hub as itself for one organization', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    analytics = await startEmptyAnalytics();
    app = await startHubServer({
      dbname,
      enabledFeatures: ['proposals'],
      config: { clickhouseDsn: analytics.dsn },
    });
    const { client } = app.setup;
    const team = { key: 'team', value: 'shop' };
    const sdl = 'type Query { hello: String! }';
    await createThenPublishSubgraph(client, shop.subgraph, 'default', sdl, [team], DEFAULT_SUBGRAPH_URL_ONE);
    await createFederatedGraph(client, shop.name, 'default', ['team=shop'], DEFAULT_ROUTER_URL);
    const enabled = await client.enableProposalsForNamespace({ namespace: 'default', enableProposals: true });
    expect(enabled.response?.code).toBe(EnumStatusCode.OK);
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await analytics.close();
    await afterAllSetup(dbname);
  });

  test('Hub reads the proposal settings of a namespace', async () => {
    const answer = await asHub(alice().organizationId).getNamespaceProposalConfig({ namespace: 'default' });

    expect(answer).toMatchObject({ response: { code: EnumStatusCode.OK }, enabled: true });
  });

  test('Hub reads the operations and the clients of a graph', async () => {
    const hub = asHub(alice().organizationId);
    const graph = { federatedGraphName: shop.name, namespace: 'default' };

    expect(await hub.getOperations(graph)).toMatchObject({ response: { code: EnumStatusCode.OK }, operations: [] });
    expect(await hub.getClientsFromAnalytics(graph)).toMatchObject({
      response: { code: EnumStatusCode.OK },
      clients: [],
    });
  });

  test('Hub creates, reads, lists, changes and approves a proposal, and the audit log names the system', async () => {
    const hub = asHub(alice().organizationId);
    const asSystem = { actorId: null, actorType: 'system', actorDisplayName: 'Hub', apiKeyName: null, agentName: null };

    const created = await hub.createProposal(proposal());
    expect(created.response?.code).toBe(EnumStatusCode.OK);
    expect(await latestAuditLog('proposal.created')).toMatchObject({
      ...asSystem,
      auditableDisplayName: created.proposalName,
    });

    const updated = await hub.updateProposal({
      ...stateOf(created.proposalName, ''),
      updateAction: { case: 'updatedSubgraphs', value: { subgraphs: proposal().subgraphs } },
    });
    expect(updated.response?.code).toBe(EnumStatusCode.OK);

    const approved = await hub.updateProposal(stateOf(created.proposalName, 'APPROVED'));
    expect(approved.response?.code).toBe(EnumStatusCode.OK);
    expect(await latestAuditLog('proposal.approved')).toMatchObject({
      ...asSystem,
      auditableDisplayName: created.proposalName,
    });

    const read = await hub.getProposal({ proposalId: created.proposalId });
    expect(read.proposal).toMatchObject({ id: created.proposalId, state: 'APPROVED', createdByEmail: '' });
    const { proposals } = await hub.getProposalsByFederatedGraph(listOfProposals());
    expect(proposals.map(({ id }) => id)).toContain(created.proposalId);
  });

  test('Hub creates no proposal of Studio', async () => {
    const answer = await asHub(alice().organizationId).createProposal({
      ...proposal(),
      origin: ProposalOrigin.INTERNAL,
    });

    expect(answer.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('Every call outside the list is refused', async () => {
    const hub = asHub(alice().organizationId);
    const methods = (Object.keys(PlatformService.method) as (keyof Client)[]).filter((name) => !serviceCalls.has(name));

    const open: string[] = [];
    for (const name of methods) {
      const call = hub[name] as (req: object) => Promise<{ response?: { code: number } }>;
      const code = await call({}).then(
        (answer) => answer.response?.code,
        () => 'failed',
      );
      if (code !== EnumStatusCode.ERROR_NOT_AUTHORIZED) {
        open.push(`${name}: ${code}`);
      }
    }

    expect(methods.length).toBeGreaterThan(100);
    expect(open).toEqual([]);
  }, 60_000);

  test('The graphs and proposals of another organization are not found', async () => {
    const created = await asHub(alice().organizationId).createProposal(proposal());
    const ofJim = asHub(jim().organizationId);
    const [{ id: namespaceId }] = await app.db
      .select({ id: schema.namespaces.id })
      .from(schema.namespaces)
      .where(eq(schema.namespaces.organizationId, jim().organizationId));
    await app.db
      .insert(schema.namespaceConfig)
      .values({ namespaceId, enableProposals: true })
      .onConflictDoUpdate({ target: schema.namespaceConfig.namespaceId, set: { enableProposals: true } });

    const answers = [
      await ofJim.getProposal({ proposalId: created.proposalId }),
      await ofJim.getOperations({ federatedGraphName: shop.name, namespace: 'default' }),
      await ofJim.getClientsFromAnalytics({ federatedGraphName: shop.name, namespace: 'default' }),
      await ofJim.createProposal(proposal()),
      await ofJim.updateProposal(stateOf(created.proposalName, 'APPROVED')),
    ];

    expect(answers.map(({ response }) => response?.code)).toEqual(answers.map(() => EnumStatusCode.ERR_NOT_FOUND));
  });

  test.each([
    ['an empty', () => ''],
    ['an unreadable', () => 'acme'],
    ['an unknown', () => randomUUID()],
  ])('Hub is refused for %s organization', async (_, organizationId) => {
    expect(await codeOf(asHub(organizationId()))).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('Hub is refused for a deactivated organization', async () => {
    const setDeactivated = (isDeactivated: boolean) =>
      app.db
        .update(schema.organizations)
        .set({ isDeactivated })
        .where(eq(schema.organizations.id, alice().organizationId));
    onTestFinished(async () => {
      await setDeactivated(false);
    });
    expect(await codeOf(asHub(alice().organizationId))).toBe(EnumStatusCode.OK);

    await setDeactivated(true);

    expect(await codeOf(asHub(alice().organizationId))).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('The organization without the secret of Hub, or with a wrong one, opens nothing, also beside a valid cookie', async () => {
    const organization = { 'cosmo-hub-organization-id': alice().organizationId };
    const { cookie } = await app.signIn(alice().email);

    for (const headers of [
      {},
      { 'cosmo-hub-service-secret': '' },
      { 'cosmo-hub-service-secret': 'x'.repeat(hubServiceSecret.length) },
      { cookie, 'cosmo-org-slug': alice().organizationSlug },
    ] as Headers[]) {
      expect(await codeOf(app.platform({ ...organization, ...headers }))).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
    }
  });

  test('The secret of Hub without an organization opens nothing', async () => {
    const answer = await codeOf(app.platform({ 'cosmo-hub-service-secret': hubServiceSecret }));

    expect(answer).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
  });

  test('Hub never acts as itself when the call also carries the credential of a person', async () => {
    const { cookie } = await app.signIn(alice().email);

    for (const credential of [{ cookie }, bearer('wg_unknown'), { 'cosmo-hub-grant': randomUUID() }]) {
      expect(await codeOf(asHub(alice().organizationId, credential))).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
    }
  });

  test('The routes for a person stay closed to Hub as itself', async () => {
    const answer = await app.access({ 'cosmo-hub-organization-id': alice().organizationId });

    expect(answer.statusCode).toBe(401);
  });
});
