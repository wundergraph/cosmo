import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import {
  createFederatedGraph,
  createNamespace,
  createThenPublishSubgraph,
  DEFAULT_ROUTER_URL,
  DEFAULT_SUBGRAPH_URL_ONE,
  DEFAULT_SUBGRAPH_URL_TWO,
} from '../test-util.js';
import { startHubServer, type HubServer } from './hub-server.js';

let dbname = '';
let app: HubServer;

const organizationId = () => app.setup.users.adminAliceCompanyA.organizationId;
const otherOrganizationId = () => app.setup.users.adminJimCompanyB!.organizationId;

const ok = { response: { code: EnumStatusCode.OK } };
const label = (team: string) => ({ key: 'team', value: team });

const graphsOf = async (organization = organizationId()) => {
  const answer = await app.call('GET', `/graphs?organizationId=${organization}`);
  expect(answer.statusCode).toBe(200);
  return answer.json().graphs as { id: string; name: string; validSchemaVersionId: string | null }[];
};

const listed = async (name: string) => {
  const found = (await graphsOf()).filter((graph) => graph.name === name);
  expect(found).toHaveLength(1);
  return found[0];
};

const schemasOf = async (name: string) => {
  const { id } = await listed(name);
  const answer = await app.call('GET', `/graphs/${id}/schemas?organizationId=${organizationId()}`);
  expect(answer.statusCode).toBe(200);
  return answer.json();
};

const publish = (name: string, sdl: string) =>
  app.setup.client.publishFederatedSubgraph({ name, namespace: 'default', schema: sdl });

const newTeam = async (...subgraphs: { sdl?: string }[]) => {
  const { client } = app.setup;
  const team = genID('team');
  const names = subgraphs.map((_, index) => `${team}-${index + 1}`);
  for (const [index, { sdl }] of subgraphs.entries()) {
    if (sdl) {
      await createThenPublishSubgraph(client, names[index], 'default', sdl, [label(team)], DEFAULT_SUBGRAPH_URL_ONE);
    } else {
      const created = await client.createFederatedSubgraph({
        name: names[index],
        namespace: 'default',
        labels: [label(team)],
        routingUrl: DEFAULT_SUBGRAPH_URL_ONE,
      });
      expect(created).toMatchObject(ok);
    }
  }
  return { graph: `${team}-graph`, matchers: [`team=${team}`], subgraphs: names };
};

const hello = 'type Query { hello: String! }';
const namesOf = ({ subgraphs }: { subgraphs: { name: string }[] }) => subgraphs.map(({ name }) => name);

