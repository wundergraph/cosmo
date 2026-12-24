import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { NamespaceLoginMethodRepository } from '../../src/core/repositories/NamespaceLoginMethodRepository.js';
import { OrganizationLoginMethodRepository } from '../../src/core/repositories/OrganizationLoginMethodRepository.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { createNamespace, createFederatedGraph, DEFAULT_ROUTER_URL } from '../test-util.js';
import { hubServiceSecret, startSignedInServer } from '../signed-in-server.js';
import { bearer, inDays, startHubServer, type HubServer } from './hub-server.js';

const staffAccessGroupId = randomUUID();
let dbname = '';
let app: HubServer;

const people = () => ({
  alice: app.setup.users.adminAliceCompanyA,
  joe: app.setup.users.devJoeCompanyA!,
  tim: app.setup.users.viewerTimCompanyA!,
  jim: app.setup.users.adminJimCompanyB!,
});

const signedIn = async (email: string) => ({ cookie: (await app.signIn(email)).cookie });

const allowOnlyGoogle = (organizationId: string, isLimited: boolean) =>
  new OrganizationLoginMethodRepository(app.db).setAllowedLoginMethods({
    organizationId,
    allowPasswordLogin: false,
    allowGoogleLogin: isLimited,
    allowGithubLogin: false,
    allowedSsoProviderIds: [],
  });

