import { createHash, randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  LintSeverity,
  PlatformService,
  ProposalNamingConvention,
  ProposalOrigin,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { AIService } from '@wundergraph/cosmo-connect/dist/ai/v1/ai_pb';
import { createClient } from '@connectrpc/connect';
import { createConnectTransport } from '@connectrpc/connect-node';
import { subDays } from 'date-fns';
import { and, desc, eq, inArray, isNull, sql } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, onTestFinished, test, vi } from 'vitest';
import { encrypt } from '../../src/core/crypto/jwt.js';
import { HubGrantRepository } from '../../src/core/repositories/HubGrantRepository.js';
import { OidcRepository } from '../../src/core/repositories/OidcRepository.js';
import { OrganizationLoginMethodRepository } from '../../src/core/repositories/OrganizationLoginMethodRepository.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { SchemaGraphPruningRepository } from '../../src/core/repositories/SchemaGraphPruningRepository.js';
import { agentCalls, serviceCalls, workCalls } from '../../src/core/services/HubGrantCalls.js';
import { SchemaUsageTrafficInspector } from '../../src/core/services/SchemaUsageTrafficInspector.js';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import type { UserSession } from '../../src/types/index.js';
import { hubServiceSecret } from '../signed-in-server.js';
import {
  createFederatedGraph,
  createThenPublishSubgraph,
  DEFAULT_ROUTER_URL,
  DEFAULT_SUBGRAPH_URL_ONE,
} from '../test-util.js';
import { bearer, inDays, startHubServer, type HubServer } from './hub-server.js';

type Headers = Record<string, string>;

let dbname = '';
let app: HubServer;

const people = () => ({
  alice: app.setup.users.adminAliceCompanyA,
  bob: app.setup.users.adminBobCompanyA!,
  joe: app.setup.users.devJoeCompanyA!,
  tim: app.setup.users.viewerTimCompanyA!,
  jim: app.setup.users.adminJimCompanyB!,
});

const signedIn = async (person: { email: string }) => ({ cookie: (await app.signIn(person.email)).cookie });

const agentOf = (person: { organizationId: string }, grant: object = {}) => ({
  kind: 'agent',
  organizationId: person.organizationId,
  name: 'release bot',
  actions: ['read'],
  graphs: { kind: 'all' },
  expiresAt: inDays(90),
  ...grant,
});

const workOf = (person: { organizationId: string }, grant: object = {}) => ({
  kind: 'work',
  organizationId: person.organizationId,
  expiresAt: inDays(1),
  ...grant,
});

const makeAgent = async (person: { email: string; organizationId: string }, grant: object = {}) => {
  const made = await app.createGrant(await signedIn(person), agentOf(person, grant));
  expect(made.status).toBe(201);
  return { id: made.grant.id as string, headers: bearer(made.secret), secret: made.secret as string };
};

const makeWork = async (headers: Headers, person: { organizationId: string }, grant: object = {}) => {
  const made = await app.createGrant(headers, workOf(person, grant));
  expect(made.status).toBe(201);
  return { id: made.grant.id as string, headers: { 'cosmo-hub-grant': made.grant.id as string }, grant: made.grant };
};

const as = (headers: Headers) => app.platform({ 'cosmo-hub-service-secret': hubServiceSecret, ...headers });

const latestAuditLog = async (auditAction: string) => {
  const [entry] = await app.db
    .select()
    .from(schema.auditLogs)
    .where(eq(schema.auditLogs.auditAction, auditAction as 'proposal.created'))
    .orderBy(desc(schema.auditLogs.createdAt))
    .limit(1);
  return entry;
};

const createGraph = async (schemaSDL = 'type Query { hello: String! }') => {
  const { client } = app.setup;
  const subgraph = genID('subgraph');
  const name = genID('graph');
  const team = genID('team');
  await createThenPublishSubgraph(
    client,
    subgraph,
    'default',
    schemaSDL,
    [{ key: 'team', value: team }],
    DEFAULT_SUBGRAPH_URL_ONE,
  );
  await createFederatedGraph(client, name, 'default', [`team=${team}`], DEFAULT_ROUTER_URL);
  const { graph } = await client.getFederatedGraphByName({ name, namespace: 'default' });
  return { id: graph!.id, name, subgraph, team };
};

const proposalFor = (graph: { name: string; subgraph: string }) => ({
  federatedGraphName: graph.name,
  namespace: 'default',
  name: genID('proposal'),
  namingConvention: ProposalNamingConvention.NORMAL,
  origin: ProposalOrigin.EXTERNAL,
  subgraphs: [
    {
      name: graph.subgraph,
      schemaSDL: 'type Query { hello: String! world: String! }',
      isDeleted: false,
      isNew: false,
      labels: [],
    },
  ],
});

const changeOfLetters = () => ({
  name: letters.subgraph,
  schemaSDL: 'type Query { letter: Letter hello: Int! } enum Letter { A B C }',
  isDeleted: false,
  isNew: false,
  labels: [],
});

const proposalAndUpdate = async (client: ReturnType<typeof as>) => {
  const created = await client.createProposal({ ...proposalFor(letters), subgraphs: [changeOfLetters()] });
  const updated = await client.updateProposal({
    proposalName: created.proposalName,
    federatedGraphName: letters.name,
    namespace: 'default',
    updateAction: { case: 'updatedSubgraphs', value: { subgraphs: [changeOfLetters()] } },
  });
  return [created, updated];
};

const graphsNamedIn = (answer: Awaited<ReturnType<typeof proposalAndUpdate>>[number]) => ({
  code: answer.response?.code,
  broken: answer.compositionErrors.map((error) => error.federatedGraphName),
  changed: answer.composedSchemaBreakingChanges.map((breaking) => [breaking.federatedGraphName, breaking.path]).sort(),
});

const operationOf = (graphId: string, number: number, year: number) => ({
  hash: `${graphId}-${number}`,
  name: `operation${number}`,
  type: 'query',
  firstSeenAt: new Date(Date.UTC(year, 0, 1)),
  lastSeenAt: new Date(Date.UTC(year, 0, 2)),
  isSafeOverride: false,
});

const pruneIssue = (graph: { id: string; name: string }) => ({
  graphPruningRuleType: 'UNUSED_FIELDS' as const,
  severity: LintSeverity.error,
  fieldPath: 'Query.letter',
  message: 'Field letter of type Query is not used.',
  issueLocation: { line: 1, column: 1 },
  federatedGraphId: graph.id,
  federatedGraphName: graph.name,
});

const setAllowedProviders = (allowedSsoProviderIds: string[]) =>
  new OrganizationLoginMethodRepository(app.db).setAllowedLoginMethods({
    organizationId: people().alice.organizationId,
    allowPasswordLogin: false,
    allowGoogleLogin: false,
    allowGithubLogin: false,
    allowedSsoProviderIds,
  });

const createDeletedGraph = async () => {
  const { client } = app.setup;
  const { name, subgraph: subgraphName } = await createGraph();
  const { graph } = await client.getFederatedGraphByName({ name, namespace: 'default' });
  const { graph: subgraph } = await client.getSubgraphByName({ name: subgraphName, namespace: 'default' });
  const targetIds = [graph!.targetId, subgraph!.targetId];
  const versions = await app.db
    .select({ id: schema.schemaVersion.id, targetId: schema.schemaVersion.targetId })
    .from(schema.schemaVersion)
    .where(inArray(schema.schemaVersion.targetId, targetIds));
  expect(new Set(versions.map(({ targetId }) => targetId))).toEqual(new Set(targetIds));
  const deletedGraph = await client.deleteFederatedGraph({ name, namespace: 'default' });
  const deletedSubgraph = await client.deleteFederatedSubgraph({ subgraphName, namespace: 'default' });
  expect([deletedGraph.response?.code, deletedSubgraph.response?.code]).toEqual([EnumStatusCode.OK, EnumStatusCode.OK]);
  return { graphTargetId: graph!.targetId, versions };
};

