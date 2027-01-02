import { createHmac } from 'node:crypto';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import { DeleteOrganizationQueue } from '../../src/core/workers/DeleteOrganizationWorker.js';
import { hubServiceSecret } from '../signed-in-server.js';
import { DEFAULT_ROUTER_URL, DEFAULT_SUBGRAPH_URL_ONE } from '../test-util.js';
import { startHubServer, type HubServer } from './hub-server.js';

type Graph = { id: string; name: string; namespace: { name: string }; kind: string; routingUrl: string };
type Event = { event: string; payload: { organization: { id: string }; graph?: { id: string } } };
type Delivery = { body: string; signature: string | undefined; event: Event; graphsAtArrival: Graph[] | 'not_found' };

const webhookSecret = 'a-webhook-secret-of-more-than-32-characters';
const ok = { response: { code: EnumStatusCode.OK } };
const hello = 'type Query { hello: String! secret: String @tag(name: "internal") }';

let dbname = '';
let app: HubServer;
let client: ReturnType<HubServer['platform']>;
let hub: Awaited<ReturnType<typeof startHub>>;
let apollo: Awaited<ReturnType<typeof startApollo>>;

const alice = () => app.setup.users.adminAliceCompanyA;

async function listen(server: ReturnType<typeof createServer>, path: string) {
  await new Promise<void>((resolve) => server.listen(0, resolve));
  return {
    url: `http://localhost:${(server.address() as AddressInfo).port}${path}`,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

async function startHub() {
  const deliveries: Delivery[] = [];
  const nextAnswers: number[] = [];
  const server = createServer(async (req, res) => {
    const chunks: Buffer[] = [];
    for await (const chunk of req) {
      chunks.push(chunk);
    }
    const body = Buffer.concat(chunks).toString();
    const event: Event = JSON.parse(body);
    const graphs = await app.call('GET', `/graphs?organizationId=${event.payload.organization.id}`);
    deliveries.push({
      body,
      signature: req.headers['x-cosmo-signature-256']?.toString(),
      event,
      graphsAtArrival: graphs.statusCode === 404 ? 'not_found' : graphs.json().graphs,
    });
    res.writeHead(nextAnswers.shift() ?? 204).end();
  });

  return { ...(await listen(server, '/events')), deliveries, nextAnswers };
}

async function startApollo() {
  const name = genID('migrated');
  const variant = {
    id: 'v',
    name: 'current',
    url: DEFAULT_ROUTER_URL,
    subgraphs: [{ name: `${name}-a`, url: DEFAULT_SUBGRAPH_URL_ONE, activePartialSchema: { sdl: hello } }],
  };
  const server = createServer((_, res) => {
    const data = { me: { id: 'g', name }, graph: { id: 'g', title: name, variants: [variant] } };
    res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ data }));
  });

  return { ...(await listen(server, '/')), name };
}

const quietTime = 300;

const untilQuiet = async () => {
  let seen = -1;
  while (seen !== hub.deliveries.length) {
    seen = hub.deliveries.length;
    await new Promise((resolve) => setTimeout(resolve, quietTime));
  }
};

const toldBy = async (change: () => Promise<unknown>) => {
  await untilQuiet();
  hub.deliveries.length = 0;
  await change();
  await untilQuiet();
  return [...hub.deliveries];
};

const graphsChanged = (organizationId = alice().organizationId) => ({
  version: 1,
  event: 'GRAPHS_CHANGED',
  payload: { organization: { id: organizationId } },
});

const schemaUpdated = (graph: { id: string }) => ({
  version: 1,
  event: 'GRAPH_SCHEMA_UPDATED',
  payload: { organization: { id: alice().organizationId }, graph: { id: graph.id } },
});

const eventsOf = (deliveries: Delivery[]) => deliveries.map(({ event }) => event);

const expectEvents = (deliveries: Delivery[], ...events: object[]) => {
  expect(deliveries).toHaveLength(events.length);
  expect(eventsOf(deliveries)).toEqual(expect.arrayContaining(events));
};

const listAtArrival = (deliveries: Delivery[]) =>
  deliveries.find(({ event }) => event.event === 'GRAPHS_CHANGED')!.graphsAtArrival;