describe('GET /v1/hub/access', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startHubServer({ dbname, config: { staffAccessGroupId } });
    const { alice, joe } = people();
    await app.db.insert(schema.organizationGroups).values({
      id: staffAccessGroupId,
      organizationId: alice.organizationId,
      name: 'staff-access',
      description: '',
      builtin: false,
    });
    const [member] = await app.db
      .select()
      .from(schema.organizationsMembers)
      .where(eq(schema.organizationsMembers.userId, joe.userId));
    await app.db
      .insert(schema.organizationGroupMembers)
      .values({ organizationMemberId: member.id, groupId: staffAccessGroupId });
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  describe('The secret of Hub', () => {
    test.each([
      ['no secret', {}],
      ['a wrong secret', { 'cosmo-hub-service-secret': hubServiceSecret.replace('a', 'b') }],
      ['the beginning of the secret', { 'cosmo-hub-service-secret': hubServiceSecret.slice(0, -1) }],
    ])('A call with %s is refused with 403 and clears no cookie', async (_, headers) => {
      const { cookie } = await signedIn(people().alice.email);

      const answers = await Promise.all(
        (
          [
            ['GET', '/access'],
            ['GET', '/grants'],
            ['POST', '/grants'],
            ['DELETE', `/grants/${randomUUID()}`],
            ['POST', '/organizations'],
            ['POST', '/audit-logs'],
            ['PUT', `/graph-links/${randomUUID()}`],
            ['GET', `/members?organizationId=${randomUUID()}`],
          ] as const
        ).map(([method, url]) => app.server.inject({ method, url: `/v1/hub${url}`, headers: { cookie, ...headers } })),
      );

      expect(answers.map((answer) => answer.statusCode)).toEqual([403, 403, 403, 403, 403, 403, 403, 403]);
      expect(answers.flatMap((answer) => answer.headers['set-cookie'] ?? [])).toEqual([]);
    });

    test('Without a configured secret there are no routes for Hub', async (testContext) => {
      const otherDbname = await beforeAllSetup();
      const other = await startSignedInServer({ dbname: otherDbname, config: { hubServiceSecret: undefined } });
      testContext.onTestFinished(async () => {
        await other.close();
        await afterAllSetup(otherDbname);
      });

      const answer = await other.server.inject({
        method: 'GET',
        url: '/v1/hub/access',
        headers: { 'cosmo-hub-service-secret': hubServiceSecret },
      });

      expect(answer.statusCode).toBe(404);
    });
  });

  describe('A signed-in person', () => {
    test('An admin who asks with the cookie gets who they are, their organizations and their rights in the named one', async () => {
      const { alice } = people();

      const answer = await app.access(await signedIn(alice.email), alice.organizationId);

      const organization = { id: alice.organizationId, slug: alice.organizationSlug, name: alice.organizationName };
      expect(answer.statusCode).toBe(200);
      expect(answer.json()).toEqual({
        person: { id: alice.userId, email: alice.email, fullName: 'Test User', signedInThrough: null },
        organizations: [{ ...organization, allowed: true }],
        organization: {
          ...organization,
          allowed: true,
          isOrganizationAdmin: true,
          role: 'admin',
          graphs: [],
          namespaces: [],
          hiddenGraphs: [],
          hiddenNamespaces: [],
        },
      });
    });

    test('A developer who asks with the token of the CLI gets the same answer as with the cookie', async () => {
      const { joe } = people();

      const withCookie = await app.access(await signedIn(joe.email), joe.organizationId);
      const withToken = await app.access(bearer(await app.cliToken(joe.email)), joe.organizationId);

      expect(withToken.statusCode).toBe(200);
      expect(withToken.json()).toEqual(withCookie.json());
      expect(withToken.json().organization).toMatchObject({ role: 'editor', isOrganizationAdmin: false });
    });

    test('The answer names the way each credential signed in, also for a grant that was made with it', async (testContext) => {
      const { jim } = people();
      testContext.onTestFinished(() => app.useProvider(jim.userId, undefined));
      const password = await signedIn(jim.email);
      await app.useProvider(jim.userId, 'company-sso');
      const sso = await signedIn(jim.email);
      const cli = bearer(await app.cliToken(jim.email));
      const wayOf = async (headers: Record<string, string>) =>
        (await app.access(headers)).json().person.signedInThrough;
      const wayOfGrantBy = async (headers: Record<string, string>) => {
        const { grant } = await app.createGrant(headers, {
          kind: 'work',
          organizationId: jim.organizationId,
          expiresAt: inDays(1),
        });
        return wayOf({ 'cosmo-hub-grant': grant.id });
      };

      expect([await wayOf(password), await wayOfGrantBy(password)]).toEqual([null, null]);
      expect([await wayOf(sso), await wayOfGrantBy(sso)]).toEqual(['company-sso', 'company-sso']);
      expect([await wayOf(cli), await wayOfGrantBy(cli)]).toEqual(['company-sso', 'company-sso']);
    });

    test('An admin in Hub is told apart from an organization admin of Cosmo', async () => {
      const { alice, jim } = people();
      await app.setRules({ userId: alice.userId, organizationId: jim.organizationId, rules: [{ role: 'hub-admin' }] });

      const answer = await app.access(await signedIn(alice.email), jim.organizationId);

      expect(answer.json().organization).toMatchObject({ role: 'admin', isOrganizationAdmin: false });
    });

    test('A person who is an admin in one organization and a viewer in another gets the right role for each at the same moment', async () => {
      const { alice, jim } = people();
      await app.setRules({ userId: alice.userId, organizationId: jim.organizationId, rules: [{ role: 'hub-viewer' }] });
      const headers = await signedIn(alice.email);

      const answers = await Promise.all(
        Array.from({ length: 20 }, (_, index) =>
          app.access(headers, index % 2 === 0 ? alice.organizationId : jim.organizationId),
        ),
      );

      expect(answers.map((answer) => answer.json().organization.role)).toEqual(
        Array.from({ length: 20 }, (_, index) => (index % 2 === 0 ? 'admin' : 'viewer')),
      );
    });

    test('A renewed cookie comes with the answer and belongs to the person who asked', async () => {
      const { alice, joe } = people();
      const headers = await Promise.all([signedIn(alice.email), signedIn(joe.email)]);
      const expired = `h.${Buffer.from(JSON.stringify({ exp: 1 })).toString('base64url')}.s`;
      await app.db.update(schema.sessions).set({ accessToken: expired });

      const answers = await Promise.all(headers.map((header) => app.access(header)));

      for (const [index, person] of [alice, joe].entries()) {
        const renewed = [answers[index].headers['set-cookie'] ?? []].flat()[0].split(';')[0];
        expect(answers[index].json().person.id).toBe(person.userId);
        expect(renewed).not.toBe(headers[index].cookie);
        expect((await app.access({ cookie: renewed })).json().person.id).toBe(person.userId);
      }
    });
  });

  describe('Nobody is signed in', () => {
    test.each([
      ['no credential', {}, true],
      ['a cookie that cannot be read', { cookie: 'cosmo_user_session=rubbish' }, true],
      ['a token that Keycloak does not know', { authorization: 'Bearer rubbish' }, false],
      ['a token of an agent that nobody made', { authorization: 'Bearer wg_rubbish' }, false],
      ['the id of a grant that nobody made', { 'cosmo-hub-grant': randomUUID() }, false],
      ['a grant that is not an id', { 'cosmo-hub-grant': 'rubbish' }, false],
    ])('A call with %s is answered with 401', async (_, headers, clearsCookie) => {
      const answer = await app.access(headers as Record<string, string>);

      expect(answer.statusCode).toBe(401);
      expect(answer.json()).toEqual({ error: 'not_signed_in' });
      expect(answer.headers['set-cookie'] !== undefined).toBe(clearsCookie);
    });

    test('An API key is not a person', async () => {
      const answer = await app.access(bearer(people().alice.apiKey));

      expect(answer.statusCode).toBe(401);
    });
  });

  describe('An organization that the person may not enter', () => {
    test('The way of signing in is named as the reason, and the other organizations stay open', async (testContext) => {
      const { alice, jim } = people();
      await app.setRules({ userId: alice.userId, organizationId: jim.organizationId, rules: [{ role: 'hub-viewer' }] });
      await allowOnlyGoogle(jim.organizationId, true);
      testContext.onTestFinished(() => allowOnlyGoogle(jim.organizationId, false));

      const answer = await app.access(await signedIn(alice.email), jim.organizationId);

      expect(answer.statusCode).toBe(200);
      expect(answer.json().organization).toEqual({
        id: jim.organizationId,
        allowed: false,
        reason: 'login_method',
      });
      expect(answer.json().organizations).toMatchObject([
        { id: alice.organizationId, allowed: true },
        { id: jim.organizationId, allowed: false, reason: 'login_method' },
      ]);
      expect([answer.headers['set-cookie']].flat()).not.toContainEqual(expect.stringMatching(/^cosmo_user_session=;/));
    });

    test('A deactivated organization is named as deactivated', async (testContext) => {
      const { jim } = people();
      const setDeactivated = (isDeactivated: boolean) =>
        app.db
          .update(schema.organizations)
          .set({ isDeactivated })
          .where(eq(schema.organizations.id, jim.organizationId));
      await setDeactivated(true);
      testContext.onTestFinished(async () => {
        await setDeactivated(false);
      });

      const answer = await app.access(await signedIn(jim.email), jim.organizationId);

      expect(answer.statusCode).toBe(200);
      expect(answer.json().organization).toMatchObject({ allowed: false, reason: 'deactivated' });
    });

    test('An organization that is queued for deletion is open to its admin only', async (testContext) => {
      const { alice, joe } = people();
      const setQueued = (queuedForDeletionAt: Date | null) =>
        app.db
          .update(schema.organizations)
          .set({ queuedForDeletionAt })
          .where(eq(schema.organizations.id, alice.organizationId));
      await setQueued(new Date());
      testContext.onTestFinished(async () => {
        await setQueued(null);
      });

      const admin = await app.access(await signedIn(alice.email), alice.organizationId);
      const developer = await app.access(await signedIn(joe.email), alice.organizationId);

      expect(admin.json().organization).toMatchObject({ allowed: true });
      expect(developer.json().organization).toMatchObject({ allowed: false, reason: 'deactivated' });
    });

    test.each([
      ['another organization', () => people().jim.organizationId],
      ['an organization that does not exist', () => randomUUID()],
    ])('%s is answered as not a member', async (_, organizationId) => {
      const answer = await app.access(await signedIn(people().joe.email), organizationId());

      expect(answer.json().organization).toEqual({
        id: expect.any(String),
        allowed: false,
        reason: 'not_a_member',
      });
    });

    test('A member who was set inactive is not a member', async (testContext) => {
      const { tim } = people();
      const setActive = (active: boolean) =>
        app.db
          .update(schema.organizationsMembers)
          .set({ active })
          .where(eq(schema.organizationsMembers.userId, tim.userId));
      const headers = await signedIn(tim.email);
      await setActive(false);
      testContext.onTestFinished(async () => {
        await setActive(true);
      });

      const answer = await app.access(headers, tim.organizationId);

      expect(answer.json()).toMatchObject({
        organizations: [],
        organization: { allowed: false, reason: 'not_a_member' },
      });
    });

    test('The WunderGraph organization refuses a sign-in through the provider of another organization', async (testContext) => {
      const { alice } = people();
      await app.useProvider(alice.userId, 'company-b-sso');
      testContext.onTestFinished(() => app.useProvider(alice.userId, undefined));

      const answer = await app.access(await signedIn(alice.email), alice.organizationId);

      expect(answer.json().organization).toMatchObject({ allowed: false, reason: 'login_method' });
    });

    test('WunderGraph staff who are not members see nothing', async () => {
      const { alice, jim, joe } = people();
      const headers = await signedIn(joe.email);
      const session = await app.server.inject({ method: 'GET', url: '/v1/auth/session', headers });
      expect(session.json().hasStaffAccess).toBe(true);

      const answer = await app.access(headers, jim.organizationId);

      expect(answer.json().organization).toMatchObject({ allowed: false, reason: 'not_a_member' });
      expect(answer.json().organizations.map(({ id }: { id: string }) => id)).toEqual([alice.organizationId]);
    });
  });

  test('The graphs of a namespace that the way of signing in shuts out are named as hidden', async (testContext) => {
    const { alice } = people();
    const { client } = app.setup;
    await createNamespace(client, 'guarded');
    await createFederatedGraph(client, 'open-graph', 'default', ['team=a'], DEFAULT_ROUTER_URL);
    await createFederatedGraph(client, 'guarded-graph', 'guarded', ['team=a'], DEFAULT_ROUTER_URL);
    const { graph } = await client.getFederatedGraphByName({ name: 'guarded-graph', namespace: 'guarded' });
    const { namespaces } = await client.getNamespaces({});
    const guarded = namespaces.find((namespace) => namespace.name === 'guarded')!;
    const repo = new NamespaceLoginMethodRepository(app.db);
    await repo.setMappings({
      organizationId: alice.organizationId,
      mappings: [
        {
          namespaceId: guarded.id,
          ssoProviderIds: [],
          allowPasswordLogin: false,
          allowGoogleLogin: true,
          allowGithubLogin: false,
        },
      ],
    });
    testContext.onTestFinished(() => repo.setMappings({ organizationId: alice.organizationId, mappings: [] }));

    const answer = await app.access(await signedIn(alice.email), alice.organizationId);

    expect(answer.json().organization).toMatchObject({
      role: 'admin',
      hiddenGraphs: [graph!.id],
      hiddenNamespaces: [guarded.id],
    });
  });

  describe('While Keycloak is broken', () => {
    test.each([
      ['the cookie', (headers: { cookie: string }) => headers],
      ['the token of the CLI', () => ({ authorization: 'Bearer eyJ.token' })],
    ])('A call with %s is answered with 503 and the cookie is kept', async (_, headersFrom) => {
      const headers = headersFrom(await signedIn(people().alice.email));
      app.keycloak.setFault({ status: 500 });

      const during = await app.access(headers as Record<string, string>);
      app.keycloak.setFault(undefined);

      expect(during.statusCode).toBe(503);
      expect(during.json()).toEqual({ error: 'unavailable' });
      expect(during.headers['set-cookie']).toBeUndefined();
    });
  });

  test('An organization that is not an id is a mistake of the caller', async () => {
    const answer = await app.access(await signedIn(people().alice.email), 'company-a');

    expect(answer.statusCode).toBe(400);
  });
});