let shop: Awaited<ReturnType<typeof createGraph>>;
let blog: Awaited<ReturnType<typeof createGraph>>;
let letters: Awaited<ReturnType<typeof createGraph>>;
let gone: Awaited<ReturnType<typeof createDeletedGraph>>;

const agentWithWork = async () => {
  const { joe } = people();
  const agent = await makeAgent(joe);
  const work = await makeWork(agent.headers, joe);
  const statuses = async () => {
    const answers = [await app.access(agent.headers), await app.access(work.headers)];
    const codes = [agent.headers, work.headers].map(
      async (headers) => (await as(headers).getFederatedGraphs({})).response?.code,
    );
    return { access: answers.map((answer) => answer.statusCode), rpc: await Promise.all(codes) };
  };
  return { agent, work, statuses };
};

const limitedTo = (graphs: { hubGraphId: string }[]) =>
  makeAgent(people().alice, { actions: ['read', 'propose'], graphs: { kind: 'chosen', graphs } });

const openBy = async (secret: Headers) => {
  const { jim, alice } = people();
  await app.setRules({
    userId: jim.userId,
    organizationId: alice.organizationId,
    rules: [{ role: 'hub-editor' }],
  });
  return app.platform({ ...(await signedIn(jim)), 'cosmo-org-slug': alice.organizationSlug, ...secret });
};

const isWaiting = async () => {
  const [{ waiting }] = await app.db.execute<{ waiting: boolean }>(
    sql`SELECT EXISTS (
      SELECT FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
    ) AS waiting`,
  );
  return waiting;
};

const approve = (client: ReturnType<typeof as>, proposalName: string) =>
  client.updateProposal({
    proposalName,
    federatedGraphName: shop.name,
    namespace: 'default',
    updateAction: { case: 'state', value: 'APPROVED' },
  });