const listed = async (name: string): Promise<Graph> => {
  const answer = await app.call('GET', `/graphs?organizationId=${alice().organizationId}`);
  const graph = (answer.json().graphs as Graph[]).find((graph) => graph.name === name);
  expect(graph, name).toBeDefined();
  return graph!;
};

const expectOk = async (...calls: Promise<{ response?: { code: EnumStatusCode } }>[]) => {
  for (const call of calls) {
    expect(await call).toMatchObject(ok);
  }
};

const newNamespace = async () => {
  const name = genID('ns').toLowerCase();
  await expectOk(client.createNamespace({ name }));
  return name;
};

const createGraph = (name: string, namespace = 'default', team = name) =>
  client.createFederatedGraph({ name, namespace, labelMatchers: [`team=${team}`], routingUrl: DEFAULT_ROUTER_URL });

const createMonograph = (name: string, namespace = 'default') =>
  client.createMonograph({ name, namespace, routingUrl: DEFAULT_ROUTER_URL, graphUrl: DEFAULT_SUBGRAPH_URL_ONE });

const createContract = (source: string, namespace = 'default') =>
  client.createContract({
    name: `${source}-public`,
    namespace,
    sourceGraphName: source,
    routingUrl: DEFAULT_ROUTER_URL,
    excludeTags: ['internal'],
  });

const publishSubgraph = (team: string, namespace = 'default', schema = hello) =>
  client.publishFederatedSubgraph({
    name: `${team}-subgraph`,
    namespace,
    labels: [{ key: 'team', value: team }],
    routingUrl: DEFAULT_SUBGRAPH_URL_ONE,
    schema,
  });

const newComposedGraph = async (namespace = 'default') => {
  const name = genID('graph');
  await expectOk(publishSubgraph(name, namespace));
  await expectOk(createGraph(name, namespace));
  return name;
};

const newGraphWithContract = async (namespace = 'default') => {
  const name = await newComposedGraph(namespace);
  await expectOk(createContract(name, namespace));
  return { source: await listed(name), contract: await listed(`${name}-public`) };
};

const newMonograph = async (namespace = 'default') => {
  const name = genID('monograph');
  await expectOk(createMonograph(name, namespace));
  return listed(name);
};

const as = async (person: { email: string; organizationSlug: string }) => {
  const { cookie } = await app.signIn(person.email);
  return app.platform({
    cookie,
    'cosmo-org-slug': person.organizationSlug,
    'cosmo-hub-service-secret': hubServiceSecret,
  });
};

