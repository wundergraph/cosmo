import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { eq, sql } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test, vi } from 'vitest';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { hubServiceSecret } from '../signed-in-server.js';
import { createFederatedGraph, DEFAULT_ROUTER_URL } from '../test-util.js';
import { bearer, inDays, startHubServer, type HubServer } from './hub-server.js';

type Graph = { id: string; name: string; targetId: string };

let dbname = '';
let app: HubServer;
let cookie: string;
let shop: Graph;
let blog: Graph;

const alice = () => app.setup.users.adminAliceCompanyA;

const createGraph = async (): Promise<Graph> => {
  const name = genID('graph');
  await createFederatedGraph(app.setup.client, name, 'default', ['team=nobody'], DEFAULT_ROUTER_URL);
  const { graph } = await app.setup.client.getFederatedGraphByName({ name, namespace: 'default' });
  return { id: graph!.id, name, targetId: graph!.targetId };
};

const makeToken = async (...hubGraphIds: string[]) => {
  const made = await app.createGrant(
    { cookie },
    {
      kind: 'agent',
      organizationId: alice().organizationId,
      name: 'release bot',
      actions: ['read'],
      graphs: { kind: 'chosen', graphs: hubGraphIds.map((hubGraphId) => ({ hubGraphId })) },
      expiresAt: inDays(1),
    },
  );
  expect(made.status).toBe(201);
  return bearer(made.secret);
};

const graphsOf = async (headers: Record<string, string>) => {
  const client = app.platform({ 'cosmo-hub-service-secret': hubServiceSecret, ...headers });
  const { response, graphs } = await client.getFederatedGraphs({});
  expect(response?.code).toBe(EnumStatusCode.OK);
  return graphs.map(({ name }) => name).sort();
};

const namespacesOf = async (headers: Record<string, string>) => {
  const client = app.platform({ 'cosmo-hub-service-secret': hubServiceSecret, ...headers });
  return (await client.getNamespaces({})).namespaces.map(({ name }) => name);
};

const isWaitingForLock = async () => {
  const [{ waiting }] = await app.db.execute<{ waiting: boolean }>(
    sql`select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock') as waiting`,
  );
  return waiting;
};

const link = async (hubGraphId: string, graphId: string | null, organizationId = alice().organizationId) => {
  const answer = await app.setLink(hubGraphId, { organizationId, graphId });
  return answer.statusCode;
};