const untilDoneOrWaiting = async (work: Promise<unknown>) => {
  const call = { isDone: false };
  work.finally(() => {
    call.isDone = true;
  });
  while (!call.isDone && !(await isWaiting())) {
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
};

const newMember = async () => {
  const { alice, jim } = people();
  await app.setRules({
    userId: jim.userId,
    organizationId: alice.organizationId,
    rules: [{ role: 'organization-developer' }],
  });
  return { ...jim, organizationId: alice.organizationId };
};

const removeFrom = (db: HubServer['db'], member: { userId: string; organizationId: string }) =>
  new OrganizationRepository(app.setup.server.log, db).removeOrganizationMember({
    userID: member.userId,
    organizationID: member.organizationId,
  });
const openGrantsOf = (member: { userId: string; organizationId: string }) =>
  app.db.$count(
    schema.hubGrants,
    and(
      eq(schema.hubGrants.userId, member.userId),
      eq(schema.hubGrants.organizationId, member.organizationId),
      isNull(schema.hubGrants.revokedAt),
    ),
  );

const oldKey = () => {
  const secret = `hub_${randomUUID()}`;
  return { secret, secretHash: createHash('sha256').update(secret).digest('hex') };
};

const grantsWith = (secretHash: string) =>
  app.db.select().from(schema.hubGrants).where(eq(schema.hubGrants.secretHash, secretHash));

describe('The grants of Hub', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startHubServer({
      dbname,
      enabledFeatures: ['proposals'],
    });
    shop = await createGraph();
    blog = await createGraph();
    letters = await createGraph('type Query { letter: Letter } enum Letter { A B C @inaccessible }');
    gone = await createDeletedGraph();
    const enabled = await app.setup.client.enableProposalsForNamespace({ namespace: 'default', enableProposals: true });
    expect(enabled.response?.code).toBe(EnumStatusCode.OK);
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  describe('Making the token of an agent', () => {
    test('The secret is given once, only its hash is stored, and the log of Cosmo names the token', async () => {
      const { joe } = people();
      const headers = await signedIn(joe);

      const made = await app.createGrant(headers, agentOf(joe, { name: 'my laptop', actions: ['read', 'propose'] }));

      expect(made.status).toBe(201);
      expect(made.secret).toMatch(/^wg_[\w-]{43}$/);
      expect(made.grant).toMatchObject({
        kind: 'agent',
        organizationId: joe.organizationId,
        name: 'my laptop',
        actions: ['read', 'propose'],
        graphs: { kind: 'all' },
        parentId: null,
        lastUsedAt: null,
        revokedAt: null,
      });
      const [row] = await app.db.select().from(schema.hubGrants).where(eq(schema.hubGrants.id, made.grant.id));
      expect(row.secretHash).toBe(createHash('sha256').update(made.secret).digest('hex'));
      expect(JSON.stringify(row)).not.toContain(made.secret);
      const listed = await app.call('GET', `/grants?organizationId=${joe.organizationId}`, headers);
      expect(listed.body).not.toContain(made.secret);
      expect(listed.body).not.toContain(row.secretHash);
      expect(await latestAuditLog('agent_token.created')).toMatchObject({
        actorId: joe.userId,
        actorDisplayName: joe.email,
        auditableDisplayName: 'my laptop',
      });
    });

    test.each([
      ['the token of the CLI', async () => bearer(await app.cliToken(people().joe.email))],
      ['the token of an agent', async () => (await makeAgent(people().joe)).headers],
      ['a grant for work', async () => (await makeWork(await signedIn(people().joe), people().joe)).headers],
    ])('With %s nobody can make, list or revoke tokens', async (_, headersOf) => {
      const { joe } = people();
      const existing = await makeAgent(joe);
      const headers = await headersOf();

      const made = await app.createGrant(headers, agentOf(joe));
      const listed = await app.call('GET', `/grants?organizationId=${joe.organizationId}`, headers);
      const revoked = await app.call('DELETE', `/grants/${existing.id}`, headers);

      expect([made.status, listed.statusCode, revoked.statusCode]).toEqual([403, 403, 403]);
      expect((await app.access(existing.headers)).statusCode).toBe(200);
    });

    test.each([
      ['an end in the past', { expiresAt: inDays(-1) }],
      ['an end after more than a year', { expiresAt: inDays(367) }],
      ['no end', { expiresAt: undefined }],
      ['no action', { actions: [] }],
      ['an unknown action', { actions: ['approve'] }],
      ['no graphs', { graphs: undefined }],
      ['no name', { name: '' }],
      ['an unknown field', { isAdmin: true }],
    ])('A token with %s is refused', async (_, grant) => {
      const { joe } = people();

      const made = await app.createGrant(await signedIn(joe), agentOf(joe, grant));

      expect(made.status).toBe(400);
    });

    test('Nobody makes a token in an organization where they are not a member', async () => {
      const { joe, jim } = people();

      const made = await app.createGrant(await signedIn(joe), agentOf(jim));

      expect(made).toMatchObject({ status: 403, error: 'not_allowed', reason: 'not_a_member' });
    });

    describe('Taking over an old key', () => {
      test('It works with its old secret, and a repeated call answers with the same grant and changes nothing of it', async () => {
        const { joe } = people();
        const { secret, secretHash } = oldKey();
        const headers = await signedIn(joe);
        const name = genID('old-key');

        const made = await app.createGrant(headers, agentOf(joe, { secretHash, name }));
        const before = await grantsWith(secretHash);
        const again = await app.createGrant(
          headers,
          agentOf(joe, {
            secretHash,
            name: 'another name',
            actions: ['read', 'edit', 'propose'],
            graphs: { kind: 'chosen', graphs: [] },
            expiresAt: inDays(300),
          }),
        );

        expect(made.status).toBe(201);
        expect(made.secret).toBeUndefined();
        expect(again).toEqual({ status: 200, grant: made.grant });
        expect(await grantsWith(secretHash)).toEqual(before);
        expect((await app.access(bearer(secret))).json().grant.id).toBe(made.grant.id);
        expect(
          await app.db.$count(
            schema.auditLogs,
            and(
              eq(schema.auditLogs.auditAction, 'agent_token.created'),
              inArray(schema.auditLogs.auditableDisplayName, [name, 'another name']),
            ),
          ),
        ).toBe(1);
      });

      test('Two calls at once make one grant and get the same answer', async () => {
        const { joe } = people();
        const { secretHash } = oldKey();
        const headers = await signedIn(joe);
        const name = genID('old-key');

        const answers = await Promise.all(
          [1, 2].map(() => app.createGrant(headers, agentOf(joe, { secretHash, name }))),
        );

        expect(answers.map(({ status }) => status).sort()).toEqual([200, 201]);
        expect(answers[0].grant).toEqual(answers[1].grant);
        expect(await grantsWith(secretHash)).toHaveLength(1);
        expect(await app.db.$count(schema.auditLogs, eq(schema.auditLogs.auditableDisplayName, name))).toBe(1);
      });

      test.each([
        ['revoked', { revokedAt: subDays(new Date(), 1) }],
        ['expired', { expiresAt: subDays(new Date(), 1) }],
      ])('A grant that is %s stays so, and the refusal says it', async (reason, end) => {
        const { joe } = people();
        const { secret, secretHash } = oldKey();
        const headers = await signedIn(joe);
        await app.createGrant(headers, agentOf(joe, { secretHash }));
        await app.db.update(schema.hubGrants).set(end).where(eq(schema.hubGrants.secretHash, secretHash));

        const again = await app.createGrant(headers, agentOf(joe, { secretHash }));

        expect(again).toEqual({ status: 409, error: 'already_ended', reason });
        expect((await app.access(bearer(secret))).statusCode).toBe(401);
      });

      test('Somebody else, and the owner in another organization, only hear that it is taken, also when it has ended', async () => {
        const { alice, bob, jim } = people();
        await app.setRules({ userId: bob.userId, organizationId: jim.organizationId, rules: [{ role: 'hub-admin' }] });
        const { secretHash } = oldKey();
        const headers = await signedIn(bob);
        expect((await app.createGrant(headers, agentOf(bob, { secretHash }))).status).toBe(201);
        const refusals = async () => [
          await app.createGrant(await signedIn(alice), agentOf(alice, { secretHash })),
          await app.createGrant(headers, agentOf(jim, { secretHash })),
        ];
        const taken = { status: 409, error: 'already_taken_over' };

        expect(await refusals()).toEqual([taken, taken]);
        await app.db
          .update(schema.hubGrants)
          .set({ revokedAt: new Date() })
          .where(eq(schema.hubGrants.secretHash, secretHash));
        expect(await refusals()).toEqual([taken, taken]);
      });
    });
  });

  describe('One person with a password in one browser and single sign-on in another', () => {
    const provider = 'company-a-sso';

    test.each([
      ['the password', ['password', 'sso']],
      ['single sign-on', ['sso', 'password']],
    ] as const)(
      'When %s came first, both make grants, and only single sign-on enters an organization that wants it, before and after a renewal',
      async (_, order) => {
        const { joe } = people();
        const { id: providerId } = await new OidcRepository(app.db).addOidcProvider({
          name: genID('provider'),
          organizationId: joe.organizationId,
          endpoint: 'UNUSED',
          alias: provider,
        });
        onTestFinished(async () => {
          await app.useProvider(joe.userId, undefined);
          await setAllowedProviders([]);
          await app.db.delete(schema.oidcProviders).where(eq(schema.oidcProviders.id, providerId));
        });
        const cookies = { password: '', sso: '' };
        for (const way of order) {
          await app.useProvider(joe.userId, way === 'sso' ? provider : undefined);
          cookies[way] = (await app.signIn(joe.email)).cookie;
        }
        const madeWith = async (cookie: string) => {
          const agent = await app.createGrant({ cookie }, agentOf(joe));
          const work = await app.createGrant({ cookie }, workOf(joe));
          expect([agent.status, work.status]).toEqual([201, 201]);
          return [bearer(agent.secret), { 'cosmo-hub-grant': work.grant.id as string }];
        };
        const byPassword = await madeWith(cookies.password);
        const bySso = await madeWith(cookies.sso);
        const isAllowed = async (headers: Headers) =>
          (await app.access(headers, joe.organizationId)).json().organization.allowed;

        await setAllowedProviders([providerId]);
        const refused = { status: 403, error: 'not_allowed', reason: 'login_method' };
        for (let renewals = 0; renewals < 2; renewals++) {
          const { password, sso } = cookies;
          expect(await isAllowed({ cookie: password })).toBe(false);
          expect(await isAllowed({ cookie: sso })).toBe(true);
          expect(await app.createGrant({ cookie: password }, agentOf(joe))).toMatchObject(refused);
          expect(await app.createGrant({ cookie: password }, workOf(joe))).toMatchObject(refused);
          expect((await app.createGrant({ cookie: sso }, workOf(joe))).status).toBe(201);
          cookies.password = await app.renew(joe.userId, password);
          cookies.sso = await app.renew(joe.userId, sso);
        }
        expect(await Promise.all(byPassword.map((headers) => isAllowed(headers)))).toEqual([false, false]);
        expect(await Promise.all(bySso.map((headers) => isAllowed(headers)))).toEqual([true, true]);
      },
    );

    test('A sign-in with the password keeps no grant of single sign-on alive', async () => {
      const { joe } = people();
      onTestFinished(() => app.useProvider(joe.userId, undefined));
      await app.useProvider(joe.userId, provider);
      const sso = await signedIn(joe);
      const bySso = await app.createGrant(sso, agentOf(joe));
      await app.db
        .update(schema.userSignIns)
        .set({ signedInAt: subDays(new Date(), 31) })
        .where(and(eq(schema.userSignIns.userId, joe.userId), eq(schema.userSignIns.idpAlias, provider)));
      await app.useProvider(joe.userId, undefined);
      const password = await signedIn(joe);

      const byPassword = await app.createGrant(password, agentOf(joe));

      expect(byPassword.status).toBe(201);
      expect((await app.access(bearer(byPassword.secret))).statusCode).toBe(200);
      expect((await app.access(bearer(bySso.secret))).statusCode).toBe(401);
      expect(await app.createGrant(sso, agentOf(joe))).toMatchObject({ status: 403, error: 'sign_in_again' });
    });

    test('A cookie from before the upgrade gives access by the session, and makes a grant only after a new sign-in', async () => {
      const { joe } = people();
      const { cookie } = await signedIn(joe);
      const [session] = await app.db.select().from(schema.sessions).where(eq(schema.sessions.userId, joe.userId));
      const token = await encrypt<UserSession>({ token: { sessionId: session.id, iss: joe.userId }, secret: 'secret' });
      const old = { cookie: `cosmo_user_session=${token}` };

      expect((await app.access(old, joe.organizationId)).json().organization.allowed).toBe(true);
      expect(await app.createGrant(old, agentOf(joe))).toMatchObject({ status: 403, error: 'sign_in_again' });
      expect(await app.createGrant(old, workOf(joe))).toMatchObject({ status: 403, error: 'sign_in_again' });
      expect((await app.createGrant({ cookie }, workOf(joe))).status).toBe(201);
    });
  });

  describe('Work that goes on after the request', () => {
    test('A person starts it with the cookie, and Hub uses its id', async () => {
      const { joe } = people();
      const work = await makeWork(await signedIn(joe), joe);

      const answer = await app.access(work.headers);

      expect(answer.statusCode).toBe(200);
      expect(answer.json()).toMatchObject({
        person: { id: joe.userId, email: joe.email, fullName: 'Test User' },
        organization: { id: joe.organizationId, allowed: true, role: 'editor' },
        grant: { id: work.id, kind: 'work', name: null, isAgent: false },
      });
    });

    test('Work that starts with the token of the CLI is the work of an agent, and never publishes, connects or approves', async () => {
      const { alice } = people();
      const person = as((await makeWork(await signedIn(alice), alice)).headers);
      const work = await makeWork(bearer(await app.cliToken(alice.email)), alice, { name: 'laptop agent' });
      const agent = as(work.headers);
      const created = await agent.createProposal(proposalFor(shop));
      const codesOf = async (client: typeof agent) => {
        const answers = [
          await client.createFederatedGraph({
            name: genID('graph'),
            namespace: 'default',
            routingUrl: DEFAULT_ROUTER_URL,
            labelMatchers: ['team=nobody'],
          }),
          await client.publishFederatedSubgraphs({
            namespace: 'default',
            subgraphs: [{ name: shop.subgraph, schema: 'type Query { hello: String! }' }],
          }),
          await client.getOrganizationWebhookConfigs({}),
          await client.updateProposal({
            proposalName: created.proposalName,
            federatedGraphName: shop.name,
            namespace: 'default',
            updateAction: { case: 'state', value: 'APPROVED' },
          }),
        ];
        return answers.map((answer) => answer.response?.code);
      };

      expect(work.grant).toMatchObject({ name: 'laptop agent', parentId: null, isAgent: true });
      expect(created.response?.code).toBe(EnumStatusCode.OK);
      expect(await codesOf(agent)).toEqual(Array.from({ length: 4 }, () => EnumStatusCode.ERROR_NOT_AUTHORIZED));
      expect(await codesOf(person)).toEqual(Array.from({ length: 4 }, () => EnumStatusCode.OK));
    });

    test('Work that starts with the token of the CLI without a name is the work of the CLI', async () => {
      const { alice } = people();
      await signedIn(alice);

      const work = await makeWork(bearer(await app.cliToken(alice.email)), alice);

      expect(work.grant.name).toBe('WunderGraph CLI');
    });

    test('Work of an agent has the limits of the agent, and never a later end', async () => {
      const { joe } = people();
      const graphs = { kind: 'chosen', graphs: [{ hubGraphId: randomUUID() }] };
      const agent = await makeAgent(joe, { graphs, expiresAt: inDays(2), name: 'nightly' });

      const work = await makeWork(agent.headers, joe, { expiresAt: inDays(20), name: 'another name' });

      expect(work.grant).toMatchObject({ parentId: agent.id, name: 'nightly', actions: ['read'], graphs });
      expect(new Date(work.grant.expiresAt).getTime()).toBeLessThan(new Date(inDays(3)).getTime());
      expect((await app.access(work.headers)).json().grant.isAgent).toBe(true);
    });

    test('Work starts no other work', async () => {
      const { joe } = people();
      const work = await makeWork(await signedIn(joe), joe);

      const made = await app.createGrant(work.headers, workOf(joe));

      expect(made.status).toBe(403);
    });

    test('An agent starts no work in another organization of its owner', async () => {
      const { bob, jim } = people();
      await app.setRules({ userId: bob.userId, organizationId: jim.organizationId, rules: [{ role: 'hub-admin' }] });
      const agent = await makeAgent(bob);

      const made = await app.createGrant(agent.headers, workOf(jim));

      expect(made.status).toBe(403);
    });

    test('Work lasts 30 days at most', async () => {
      const { joe } = people();

      const made = await app.createGrant(await signedIn(joe), workOf(joe, { expiresAt: inDays(31) }));

      expect(made.status).toBe(400);
    });

    test('The secret of an agent is not found by the id of its grant', async () => {
      const agent = await makeAgent(people().joe);

      expect((await app.access({ 'cosmo-hub-grant': agent.id })).statusCode).toBe(401);
    });
  });

  describe('The end of a grant', () => {
    const open = { access: [200, 200], rpc: [EnumStatusCode.OK, EnumStatusCode.OK] };
    const ended = {
      access: [401, 401],
      rpc: [EnumStatusCode.ERROR_NOT_AUTHENTICATED, EnumStatusCode.ERROR_NOT_AUTHENTICATED],
    };

    test('Revoking an agent ends the work it started, is written to the log once, and may be repeated', async () => {
      const { joe } = people();
      const { agent, statuses } = await agentWithWork();
      expect(await statuses()).toEqual(open);
      const headers = await signedIn(joe);

      const first = await app.call('DELETE', `/grants/${agent.id}`, headers);
      const second = await app.call('DELETE', `/grants/${agent.id}`, headers);

      expect([first.statusCode, second.statusCode]).toEqual([204, 204]);
      expect(await statuses()).toEqual(ended);
      const entries = await app.db
        .select()
        .from(schema.auditLogs)
        .where(and(eq(schema.auditLogs.auditAction, 'agent_token.revoked'), eq(schema.auditLogs.actorId, joe.userId)));
      expect(entries).toHaveLength(1);
    });

    test('A grant ends on its day, and the work of an agent with it', async () => {
      const { agent, statuses } = await agentWithWork();

      await app.db
        .update(schema.hubGrants)
        .set({ expiresAt: subDays(new Date(), 1) })
        .where(eq(schema.hubGrants.id, agent.id));

      expect(await statuses()).toEqual(ended);
    });

    test('A grant ends 30 days after its owner last signed in to Cosmo, and goes on when they sign in again', async () => {
      const { joe } = people();
      const { statuses } = await agentWithWork();
      const signedInDaysAgo = (days: number) =>
        app.db
          .update(schema.userSignIns)
          .set({ signedInAt: subDays(new Date(), days) })
          .where(eq(schema.userSignIns.userId, joe.userId));

      await signedInDaysAgo(29);
      expect(await statuses()).toEqual(open);
      await signedInDaysAgo(31);
      expect(await statuses()).toEqual(ended);
      await signedIn(joe);
      expect(await statuses()).toEqual(open);
    });

    test('Logging out of Studio does not end a grant', async () => {
      const { joe } = people();
      const { statuses } = await agentWithWork();

      await app.server.inject({ method: 'GET', url: '/v1/auth/logout', headers: await signedIn(joe) });

      expect(await statuses()).toEqual(open);
    });

    test('The grants of a member who is set inactive can do nothing until the member is active again', async (testContext) => {
      const { bob } = people();
      const agent = await makeAgent(bob);
      const setActive = (active: boolean) =>
        app.db
          .update(schema.organizationsMembers)
          .set({ active })
          .where(eq(schema.organizationsMembers.userId, bob.userId));
      testContext.onTestFinished(async () => {
        await setActive(true);
      });

      await setActive(false);
      const answer = await app.access(agent.headers);
      const graphs = await as(agent.headers).getFederatedGraphs({});
      await setActive(true);

      expect(answer.json().organization).toMatchObject({ allowed: false, reason: 'not_a_member' });
      expect(graphs.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      expect(graphs.graphs).toEqual([]);
      expect((await as(agent.headers).getFederatedGraphs({})).response?.code).toBe(EnumStatusCode.OK);
    });

    test('Removing a person from the organization ends their grants there for good, also when they are invited again', async () => {
      const { tim, jim } = people();
      await app.setRules({ userId: tim.userId, organizationId: jim.organizationId, rules: [{ role: 'hub-viewer' }] });
      const here = await makeAgent(tim);
      const work = await makeWork(here.headers, tim);
      const elsewhere = await makeAgent(tim, { organizationId: jim.organizationId });

      const removed = await app.setup.client.removeOrganizationMember({ email: tim.email });
      await app.setRules({
        userId: tim.userId,
        organizationId: tim.organizationId,
        rules: [{ role: 'organization-admin' }],
      });

      expect(removed.response?.code).toBe(EnumStatusCode.OK);
      expect((await app.access(here.headers)).statusCode).toBe(401);
      expect((await app.access(work.headers)).statusCode).toBe(401);
      expect((await app.access(elsewhere.headers)).statusCode).toBe(200);
    });

    describe('A grant that is made in the moment its owner is removed', () => {
      test.each([
        ['the token of an agent', agentOf],
        ['work', workOf],
      ])('It is refused when the removal comes first, for %s', async (_, grantOf) => {
        const member = await newMember();
        const headers = await signedIn(member);

        const { making } = await app.db.transaction(async (tx) => {
          await removeFrom(tx, member);
          const making = app.createGrant(headers, grantOf(member));
          await untilDoneOrWaiting(making);
          return { making };
        });

        expect(await making).toMatchObject({ status: 403, error: 'not_allowed', reason: 'not_a_member' });
        expect(await openGrantsOf(member)).toBe(0);
      });

      test('It is revoked when the grant comes first', async () => {
        const member = await newMember();

        const { removing } = await app.db.transaction(async (tx) => {
          const made = await new HubGrantRepository(tx).create({
            kind: 'work',
            isAgent: false,
            userId: member.userId,
            organizationId: member.organizationId,
            userFullName: 'Test User',
            actions: ['read'],
            graphs: { kind: 'all' },
            expiresAt: new Date(inDays(1)),
          });
          expect(made).toMatchObject({ ok: true });
          const removing = removeFrom(app.db, member);
          await untilDoneOrWaiting(removing);
          return { removing };
        });

        await removing;
        expect(await openGrantsOf(member)).toBe(0);
      });
    });

    test('A grant ends itself, may do so again, and ends no other', async () => {
      const { joe } = people();
      const work = await makeWork(await signedIn(joe), joe);
      const other = await makeWork(await signedIn(joe), joe);
      const agent = await makeAgent(joe);
      const end = async (id: string, headers: Headers) =>
        (await app.call('DELETE', `/grants/${id}`, headers)).statusCode;

      expect(await end(other.id, work.headers)).toBe(403);
      expect(await end(work.id, work.headers)).toBe(204);
      expect(await end(work.id, work.headers)).toBe(204);
      expect(await end(agent.id, agent.headers)).toBe(204);

      expect((await app.access(work.headers)).statusCode).toBe(401);
      expect((await app.access(agent.headers)).statusCode).toBe(401);
      expect((await app.access(other.headers)).statusCode).toBe(200);
    });

    test('The owner and an admin end the work of a person, and nobody else does', async () => {
      const { alice, joe, tim } = people();
      const first = await makeWork(await signedIn(joe), joe);
      const second = await makeWork(await signedIn(joe), joe);
      await app.setRules({
        userId: tim.userId,
        organizationId: tim.organizationId,
        rules: [{ role: 'organization-viewer' }],
      });
      const endedBy = async (person: { email: string }, id: string) =>
        (await app.call('DELETE', `/grants/${id}`, await signedIn(person))).statusCode;

      expect(await endedBy(tim, first.id)).toBe(404);
      expect(await endedBy(joe, first.id)).toBe(204);
      expect(await endedBy(alice, second.id)).toBe(204);
      expect((await app.access(first.headers)).statusCode).toBe(401);
      expect((await app.access(second.headers)).statusCode).toBe(401);
    });

    test('Making a grant deletes the work of that person that ended more than a week ago, and nothing else', async () => {
      const { joe, alice } = people();
      const cookie = await signedIn(joe);
      const [expired, revoked, recent, running] = await Promise.all([1, 2, 3, 4].map(() => makeWork(cookie, joe)));
      const agent = await makeAgent(joe);
      const ofAlice = await makeWork(await signedIn(alice), alice);
      const set = (id: string, values: { expiresAt?: Date; revokedAt?: Date }) =>
        app.db.update(schema.hubGrants).set(values).where(eq(schema.hubGrants.id, id));
      const eightDaysAgo = subDays(new Date(), 8);
      await set(expired.id, { expiresAt: eightDaysAgo });
      await set(revoked.id, { revokedAt: eightDaysAgo });
      await set(recent.id, { expiresAt: subDays(new Date(), 6) });
      await set(agent.id, { revokedAt: eightDaysAgo });
      await set(ofAlice.id, { expiresAt: eightDaysAgo });

      await makeWork(await signedIn(joe), joe);

      const ids = [expired, revoked, recent, running, agent, ofAlice].map(({ id }) => id);
      const left = await app.db
        .select({ id: schema.hubGrants.id })
        .from(schema.hubGrants)
        .where(inArray(schema.hubGrants.id, ids));
      expect(left.map(({ id }) => id).sort()).toEqual([recent, running, agent, ofAlice].map(({ id }) => id).sort());
    });

    test('A grant keeps the way its maker signed in, and stops when the organization no longer allows it', async (testContext) => {
      const { jim } = people();
      const agent = await makeAgent(jim);
      const allowOnlyGoogle = (isLimited: boolean) =>
        new OrganizationLoginMethodRepository(app.db).setAllowedLoginMethods({
          organizationId: jim.organizationId,
          allowPasswordLogin: false,
          allowGoogleLogin: isLimited,
          allowGithubLogin: false,
          allowedSsoProviderIds: [],
        });
      await allowOnlyGoogle(true);
      testContext.onTestFinished(() => allowOnlyGoogle(false));

      const answer = await app.access(agent.headers);

      expect(answer.json().organization).toMatchObject({ allowed: false, reason: 'login_method' });
      expect((await as(agent.headers).getFederatedGraphs({})).response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    });
  });

  describe('Listing and revoking', () => {
    test('A person sees and revokes their own tokens, an admin those of everybody', async () => {
      const { alice, bob, joe } = people();
      const ofJoe = await makeAgent(joe);
      const ofBob = await makeAgent(bob);
      const idsFor = async (person: { email: string; organizationId: string }) => {
        const answer = await app.call('GET', `/grants?organizationId=${person.organizationId}`, await signedIn(person));
        return answer.json().grants.map((grant: { id: string }) => grant.id);
      };

      expect(await idsFor(joe)).toContain(ofJoe.id);
      expect(await idsFor(joe)).not.toContain(ofBob.id);
      expect(await idsFor(alice)).toEqual(expect.arrayContaining([ofJoe.id, ofBob.id]));

      const byJoe = await app.call('DELETE', `/grants/${ofBob.id}`, await signedIn(joe));
      const byAlice = await app.call('DELETE', `/grants/${ofJoe.id}`, await signedIn(alice));

      expect([byJoe.statusCode, byAlice.statusCode]).toEqual([404, 204]);
      expect((await app.access(ofBob.headers)).statusCode).toBe(200);
      expect((await app.access(ofJoe.headers)).statusCode).toBe(401);
      expect(await idsFor(joe)).toContain(ofJoe.id);
    });

    test('An admin of another organization neither sees nor revokes a token', async () => {
      const { jim, joe } = people();
      const agent = await makeAgent(joe);
      const headers = await signedIn(jim);

      const listed = await app.call('GET', `/grants?organizationId=${joe.organizationId}`, headers);
      const revoked = await app.call('DELETE', `/grants/${agent.id}`, headers);

      expect([listed.statusCode, revoked.statusCode]).toEqual([403, 404]);
    });

    test('The list shows when a token was last used, and leaves out grants for work', async () => {
      const { joe } = people();
      const agent = await makeAgent(joe);
      const work = await makeWork(await signedIn(joe), joe);
      await app.access(agent.headers);

      const answer = await app.call('GET', `/grants?organizationId=${joe.organizationId}`, await signedIn(joe));
      const grants: { id: string; lastUsedAt: string | null; owner: object }[] = answer.json().grants;

      const listed = grants.find((grant) => grant.id === agent.id)!;
      expect(Date.now() - new Date(listed.lastUsedAt!).getTime()).toBeLessThan(20_000);
      expect(listed.owner).toEqual({ id: joe.userId, email: joe.email, fullName: 'Test User' });
      expect(grants.map((grant) => grant.id)).not.toContain(work.id);
    });
  });

  describe('The platform RPCs', () => {
    test('A grant without the secret of Hub is refused', async () => {
      const { joe } = people();
      const agent = await makeAgent(joe);
      const work = await makeWork(await signedIn(joe), joe);

      for (const headers of [agent.headers, work.headers]) {
        for (const secret of ['', 'x'.repeat(hubServiceSecret.length)]) {
          const { response, graphs } = await app
            .platform({ ...headers, 'cosmo-hub-service-secret': secret })
            .getFederatedGraphs({});
          expect(response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
          expect(graphs).toEqual([]);
        }
      }
    });

    test('The calls of each kind are the ones in the snapshot', () => {
      expect({
        read: [...agentCalls.read],
        edit: [...agentCalls.edit],
        propose: [...agentCalls.propose],
        work: [...workCalls],
        service: [...serviceCalls],
      }).toMatchSnapshot();
    });

    test('Every call outside the lists is refused, for an agent and for work', async () => {
      const { alice } = people();
      const agent = as((await makeAgent(alice, { actions: ['read', 'edit', 'propose'] })).headers);
      const work = as((await makeWork(await signedIn(alice), alice)).headers);
      const methods = Object.keys(PlatformService.method) as (keyof typeof agent)[];
      const isRefused = async (client: typeof agent, name: keyof typeof agent) => {
        try {
          const answer = await (client[name] as (req: object) => Promise<{ response?: { code: number } }>)({});
          return answer.response?.code === EnumStatusCode.ERROR_NOT_AUTHORIZED;
        } catch {
          return 'failed';
        }
      };

      const open: string[] = [];
      for (const name of methods) {
        if (!agentCalls.propose.has(name) && (await isRefused(agent, name)) !== true) {
          open.push(`agent: ${name}`);
        }
        if (!workCalls.has(name) && (await isRefused(work, name)) !== true) {
          open.push(`work: ${name}`);
        }
      }

      expect(open).toEqual([]);
    }, 60_000);

    test('A service other than the platform is closed to grants', async () => {
      const agent = await makeAgent(people().alice);
      const ai = createClient(
        AIService,
        createConnectTransport({
          httpVersion: '1.1',
          baseUrl: app.address,
          interceptors: [
            (next) => (req) => {
              req.header.set('authorization', agent.headers.authorization);
              req.header.set('cosmo-hub-service-secret', hubServiceSecret);
              return next(req);
            },
          ],
        }),
      );

      const answer = await ai.generateQuery({ version: '1', prompt: 'hello' });

      expect(answer.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
    });

    test('An agent that may only read proposes nothing', async () => {
      const agent = await makeAgent(people().joe);

      const answer = await as(agent.headers).createProposal(proposalFor(shop));

      expect(answer.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    });

    test('An agent creates and closes a proposal, never approves or publishes it, and the log names person and agent', async () => {
      const { joe } = people();
      const agent = await makeAgent(joe, { actions: ['read', 'propose'], name: 'schema bot' });
      const work = await makeWork(agent.headers, joe);

      const created = await as(work.headers).createProposal(proposalFor(shop));
      expect(created.response?.code).toBe(EnumStatusCode.OK);
      expect(await latestAuditLog('proposal.created')).toMatchObject({
        actorId: joe.userId,
        actorDisplayName: joe.email,
        actorType: 'user',
        agentName: 'schema bot',
        source: 'cosmo',
      });
      const setState = async (headers: Headers, value: string) => {
        const answer = await as(headers).updateProposal({
          proposalName: created.proposalName,
          federatedGraphName: shop.name,
          namespace: 'default',
          updateAction: { case: 'state', value },
        });
        return answer.response?.code;
      };

      for (const headers of [agent.headers, work.headers]) {
        expect(await setState(headers, 'APPROVED')).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
        expect(await setState(headers, 'PUBLISHED')).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      }
      expect(await setState(agent.headers, 'CLOSED')).toBe(EnumStatusCode.OK);
      expect(await latestAuditLog('proposal.closed')).toMatchObject({ actorId: joe.userId, agentName: 'schema bot' });
    });

    test('Work that a person started approves as that person, and the log names no agent', async () => {
      const { joe } = people();
      const work = await makeWork(await signedIn(joe), joe);
      const created = await as(work.headers).createProposal(proposalFor(shop));

      const approved = await as(work.headers).updateProposal({
        proposalName: created.proposalName,
        federatedGraphName: shop.name,
        namespace: 'default',
        updateAction: { case: 'state', value: 'APPROVED' },
      });

      expect(approved.response?.code).toBe(EnumStatusCode.OK);
      expect(await latestAuditLog('proposal.approved')).toMatchObject({ actorId: joe.userId, agentName: null });
    });

    test('Work of a viewer proposes and publishes nothing', async () => {
      const { alice, jim } = people();
      await app.setRules({
        userId: jim.userId,
        organizationId: alice.organizationId,
        rules: [{ role: 'organization-viewer' }],
      });
      const work = await makeWork(await signedIn(jim), alice);

      const proposed = await as(work.headers).createProposal(proposalFor(shop));
      const graph = await as(work.headers).createFederatedGraph({
        name: genID('graph'),
        namespace: 'default',
        routingUrl: DEFAULT_ROUTER_URL,
        labelMatchers: [],
      });

      expect(proposed.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      expect(graph.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    });

    test('Work of an agent for a person creates a graph, and the log names the agent', async () => {
      const { joe } = people();
      const work = await makeWork(await signedIn(joe), joe, { name: 'WunderGraph' });

      const graph = await as(work.headers).createFederatedGraph({
        name: genID('graph'),
        namespace: 'default',
        routingUrl: DEFAULT_ROUTER_URL,
        labelMatchers: ['team=nobody'],
      });

      expect(graph.response?.code).toBe(EnumStatusCode.OK);
      expect(await latestAuditLog('federated_graph.created')).toMatchObject({
        actorId: joe.userId,
        agentName: 'WunderGraph',
      });
    });

    test('Work that a person started turns a monograph into a federated graph when the person may', async () => {
      const { alice, joe, jim } = people();
      const name = genID('monograph');
      const created = await app.setup.client.createMonograph({
        name,
        namespace: 'default',
        routingUrl: DEFAULT_ROUTER_URL,
        graphUrl: DEFAULT_SUBGRAPH_URL_ONE,
      });
      expect(created.response?.code).toBe(EnumStatusCode.OK);
      await app.setRules({
        userId: jim.userId,
        organizationId: alice.organizationId,
        rules: [{ role: 'organization-viewer' }],
      });
      const migrate = async (person: { email: string }) => {
        const work = await makeWork(await signedIn(person), alice);
        return (await as(work.headers).migrateMonograph({ name, namespace: 'default' })).response?.code;
      };

      expect(await migrate(jim)).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      expect(await migrate(joe)).toBe(EnumStatusCode.OK);
      const { graph } = await app.setup.client.getFederatedGraphByName({ name, namespace: 'default' });
      expect(graph?.supportsFederation).toBe(true);
    });
  });

  test('Work that connects stops when its owner is no longer an organization admin, and goes on to publish', async () => {
    const { bob } = people();
    const setRole = (role: 'organization-admin' | 'organization-developer') =>
      app.setRules({ userId: bob.userId, organizationId: bob.organizationId, rules: [{ role }] });
    onTestFinished(() => setRole('organization-admin'));
    const client = as((await makeWork(await signedIn(bob), bob)).headers);
    const codes = async () => {
      const answers = [
        await client.getOrganizationWebhookConfigs({}),
        await client.createOrganizationWebhookConfig({ endpoint: 'http://localhost:9/', key: 'key', events: [] }),
        await client.deleteFederatedSubgraph({ subgraphName: 'no-such-subgraph', namespace: 'default' }),
        await client.createFederatedGraph({
          name: genID('graph'),
          namespace: 'default',
          routingUrl: DEFAULT_ROUTER_URL,
          labelMatchers: ['team=nobody'],
        }),
      ];
      return answers.map((answer) => answer.response?.code);
    };

    expect(await codes()).toEqual([
      EnumStatusCode.OK,
      EnumStatusCode.OK,
      EnumStatusCode.ERR_NOT_FOUND,
      EnumStatusCode.OK,
    ]);
    await setRole('organization-developer');
    expect(await codes()).toEqual([
      EnumStatusCode.ERROR_NOT_AUTHORIZED,
      EnumStatusCode.ERROR_NOT_AUTHORIZED,
      EnumStatusCode.ERROR_NOT_AUTHORIZED,
      EnumStatusCode.OK,
    ]);
  });

  describe('What a grant reads', () => {
    test('A grant reads no schema and no changelog outside its graphs', async () => {
      const { alice } = people();
      const reader = as((await makeAgent(alice)).headers);

      for (const { id: schemaVersionId, targetId } of gone.versions) {
        const read = await reader.getSdlBySchemaVersion({ schemaVersionId, targetId: targetId! });
        expect(read.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
        expect(read.sdl ?? '').toBe('');
      }
      const version = gone.versions.find(({ targetId }) => targetId === gone.graphTargetId)!;
      const changelog = await reader.getChangelogBySchemaVersion({ schemaVersionId: version.id });
      expect(changelog.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    });

    test('A shared subgraph shows only the composition of the graphs of the grant', async () => {
      const other = genID('graph');
      await createFederatedGraph(app.setup.client, other, 'default', [`team=${shop.team}`], DEFAULT_ROUTER_URL);
      const reader = as((await limitedTo([await app.linkedTo(people().alice.organizationId, shop.id)])).headers);
      const read = async (fedGraphName: string) =>
        (await reader.getSubgraphSDLFromLatestComposition({ name: shop.subgraph, fedGraphName, namespace: 'default' }))
          .response?.code;

      expect(await read(shop.name)).toBe(EnumStatusCode.OK);
      expect(await read(other)).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    });

    test('The token for requests to the router is left out for a grant', async () => {
      const { alice } = people();
      const read = (client: ReturnType<typeof as>) =>
        client.getFederatedGraphByName({ name: shop.name, namespace: 'default' });

      const byGrant = await read(as((await makeAgent(alice)).headers));
      const byPerson = await read(
        app.platform({ ...(await signedIn(alice)), 'cosmo-org-slug': alice.organizationSlug }),
      );

      expect(byGrant.graph?.name).toBe(shop.name);
      expect(byGrant.graphRequestToken).toBe('');
      expect(byPerson.graphRequestToken).not.toBe('');
    });
  });

  describe('A proposal of an editor in Hub', () => {
    test('It is created and approved through Hub, and not by the same person with the same cookie past Hub', async () => {
      const throughHub = await openBy({ 'cosmo-hub-service-secret': hubServiceSecret });
      const pastHub = await openBy({});
      const wrongSecret = await openBy({ 'cosmo-hub-service-secret': 'x'.repeat(hubServiceSecret.length) });

      const created = await throughHub.createProposal(proposalFor(shop));
      expect(created.response?.code).toBe(EnumStatusCode.OK);

      for (const client of [pastHub, wrongSecret]) {
        const refused = await client.createProposal(proposalFor(shop));
        expect(refused.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
        expect((await approve(client, created.proposalName)).response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      }
      expect((await approve(throughHub, created.proposalName)).response?.code).toBe(EnumStatusCode.OK);
      expect((await approve(pastHub, created.proposalName)).response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    });
  });

  test('The subgraphs of an approved proposal stay as they were approved', async () => {
    const { joe } = people();
    const client = as((await makeAgent(joe, { actions: ['read', 'propose'] })).headers);
    const { proposalId, proposalName } = await client.createProposal(proposalFor(shop));
    const subgraphsOf = () =>
      app.db.select().from(schema.proposalSubgraphs).where(eq(schema.proposalSubgraphs.proposalId, proposalId));
    const approved = await subgraphsOf();

    const change = await app.db.transaction(async (tx) => {
      await tx.update(schema.proposals).set({ state: 'APPROVED' }).where(eq(schema.proposals.id, proposalId));
      const call = { isDone: false };
      const answer = client
        .updateProposal({
          proposalName,
          federatedGraphName: shop.name,
          namespace: 'default',
          updateAction: {
            case: 'updatedSubgraphs',
            value: {
              subgraphs: [
                {
                  name: shop.subgraph,
                  schemaSDL: 'type Query { hello: String! world: String! }',
                  isDeleted: false,
                  isNew: false,
                  labels: [],
                },
              ],
            },
          },
        })
        .finally(() => {
          call.isDone = true;
        });
      while (!call.isDone && !(await isWaiting())) {
        await new Promise((resolve) => setTimeout(resolve, 20));
      }
      return { answer };
    });

    const { response } = await change.answer;
    expect(response).toMatchObject({
      code: EnumStatusCode.ERR,
      details: 'Proposal is in APPROVED state, cannot update subgraphs',
    });
    expect(await subgraphsOf()).toEqual(approved);
  });

  describe('An agent that is limited to one graph', () => {
    test('It reads and proposes in its graph and the subgraphs of it, and sees nothing else, though its owner is an admin', async () => {
      const agent = await limitedTo([await app.linkedTo(people().alice.organizationId, shop.id)]);
      const client = as(agent.headers);
      const codes = async (graph: typeof shop) => ({
        graph: (await client.getFederatedGraphByName({ name: graph.name, namespace: 'default' })).response?.code,
        subgraph: (await client.getSubgraphByName({ name: graph.subgraph, namespace: 'default' })).response?.code,
        proposals: (await client.getProposalsByFederatedGraph({ federatedGraphName: graph.name, namespace: 'default' }))
          .response?.code,
        proposal: (await client.createProposal(proposalFor(graph))).response?.code,
      });

      const { graphs } = await client.getFederatedGraphs({});
      const { namespaces } = await client.getNamespaces({});

      expect(graphs.map((graph) => graph.name)).toEqual([shop.name]);
      expect(namespaces.map((namespace) => namespace.name)).toEqual(['default']);
      expect(await codes(shop)).toEqual({
        graph: EnumStatusCode.OK,
        subgraph: EnumStatusCode.OK,
        proposals: EnumStatusCode.OK,
        proposal: EnumStatusCode.OK,
      });
      expect(await codes(blog)).toEqual({
        graph: EnumStatusCode.ERROR_NOT_AUTHORIZED,
        subgraph: EnumStatusCode.ERROR_NOT_AUTHORIZED,
        proposals: EnumStatusCode.ERROR_NOT_AUTHORIZED,
        proposal: EnumStatusCode.ERROR_NOT_AUTHORIZED,
      });
    });

    describe('A proposal for a subgraph that other graphs use too', () => {
      const [twin, clash] = [genID('twin'), genID('clash')];
      const operations = new Map<string, ReturnType<typeof operationOf>[]>();
      let twinId = '';

      beforeEach(() => {
        operations.set(letters.id, [operationOf(letters.id, 1, 2026), operationOf(letters.id, 2, 2026)]);
        operations.set(
          twinId,
          [1, 2, 3].map((number) => operationOf(twinId, number, 2020)),
        );
      });
      beforeAll(async () => {
        const { client } = app.setup;
        vi.spyOn(SchemaUsageTrafficInspector.prototype, 'inspect').mockImplementation((changes, { federatedGraphId }) =>
          Promise.resolve(
            new Map([
              [
                changes[0].schemaChangeId,
                (operations.get(federatedGraphId) ?? []).map((operation) => ({
                  ...operation,
                  schemaChangeId: changes[0].schemaChangeId,
                })),
              ],
            ]),
          ),
        );
        await createFederatedGraph(client, twin, 'default', [`team=${letters.team}`], DEFAULT_ROUTER_URL);
        const twinGraph = await client.getFederatedGraphByName({ name: twin, namespace: 'default' });
        twinId = twinGraph.graph!.id;
        const issues = [pruneIssue({ id: letters.id, name: letters.name }), pruneIssue({ id: twinId, name: twin })];
        vi.spyOn(SchemaGraphPruningRepository.prototype, 'performSchemaGraphPruningCheck').mockResolvedValue({
          errors: issues,
          warnings: issues,
        });
        await createFederatedGraph(
          client,
          clash,
          'default',
          [`team=${letters.team},team=${blog.team}`],
          DEFAULT_ROUTER_URL,
        );
      });

      afterAll(() => {
        vi.restoreAllMocks();
      });

      test('A token for one graph learns that others break, but not which ones or how', async () => {
        const agent = await limitedTo([await app.linkedTo(people().alice.organizationId, letters.id)]);

        for (const answer of await proposalAndUpdate(as(agent.headers))) {
          expect(graphsNamedIn(answer)).toEqual({
            code: EnumStatusCode.OK,
            broken: [''],
            changed: [
              ['', ''],
              [letters.name, 'Letter.C'],
            ],
          });
          expect(answer.compositionErrors[0].message).toBe(
            'Another graph that uses a subgraph of this proposal does not compose with it.',
          );
          expect(JSON.stringify(answer)).not.toMatch(new RegExp(`${twin}|${clash}|${blog.subgraph}`));
        }
      });

      test('A token for one graph learns that fields and operations of others are hit, but not which ones or how many', async () => {
        const agent = await limitedTo([await app.linkedTo(people().alice.organizationId, letters.id)]);

        for (const answer of await proposalAndUpdate(as(agent.headers))) {
          expect(answer.graphPruneErrors.map((issue) => [issue.federatedGraphName, issue.fieldPath])).toEqual([
            [letters.name, 'Query.letter'],
            ['', ''],
          ]);
          expect(answer.graphPruneWarnings.map((issue) => issue.federatedGraphName)).toEqual([letters.name]);
          expect(answer.operationUsageStats).toMatchObject({
            totalOperations: 3,
            safeOperations: 0,
            firstSeenAt: new Date(Date.UTC(2026, 0, 1)).toUTCString(),
          });
        }
      });

      test('A token for one graph learns that only the operations of others are hit', async () => {
        operations.delete(letters.id);
        const agent = await limitedTo([await app.linkedTo(people().alice.organizationId, letters.id)]);

        for (const answer of await proposalAndUpdate(as(agent.headers))) {
          expect(answer.operationUsageStats).toMatchObject({ totalOperations: 1, safeOperations: 0 });
          expect(JSON.stringify(answer.operationUsageStats)).not.toContain('2020');
        }
      });

      test('A token for all graphs is told each of them', async () => {
        const agent = await makeAgent(people().alice, { actions: ['read', 'propose'] });

        for (const answer of await proposalAndUpdate(as(agent.headers))) {
          expect(graphsNamedIn(answer)).toMatchObject({
            code: EnumStatusCode.OK,
            changed: [
              [letters.name, 'Letter.C'],
              [twin, 'Letter.C'],
            ].sort(),
          });
          expect(new Set(answer.compositionErrors.map((error) => error.federatedGraphName))).toEqual(new Set([clash]));
          expect(answer.graphPruneErrors.map((issue) => issue.federatedGraphName)).toEqual([letters.name, twin]);
          expect(answer.graphPruneWarnings.map((issue) => issue.federatedGraphName)).toEqual([letters.name, twin]);
          expect(answer.operationUsageStats?.totalOperations).toBe(5);
        }
      });
    });

    test.each([
      ['an empty list', () => []],
      ['a graph that is only in Hub', () => [{ hubGraphId: randomUUID() }]],
    ])('With %s it sees nothing in Cosmo', async (_, graphs) => {
      const client = as((await limitedTo(graphs())).headers);

      expect((await client.getFederatedGraphs({})).graphs).toEqual([]);
      expect((await client.getNamespaces({})).namespaces).toEqual([]);
      expect((await client.getFederatedGraphByName({ name: shop.name, namespace: 'default' })).response?.code).toBe(
        EnumStatusCode.ERROR_NOT_AUTHORIZED,
      );
    });
  });
});