describe('The events that Cosmo sends to Hub', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    hub = await startHub();
    apollo = await startApollo();
    app = await startHubServer({
      dbname,
      enabledFeatures: ['proposals'],
      config: { hubWebhook: { url: hub.url, key: webhookSecret }, apolloAPIURL: apollo.url },
    });
    client = await as(alice());
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await hub.close();
    await apollo.close();
    await afterAllSetup(dbname);
  });

  describe('A change of the graphs is told once, when Hub can already read it', () => {
    test('A federated graph without subgraphs is created', async () => {
      const name = genID('graph');

      const told = await toldBy(() => expectOk(createGraph(name)));

      expectEvents(told, graphsChanged());
      expect(listAtArrival(told)).toContainEqual(expect.objectContaining({ name }));
    });

    test('A federated graph is created although its composition fails', async () => {
      const name = genID('graph');
      await expectOk(publishSubgraph(name, 'default', 'type User @key(fields: "id") { id: ID! }'));

      const told = await toldBy(async () => {
        const created = await createGraph(name);
        expect(created.response?.code).toBe(EnumStatusCode.ERR_SUBGRAPH_COMPOSITION_FAILED);
      });

      expectEvents(told, graphsChanged(), schemaUpdated(await listed(name)));
    });

    test('A monograph is created', async () => {
      const name = genID('monograph');

      const told = await toldBy(() => expectOk(createMonograph(name)));

      expectEvents(told, graphsChanged());
      expect(listAtArrival(told)).toContainEqual(expect.objectContaining({ name, kind: 'monograph' }));
    });

    test('A contract is created', async () => {
      const source = await newComposedGraph();

      const told = await toldBy(() => expectOk(createContract(source)));

      const contract = await listed(`${source}-public`);
      expectEvents(told, graphsChanged(), schemaUpdated(contract));
      expect(listAtArrival(told)).toContainEqual(contract);
    });

    test('A graph is migrated from Apollo', async () => {
      const told = await toldBy(() =>
        expectOk(client.migrateFromApollo({ apiKey: 'key', variantName: 'current', namespace: 'default' })),
      );

      const migrated = await listed(apollo.name);
      expectEvents(told, graphsChanged(), schemaUpdated(migrated));
      expect(listAtArrival(told)).toContainEqual(migrated);
    });

    test('A federated graph is moved together with its contract', async () => {
      const { source, contract } = await newGraphWithContract();
      const newNamespaceName = await newNamespace();
      await expectOk(publishSubgraph(source.name, newNamespaceName));

      const told = await toldBy(() =>
        expectOk(
          client.moveFederatedGraph({ name: source.name, namespace: 'default', newNamespace: newNamespaceName }),
        ),
      );

      expectEvents(told, graphsChanged(), schemaUpdated(source), schemaUpdated(contract));
      for (const { id } of [source, contract]) {
        expect(listAtArrival(told)).toContainEqual(
          expect.objectContaining({ id, namespace: expect.objectContaining({ name: newNamespaceName }) }),
        );
      }
    });

    test('A monograph is moved', async () => {
      const { id, name } = await newMonograph();
      const namespace = await newNamespace();

      const told = await toldBy(() =>
        expectOk(client.moveMonograph({ name, namespace: 'default', newNamespace: namespace })),
      );

      expectEvents(told, graphsChanged());
      expect(listAtArrival(told)).toContainEqual(
        expect.objectContaining({ id, namespace: expect.objectContaining({ name: namespace }) }),
      );
    });

    test('A monograph becomes a federated graph', async () => {
      const { id, name } = await newMonograph();

      const told = await toldBy(() => expectOk(client.migrateMonograph({ name, namespace: 'default' })));

      expectEvents(told, graphsChanged());
      expect(listAtArrival(told)).toContainEqual(expect.objectContaining({ id, kind: 'federated' }));
    });

    test('The routing URL of a federated graph, a monograph and a contract is changed', async () => {
      const { source, contract } = await newGraphWithContract();
      const monograph = await newMonograph();
      const routingUrl = 'http://localhost:3999/graphql';

      const ofGraph = await toldBy(() =>
        expectOk(client.updateFederatedGraph({ name: source.name, namespace: 'default', routingUrl })),
      );
      const ofMonograph = await toldBy(() =>
        expectOk(client.updateMonograph({ name: monograph.name, namespace: 'default', routingUrl })),
      );
      const ofContract = await toldBy(() =>
        expectOk(
          client.updateContract({
            name: contract.name,
            namespace: 'default',
            routingUrl,
            excludeTags: ['internal'],
          }),
        ),
      );

      expectEvents(ofGraph, graphsChanged());
      expectEvents(ofMonograph, graphsChanged(), schemaUpdated(monograph));
      expectEvents(ofContract, graphsChanged(), schemaUpdated(contract));
      for (const { id } of [source, monograph, contract]) {
        expect(listAtArrival(ofContract)).toContainEqual(expect.objectContaining({ id, routingUrl }));
      }
    });

    test('The namespace of a graph is renamed', async () => {
      const namespace = await newNamespace();
      const { id } = await newMonograph(namespace);
      const newName = genID('ns').toLowerCase();

      const told = await toldBy(() => expectOk(client.renameNamespace({ name: namespace, newName })));

      expectEvents(told, graphsChanged());
      expect(listAtArrival(told)).toContainEqual(
        expect.objectContaining({ id, namespace: expect.objectContaining({ name: newName }) }),
      );
    });

    test('Proposals of a namespace are turned on and off', async () => {
      const namespace = await newNamespace();
      const { id } = await newMonograph(namespace);

      const turnedOn = await toldBy(() =>
        expectOk(client.enableProposalsForNamespace({ namespace, enableProposals: true })),
      );
      const turnedOff = await toldBy(() =>
        expectOk(client.enableProposalsForNamespace({ namespace, enableProposals: false })),
      );

      expectEvents(turnedOn, graphsChanged());
      expectEvents(turnedOff, graphsChanged());
      expect(listAtArrival(turnedOn)).toContainEqual(
        expect.objectContaining({ id, namespace: expect.objectContaining({ takesProposals: true }) }),
      );
      expect(listAtArrival(turnedOff)).toContainEqual(
        expect.objectContaining({ id, namespace: expect.objectContaining({ takesProposals: false }) }),
      );
    });

    test('The namespace of two graphs is deleted', async () => {
      const namespace = await newNamespace();
      const graphs = [await newMonograph(namespace), await newMonograph(namespace)];

      const told = await toldBy(() => expectOk(client.deleteNamespace({ name: namespace })));

      expectEvents(told, graphsChanged());
      for (const { id } of graphs) {
        expect(listAtArrival(told)).not.toContainEqual(expect.objectContaining({ id }));
      }
    });

    test('A federated graph is deleted together with its contract', async () => {
      const { source, contract } = await newGraphWithContract();

      const told = await toldBy(() =>
        expectOk(client.deleteFederatedGraph({ name: source.name, namespace: 'default' })),
      );

      expectEvents(told, graphsChanged());
      for (const { id } of [source, contract]) {
        expect(listAtArrival(told)).not.toContainEqual(expect.objectContaining({ id }));
      }
    });

    test('A monograph is deleted', async () => {
      const { id, name } = await newMonograph();

      const told = await toldBy(() => expectOk(client.deleteMonograph({ name, namespace: 'default' })));

      expectEvents(told, graphsChanged());
      expect(listAtArrival(told)).not.toContainEqual(expect.objectContaining({ id }));
    });

    test('An organization is deleted by the worker', async () => {
      const slug = genID('org').toLowerCase().slice(0, 24);
      await expectOk(app.setup.client.createOrganization({ name: slug, slug }));
      const organization = await new OrganizationRepository(app.setup.server.log, app.db).bySlug(slug);
      const queue = new DeleteOrganizationQueue(app.setup.server.log, app.server.redisForQueue);

      const told = await toldBy(async () => {
        await queue.addJob({ organizationId: organization!.id });
        await expect.poll(() => hub.deliveries.length, { timeout: 10_000 }).toBeGreaterThan(0);
      });

      expectEvents(told, graphsChanged(organization!.id));
      expect(listAtArrival(told)).toBe('not_found');
    });

    test('The organization of a person goes with the person', async () => {
      const jim = app.setup.users.adminJimCompanyB!;
      const clientOfJim = await as(jim);

      const told = await toldBy(() => expectOk(clientOfJim.deleteUser({})));

      expectEvents(told, graphsChanged(jim.organizationId));
      expect(listAtArrival(told)).toBe('not_found');
    });
  });

  describe('A new schema is told for every graph that has one', () => {
    test('Publishing a subgraph tells of the graph and of its contract', async () => {
      const { source, contract } = await newGraphWithContract();

      const told = await toldBy(() =>
        expectOk(publishSubgraph(source.name, 'default', 'type Query { hello: String! bye: String }')),
      );

      expectEvents(told, schemaUpdated(source), schemaUpdated(contract));
    });

    test('Publishing two subgraphs of one graph together tells of the graph once', async () => {
      const name = await newComposedGraph();
      const second = `${name}-second`;
      await expectOk(
        client.createFederatedSubgraph({
          name: second,
          namespace: 'default',
          labels: [{ key: 'team', value: name }],
          routingUrl: DEFAULT_SUBGRAPH_URL_ONE,
        }),
      );

      const told = await toldBy(() =>
        expectOk(
          client.publishFederatedSubgraphs({
            namespace: 'default',
            subgraphs: [
              { name: `${name}-subgraph`, schema: 'type Query { first: String }' },
              { name: second, schema: 'type Query { second: String }' },
            ],
          }),
        ),
      );

      expectEvents(told, schemaUpdated(await listed(name)));
    });

    test('Publishing a monograph tells of the monograph', async () => {
      const monograph = await newMonograph();

      const told = await toldBy(() =>
        expectOk(client.publishMonograph({ name: monograph.name, namespace: 'default', schema: hello })),
      );

      expectEvents(told, schemaUpdated(monograph));
    });

    test('Deleting a subgraph tells of the graph that had it', async () => {
      const name = await newComposedGraph();

      const told = await toldBy(() =>
        client.deleteFederatedSubgraph({ subgraphName: `${name}-subgraph`, namespace: 'default' }),
      );

      expectEvents(told, schemaUpdated(await listed(name)));
    });

    test('Publishing a subgraph that no graph uses tells nothing', async () => {
      const told = await toldBy(() => expectOk(publishSubgraph(genID('nobody'))));

      expect(eventsOf(told)).toEqual([]);
    });
  });

  describe('A refused call tells nothing', () => {
    const missing = { name: 'missing', namespace: 'default' };
    const invalidName = { ...missing, name: '-invalid-' };
    const urls = { routingUrl: DEFAULT_ROUTER_URL, graphUrl: DEFAULT_SUBGRAPH_URL_ONE };

    test.each<[string, () => Promise<{ response?: { code: EnumStatusCode } }>]>([
      ['a federated graph with an invalid name', () => client.createFederatedGraph({ ...invalidName, ...urls })],
      ['a monograph with an invalid name', () => client.createMonograph({ ...invalidName, ...urls })],
      ['a contract of a missing graph', () => createContract('missing')],
      ['a move of a missing graph', () => client.moveFederatedGraph({ ...missing, newNamespace: 'default' })],
      ['a move of a missing monograph', () => client.moveMonograph({ ...missing, newNamespace: 'default' })],
      ['the migration of a missing monograph', () => client.migrateMonograph(missing)],
      ['the migration of an unknown variant', () => client.migrateFromApollo({ apiKey: 'key', variantName: 'none' })],
      ['the update of a missing monograph', () => client.updateMonograph({ ...missing, ...urls })],
      ['the deletion of a missing graph', () => client.deleteFederatedGraph(missing)],
      ['the deletion of a missing monograph', () => client.deleteMonograph(missing)],
      ['the deletion of a missing namespace', () => client.deleteNamespace({ name: 'missing' })],
      ['the new name of the default namespace', () => client.renameNamespace({ name: 'default', newName: 'other' })],
    ])('%s', async (_, call) => {
      const told = await toldBy(async () => {
        const answer = await call();
        expect(answer.response?.code).not.toBe(EnumStatusCode.OK);
      });

      expect(eventsOf(told)).toEqual([]);
    });

    test('a move to a namespace where the name is taken', async () => {
      const namespace = await newNamespace();
      const { name } = await newMonograph();
      await expectOk(createMonograph(name, namespace));

      const told = await toldBy(async () => {
        const moved = await client.moveMonograph({ name, namespace: 'default', newNamespace: namespace });
        expect(moved.response?.code).toBe(EnumStatusCode.ERR_ALREADY_EXISTS);
      });

      expect(eventsOf(told)).toEqual([]);
    });

    test('a viewer who creates, moves and deletes graphs', async () => {
      const { name } = await newMonograph();
      const namespace = await newNamespace();
      const viewer = await as(app.setup.users.viewerTimCompanyA!);

      const told = await toldBy(async () => {
        const answers = [
          await viewer.createMonograph({ name: genID('graph'), namespace: 'default', ...urls }),
          await viewer.moveMonograph({ name, namespace: 'default', newNamespace: namespace }),
          await viewer.deleteMonograph({ name, namespace: 'default' }),
          await viewer.deleteNamespace({ name: namespace }),
        ];
        expect(answers.map(({ response }) => response?.code)).toEqual(
          Array.from({ length: 4 }, () => EnumStatusCode.ERROR_NOT_AUTHORIZED),
        );
      });

      expect(eventsOf(told)).toEqual([]);
    });
  });

  test('An event is signed with the secret, and is sent again with the same body when Hub is unavailable', async () => {
    hub.nextAnswers.push(503);

    const told = await toldBy(async () => {
      await expectOk(createMonograph(genID('monograph')));
      await expect.poll(() => hub.deliveries.length, { timeout: 10_000 }).toBe(2);
    });

    const [first, second] = told;
    expect(first.body).toBe(JSON.stringify(graphsChanged()));
    expect(first.signature).toBe(createHmac('sha256', webhookSecret).update(first.body).digest('hex'));
    expect([second.body, second.signature]).toEqual([first.body, first.signature]);
  });
});