describe('The graphs of an organization for Hub', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startHubServer({ dbname, enabledFeatures: ['proposals'] });
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  test('A federated graph is listed and read with the composed schema of its subgraph', async () => {
    const { graph, matchers, subgraphs } = await newTeam({ sdl: hello });
    await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);
    const { namespaces } = await app.setup.client.getNamespaces({});

    const { validSchemaVersionId, ...entry } = await listed(graph);
    const schemas = await schemasOf(graph);

    expect(entry).toEqual({
      id: expect.any(String),
      name: graph,
      namespace: { id: namespaces.find(({ name }) => name === 'default')!.id, name: 'default', takesProposals: false },
      kind: 'federated',
      contractOf: null,
      routingUrl: DEFAULT_ROUTER_URL,
      labelMatchers: matchers,
      createdAt: expect.stringMatching(/^\d{4}-.*Z$/),
    });
    expect(schemas).toEqual({
      graph: entry,
      composition: {
        id: expect.any(String),
        schemaVersionId: validSchemaVersionId,
        createdAt: expect.stringMatching(/^\d{4}-.*Z$/),
      },
      subgraphs: [
        {
          id: expect.any(String),
          name: subgraphs[0],
          type: 'standard',
          isEventDriven: false,
          routingUrl: DEFAULT_SUBGRAPH_URL_ONE,
          schemaVersionId: expect.any(String),
          sdl: hello,
        },
      ],
    });
  });

  test('A monograph is listed as a monograph and read with its one subgraph', async () => {
    const name = genID('monograph');
    const { client } = app.setup;
    const created = await client.createMonograph({
      name,
      namespace: 'default',
      graphUrl: DEFAULT_SUBGRAPH_URL_TWO,
      routingUrl: DEFAULT_ROUTER_URL,
    });
    const published = await client.publishMonograph({ name, namespace: 'default', schema: hello });
    expect([created, published]).toMatchObject([ok, ok]);

    expect(await listed(name)).toMatchObject({ kind: 'monograph', contractOf: null });
    expect(await schemasOf(name)).toMatchObject({
      graph: { kind: 'monograph' },
      subgraphs: [{ name, sdl: hello, routingUrl: DEFAULT_SUBGRAPH_URL_TWO }],
    });
  });

  test('A contract names its source graph and has the subgraphs of the source graph', async () => {
    const sdl = 'type Query { hello: String! secret: String! @tag(name: "internal") }';
    const { graph, matchers } = await newTeam({ sdl });
    await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);
    const contract = `${graph}-public`;
    const created = await app.setup.client.createContract({
      name: contract,
      namespace: 'default',
      sourceGraphName: graph,
      routingUrl: DEFAULT_ROUTER_URL,
      excludeTags: ['internal'],
    });
    expect(created).toMatchObject(ok);

    const source = await listed(graph);
    expect(await listed(contract)).toMatchObject({ kind: 'federated', contractOf: source.id });
    const [ofSource, ofContract] = [await schemasOf(graph), await schemasOf(contract)];
    expect(ofContract.subgraphs).toEqual(ofSource.subgraphs);
    expect(ofContract.composition.id).not.toBe(ofSource.composition.id);
  });

  test('A composition that fails leaves the last valid composition in both answers', async () => {
    const { graph, matchers, subgraphs } = await newTeam({ sdl: hello });
    await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);
    const before = { entry: await listed(graph), schemas: await schemasOf(graph) };

    const failed = await publish(subgraphs[0], 'type User @key(fields: "id") { id: ID! }');

    expect(failed.response?.code).toBe(EnumStatusCode.ERR_SUBGRAPH_COMPOSITION_FAILED);
    expect({ entry: await listed(graph), schemas: await schemasOf(graph) }).toEqual(before);
  });

  test.each(['deploymentError', 'admissionError'] as const)(
    'A composition with a %s does not count as valid',
    async (problem) => {
      const { graph, matchers, subgraphs } = await newTeam({ sdl: hello });
      await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);
      const before = await listed(graph);
      expect(await publish(subgraphs[0], 'type Query { bye: String! }')).toMatchObject(ok);
      const after = await listed(graph);
      expect(after.validSchemaVersionId).not.toBe(before.validSchemaVersionId);

      await app.db
        .update(schema.graphCompositions)
        .set({ [problem]: 'refused' })
        .where(eq(schema.graphCompositions.schemaVersionId, after.validSchemaVersionId!));

      expect(await listed(graph)).toEqual(before);
      expect((await schemasOf(graph)).subgraphs).toMatchObject([{ sdl: hello }]);
    },
  );

  test('A graph without a valid composition has no composition and only its published subgraphs', async () => {
    const broken = 'type User @key(fields: "id") { id: ID! }';
    const { graph, matchers, subgraphs } = await newTeam({ sdl: broken }, {});
    const created = await app.setup.client.createFederatedGraph({
      name: graph,
      namespace: 'default',
      labelMatchers: matchers,
      routingUrl: DEFAULT_ROUTER_URL,
    });
    expect(created.response?.code).toBe(EnumStatusCode.ERR_SUBGRAPH_COMPOSITION_FAILED);

    expect(await listed(graph)).toMatchObject({ validSchemaVersionId: null });
    expect(await schemasOf(graph)).toMatchObject({
      composition: null,
      subgraphs: [{ name: subgraphs[0], sdl: broken, type: 'standard', routingUrl: DEFAULT_SUBGRAPH_URL_ONE }],
    });
  });

  test('A graph without subgraphs has no composition and no subgraphs', async () => {
    const graph = genID('graph');
    await createFederatedGraph(app.setup.client, graph, 'default', ['team=nobody'], DEFAULT_ROUTER_URL);

    expect(await schemasOf(graph)).toMatchObject({ composition: null, subgraphs: [] });
  });

  test('A subgraph that was removed from the composition is left out', async () => {
    const { graph, matchers, subgraphs } = await newTeam({ sdl: hello }, { sdl: 'type Query { bye: String! }' });
    await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);
    expect(namesOf(await schemasOf(graph))).toEqual(subgraphs);

    const deleted = await app.setup.client.deleteFederatedSubgraph({
      subgraphName: subgraphs[1],
      namespace: 'default',
    });

    expect(deleted).toMatchObject(ok);
    expect(namesOf(await schemasOf(graph))).toEqual([subgraphs[0]]);
  });

  test('A subgraph that was deleted after the last valid composition keeps its schema and loses its address', async () => {
    const entry = 'type Query { me: User } type User @key(fields: "id") { id: ID! }';
    const { graph, matchers, subgraphs } = await newTeam(
      { sdl: 'type User @key(fields: "id") { id: ID! name: String }' },
      { sdl: entry },
    );
    await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);

    const deleted = await app.setup.client.deleteFederatedSubgraph({
      subgraphName: subgraphs[1],
      namespace: 'default',
    });

    expect(deleted.response?.code).toBe(EnumStatusCode.ERR_SUBGRAPH_COMPOSITION_FAILED);
    expect((await schemasOf(graph)).subgraphs).toMatchObject([
      { name: subgraphs[0], type: 'standard', routingUrl: DEFAULT_SUBGRAPH_URL_ONE },
      { name: subgraphs[1], type: null, isEventDriven: null, routingUrl: null, sdl: entry },
    ]);
  });

  test('A moved graph and a renamed namespace show with the new namespace and the same id', async () => {
    const { client } = app.setup;
    const [graph, namespace, newName] = [genID('graph'), genID('ns').toLowerCase(), genID('ns').toLowerCase()];
    await createNamespace(client, namespace);
    await createFederatedGraph(client, graph, 'default', ['team=nobody'], DEFAULT_ROUTER_URL);
    const { id } = await listed(graph);

    await client.moveFederatedGraph({ name: graph, namespace: 'default', newNamespace: namespace });
    const moved = await listed(graph);
    expect(moved).toMatchObject({ id, namespace: { name: namespace } });

    expect(await client.renameNamespace({ name: namespace, newName })).toMatchObject(ok);
    expect(await listed(graph)).toMatchObject({ id, namespace: { name: newName } });
    expect((await schemasOf(graph)).graph).toMatchObject({ id, namespace: { name: newName } });
  });

  test('A namespace takes proposals once they are enabled for it, and only that namespace', async () => {
    const { client } = app.setup;
    const [graph, other, namespace] = [genID('graph'), genID('graph'), genID('ns').toLowerCase()];
    await createNamespace(client, namespace);
    await createFederatedGraph(client, graph, namespace, ['team=nobody'], DEFAULT_ROUTER_URL);
    await createFederatedGraph(client, other, 'default', ['team=nobody'], DEFAULT_ROUTER_URL);
    expect(await listed(graph)).toMatchObject({ namespace: { takesProposals: false } });

    expect(await client.enableProposalsForNamespace({ namespace, enableProposals: true })).toMatchObject(ok);

    expect(await listed(graph)).toMatchObject({ namespace: { name: namespace, takesProposals: true } });
    expect((await schemasOf(graph)).graph).toMatchObject({ namespace: { takesProposals: true } });
    expect(await listed(other)).toMatchObject({ namespace: { takesProposals: false } });
  });

  test.each([
    ['no label matcher', [], []],
    ['two label matchers, one with two labels', ['team=a,team=b', 'area=shop'], ['area=shop', 'team=a,team=b']],
  ])('A graph with %s shows its label matchers', async (_, matchers, expected) => {
    const graph = genID('graph');
    await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);

    expect(await listed(graph)).toMatchObject({ labelMatchers: expected });
  });

  test('A known schema version is answered as unchanged until a newer valid one is there', async () => {
    const { graph, matchers, subgraphs } = await newTeam({ sdl: hello });
    await createFederatedGraph(app.setup.client, graph, 'default', matchers, DEFAULT_ROUTER_URL);
    const { id, validSchemaVersionId } = await listed(graph);
    const read = async (known: string) => {
      const answer = await app.call('GET', `/graphs/${id}/schemas?organizationId=${organizationId()}&known=${known}`);
      return [answer.statusCode, answer.json()];
    };

    expect(await read(validSchemaVersionId!)).toEqual([200, { unchanged: true }]);
    expect(await read(randomUUID())).toEqual([200, await schemasOf(graph)]);
    expect((await read('latest'))[0]).toBe(400);

    await publish(subgraphs[0], 'type User @key(fields: "id") { id: ID! }');
    expect(await read(validSchemaVersionId!)).toEqual([200, { unchanged: true }]);

    await publish(subgraphs[0], 'type Query { bye: String! }');
    const [status, schemas] = await read(validSchemaVersionId!);
    expect([status, schemas.subgraphs]).toMatchObject([200, [{ sdl: 'type Query { bye: String! }' }]]);
  });

  test('An organization without graphs has an empty list, and an unknown organization is not found', async () => {
    expect(await graphsOf(otherOrganizationId())).toEqual([]);

    const unknown = await app.call('GET', `/graphs?organizationId=${randomUUID()}`);
    expect([unknown.statusCode, unknown.json()]).toEqual([404, { error: 'not_found' }]);
  });

  test('The schemas of a graph are not found through another organization', async () => {
    const graph = genID('graph');
    await createFederatedGraph(app.setup.client, graph, 'default', ['team=nobody'], DEFAULT_ROUTER_URL);
    const { id } = await listed(graph);

    for (const [graphId, organization] of [
      [id, otherOrganizationId()],
      [randomUUID(), organizationId()],
    ]) {
      const answer = await app.call('GET', `/graphs/${graphId}/schemas?organizationId=${organization}`);
      expect([answer.statusCode, answer.json()]).toEqual([404, { error: 'not_found' }]);
    }
  });

  test.each(['/graphs', `/graphs/${randomUUID()}/schemas`])(
    'GET %s refuses a wrong secret and a call without an organization',
    async (route) => {
      const url = `${route}?organizationId=${organizationId()}`;
      const wrongSecret = await app.call('GET', url, { 'cosmo-hub-service-secret': 'x'.repeat(44) });
      expect([wrongSecret.statusCode, wrongSecret.json()]).toEqual([403, { error: 'wrong_service_secret' }]);

      const withoutOrganization = await app.call('GET', route);
      expect(withoutOrganization.statusCode).toBe(400);
      expect(withoutOrganization.json()).toMatchObject({ error: 'invalid_request' });
    },
  );

  test('The id of a graph must be a UUID', async () => {
    const answer = await app.call('GET', `/graphs/shop/schemas?organizationId=${organizationId()}`);

    expect(answer.statusCode).toBe(400);
  });
});