describe('PUT /v1/hub/graph-links/:hubGraphId', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startHubServer({ dbname });
    ({ cookie } = await app.signIn(alice().email));
    shop = await createGraph();
    blog = await createGraph();
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  test('A token reaches a graph that was linked before the token was made', async () => {
    const hubGraphId = randomUUID();

    expect(await link(hubGraphId, shop.id)).toBe(204);

    expect(await graphsOf(await makeToken(hubGraphId))).toEqual([shop.name]);
  });

  test('A token and the work it started reach a graph that is linked later', async () => {
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);
    const work = await app.createGrant(token, {
      kind: 'work',
      organizationId: alice().organizationId,
      expiresAt: inDays(1),
    });
    const workHeaders = { 'cosmo-hub-grant': work.grant.id };
    expect([await graphsOf(token), await graphsOf(workHeaders)]).toEqual([[], []]);

    await link(hubGraphId, shop.id);

    expect([await graphsOf(token), await graphsOf(workHeaders)]).toEqual([[shop.name], [shop.name]]);
  });

  test('A changed link opens the new graph and closes the old one', async () => {
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);
    await link(hubGraphId, shop.id);

    expect(await link(hubGraphId, blog.id)).toBe(204);

    expect(await graphsOf(token)).toEqual([blog.name]);
  });

  test('A link that is taken away closes the graph, and every call may be repeated', async () => {
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);

    expect([await link(hubGraphId, shop.id), await link(hubGraphId, shop.id)]).toEqual([204, 204]);
    expect(await graphsOf(token)).toEqual([shop.name]);
    expect([await link(hubGraphId, null), await link(hubGraphId, null)]).toEqual([204, 204]);

    expect(await graphsOf(token)).toEqual([]);
  });

  test('One link counts for every token that names its graph, and for no other token', async () => {
    const [ofShop, ofBlog, unlinked] = [randomUUID(), randomUUID(), randomUUID()];
    const tokens = await Promise.all([
      makeToken(ofShop),
      makeToken(ofShop, ofBlog),
      makeToken(ofBlog, unlinked),
      makeToken(unlinked),
    ]);

    await link(ofShop, shop.id);
    await link(ofBlog, blog.id);

    expect(await Promise.all(tokens.map((token) => graphsOf(token)))).toEqual([
      [shop.name],
      [shop.name, blog.name].sort(),
      [blog.name],
      [],
    ]);
  });

  test('Two graphs in Hub may be linked to the same graph, and one of them can go without the other', async () => {
    const [first, second] = [randomUUID(), randomUUID()];
    const token = await makeToken(first, second);

    expect([await link(first, shop.id), await link(second, shop.id)]).toEqual([204, 204]);
    expect(await graphsOf(token)).toEqual([shop.name]);

    await link(first, null);
    expect(await graphsOf(token)).toEqual([shop.name]);
  });

  test('A graph that is sent with the token instead of a link opens nothing', async () => {
    const made = await app.createGrant(
      { cookie },
      {
        kind: 'agent',
        organizationId: alice().organizationId,
        name: 'release bot',
        actions: ['read'],
        graphs: { kind: 'chosen', graphs: [{ hubGraphId: randomUUID(), graphId: shop.id }] },
        expiresAt: inDays(1),
      },
    );

    expect(made.grant.graphs).toEqual({ kind: 'chosen', graphs: [{ hubGraphId: expect.any(String) }] });
    expect(await graphsOf(bearer(made.secret))).toEqual([]);
  });

  test.each([
    ['a graph of another organization', () => [shop.id, app.setup.users.adminJimCompanyB!.organizationId]],
    ['a graph that does not exist', () => [randomUUID(), alice().organizationId]],
    ['an organization that does not exist', () => [shop.id, randomUUID()]],
  ])('A link to %s is refused', async (_, target) => {
    const [graphId, organizationId] = target();
    const hubGraphId = randomUUID();

    const answer = await app.setLink(hubGraphId, { organizationId, graphId });

    expect(answer.statusCode).toBe(404);
    expect(answer.json()).toEqual({ error: 'not_found' });
    const links = await app.db
      .select()
      .from(schema.hubGraphLinks)
      .where(eq(schema.hubGraphLinks.hubGraphId, hubGraphId));
    expect(links).toEqual([]);
  });

  test('A refused change leaves the link as it was', async () => {
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);
    await link(hubGraphId, shop.id);

    expect(await link(hubGraphId, randomUUID())).toBe(404);

    expect(await graphsOf(token)).toEqual([shop.name]);
  });

  test('Taking a link away in one organization leaves that of another organization', async () => {
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);
    await link(hubGraphId, shop.id);

    expect(await link(hubGraphId, null, app.setup.users.adminJimCompanyB!.organizationId)).toBe(204);

    expect(await graphsOf(token)).toEqual([shop.name]);
  });

  test('A link of another organization opens nothing, though it has the same graph in Hub', async () => {
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);

    await app.db.insert(schema.hubGraphLinks).values({
      organizationId: app.setup.users.adminJimCompanyB!.organizationId,
      hubGraphId,
      federatedGraphId: shop.id,
    });

    expect(await graphsOf(token)).toEqual([]);
  });

  test('A link to a graph that belongs to another organization by now opens nothing', async () => {
    const graph = await createGraph();
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);
    await link(hubGraphId, graph.id);
    expect(await namespacesOf(token)).toEqual(['default']);

    await app.db
      .update(schema.targets)
      .set({ organizationId: app.setup.users.adminJimCompanyB!.organizationId })
      .where(eq(schema.targets.id, graph.targetId));

    expect(await namespacesOf(token)).toEqual([]);
  });

  test('A link to a graph that is deleted at the same moment is refused', async () => {
    const graph = await createGraph();
    const hubGraphId = randomUUID();

    const answer = await app.db.transaction(async (tx) => {
      await tx.delete(schema.targets).where(eq(schema.targets.id, graph.targetId));
      const linked = app.setLink(hubGraphId, { organizationId: alice().organizationId, graphId: graph.id });
      linked.catch(() => {});
      await vi.waitUntil(isWaitingForLock, { timeout: 10_000 });
      return { linked };
    });

    expect((await answer.linked).statusCode).toBe(404);
  });

  test('The link goes with its graph, and cannot be made again', async () => {
    const graph = await createGraph();
    const hubGraphId = randomUUID();
    const token = await makeToken(hubGraphId);
    await link(hubGraphId, graph.id);
    expect(await graphsOf(token)).toEqual([graph.name]);

    const deleted = await app.setup.client.deleteFederatedGraph({ name: graph.name, namespace: 'default' });

    expect(deleted.response?.code).toBe(EnumStatusCode.OK);
    expect(await graphsOf(token)).toEqual([]);
    expect(await link(hubGraphId, graph.id)).toBe(404);
  });

  test.each([
    ['a Hub graph that is not an id', 'shop', () => ({ organizationId: alice().organizationId, graphId: null })],
    ['no graph', randomUUID(), () => ({ organizationId: alice().organizationId })],
    ['no organization', randomUUID(), () => ({ graphId: shop.id })],
  ])('A call with %s is a mistake of the caller', async (_, hubGraphId, body) => {
    const answer = await app.call('PUT', `/graph-links/${hubGraphId}`, {}, body());

    expect(answer.statusCode).toBe(400);
  });
});