const sorted = (...members: { userId: string }[]) => members.map(({ userId }) => userId).sort();

describe('POST /v1/hub/organizations', () => {
  let own: HubServer;
  let ownDbname = '';

  beforeAll(async () => {
    ownDbname = await beforeAllSetup();
    own = await startHubServer({ dbname: ownDbname });
  }, 60_000);

  afterAll(async () => {
    await own.close();
    await afterAllSetup(ownDbname);
  });

  const membersOf = async (...ids: string[]) => {
    const answer = await own.call('POST', '/organizations', {}, { ids });
    const organizations: { id: string; memberIds: string[] }[] = answer.json().organizations;
    return Object.fromEntries(organizations.map(({ id, memberIds }) => [id, [...memberIds].sort()]));
  };

  test('Each organization of one call names the ids of its own active members, and of nobody who is inactive or removed', async () => {
    const {
      adminAliceCompanyA: alice,
      adminBobCompanyA: bob,
      devJoeCompanyA: joe,
      viewerTimCompanyA: tim,
      adminJimCompanyB: jim,
    } = own.setup.users;
    const ids = [alice.organizationId, jim!.organizationId];
    expect(await membersOf(...ids)).toEqual({
      [alice.organizationId]: sorted(alice, bob!, joe!, tim!),
      [jim!.organizationId]: sorted(jim!),
    });

    await own.db
      .update(schema.organizationsMembers)
      .set({ active: false })
      .where(eq(schema.organizationsMembers.userId, joe!.userId));
    const removed = await own.setup.client.removeOrganizationMember({ email: tim!.email });

    expect(removed.response?.code).toBe(EnumStatusCode.OK);
    expect(await membersOf(...ids)).toEqual({
      [alice.organizationId]: sorted(alice, bob!),
      [jim!.organizationId]: sorted(jim!),
    });
  });

  test('An organization without an active member comes back with an empty list', async () => {
    const { adminJimCompanyB: jim } = own.setup.users;
    const setActive = (active: boolean) =>
      own.db
        .update(schema.organizationsMembers)
        .set({ active })
        .where(eq(schema.organizationsMembers.userId, jim!.userId));
    await setActive(false);

    const members = await membersOf(jim!.organizationId);
    await setActive(true);

    expect(members).toEqual({ [jim!.organizationId]: [] });
  });

  test('Only the organizations that exist come back, with their slug and name', async () => {
    const { adminAliceCompanyA: alice } = own.setup.users;

    const answer = await own.call('POST', '/organizations', {}, { ids: [alice.organizationId, randomUUID()] });

    expect(answer.statusCode).toBe(200);
    expect(answer.json()).toEqual({
      organizations: [
        {
          id: alice.organizationId,
          slug: alice.organizationSlug,
          name: alice.organizationName,
          memberIds: expect.arrayContaining([alice.userId]),
        },
      ],
    });
  });

  test('Ids that are no ids are refused', async () => {
    const answer = await own.call('POST', '/organizations', {}, { ids: ['company-a'] });

    expect(answer.statusCode).toBe(400);
  });
});
