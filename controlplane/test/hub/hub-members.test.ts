import { randomUUID } from 'node:crypto';
import { and, eq } from 'drizzle-orm';
import { drizzle } from 'drizzle-orm/postgres-js';
import postgres from 'postgres';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { NamespaceLoginMethodRepository } from '../../src/core/repositories/NamespaceLoginMethodRepository.js';
import { OidcRepository } from '../../src/core/repositories/OidcRepository.js';
import { OrganizationGroupRepository } from '../../src/core/repositories/OrganizationGroupRepository.js';
import { OrganizationLoginMethodRepository } from '../../src/core/repositories/OrganizationLoginMethodRepository.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { HubAccess } from '../../src/core/services/HubAccess.js';
import { StaffAccess } from '../../src/core/services/StaffAccess.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import type { OrganizationRole } from '../../src/db/models.js';
import { organizationRoleEnum } from '../../src/db/schema.js';
import * as schema from '../../src/db/schema.js';
import { createFederatedGraph, createNamespace, DEFAULT_ROUTER_URL } from '../test-util.js';
import { startHubServer, type HubServer } from './hub-server.js';

type Entry = {
  memberIds: string[];
  isOrganizationAdmin: boolean;
  role: string | null;
  graphs: { id: string; role: string }[];
  namespaces: { id: string; role: string }[];
};

type Graph = { id: string; targetId: string; namespaceId: string };

let dbname = '';
let app: HubServer;
let vault: Graph;
let shop: Graph;

const nothing = { isOrganizationAdmin: false, role: null, graphs: [], namespaces: [] };

const people = () => ({
  alice: app.setup.users.adminAliceCompanyA,
  bob: app.setup.users.adminBobCompanyA!,
  joe: app.setup.users.devJoeCompanyA!,
  smith: app.setup.users.keyManagerSmithCompanyA!,
  tim: app.setup.users.viewerTimCompanyA!,
  jim: app.setup.users.adminJimCompanyB!,
});

const organizationId = () => people().alice.organizationId;

const createGraphIn = async (namespace: string): Promise<Graph> => {
  const { client } = app.setup;
  await createNamespace(client, namespace);
  await createFederatedGraph(client, `${namespace}-graph`, namespace, ['team=a'], DEFAULT_ROUTER_URL);
  const { graph } = await client.getFederatedGraphByName({ name: `${namespace}-graph`, namespace });
  const { namespaces } = await client.getNamespaces({});
  return {
    id: graph!.id,
    targetId: graph!.targetId,
    namespaceId: namespaces.find(({ name }) => name === namespace)!.id,
  };
};

const entries = async (organization = organizationId()): Promise<Entry[]> => {
  const answer = await app.call('GET', `/members?organizationId=${organization}`);
  expect(answer.statusCode).toBe(200);
  return answer.json().rights;
};

const rightsOf = async ({ userId }: { userId: string }) => {
  const found = (await entries()).filter(({ memberIds }) => memberIds.includes(userId));
  expect(found).toHaveLength(1);
  const { memberIds: _, ...rights } = found[0];
  return rights;
};

const setRules = (person: { userId: string }, ...rules: Parameters<HubServer['setRules']>[0]['rules']) =>
  app.setRules({ userId: person.userId, organizationId: organizationId(), rules });

const changeOrganization = async (change: Partial<typeof schema.organizations.$inferInsert>) => {
  await app.db.update(schema.organizations).set(change).where(eq(schema.organizations.id, organizationId()));
};

const scopes = {
  everything: () => ({}),
  'the namespace of a graph': () => ({ namespaces: [vault.namespaceId] }),
  'one graph': () => ({ resources: [vault.targetId] }),
};

const cases = organizationRoleEnum.enumValues.flatMap((role) =>
  Object.entries(scopes).map(([scope, limits]) => ({ role, scope, limits })),
);

describe('GET /v1/hub/members', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startHubServer({ dbname });
    vault = await createGraphIn('vault');
    shop = await createGraphIn('shop');
    const { smith } = people();
    await app.db.insert(schema.users).values({ id: smith.userId, email: smith.email }).onConflictDoNothing();
    await setRules(smith, { role: 'organization-apikey-manager' });
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  describe('It says of a member what the member is told about themselves', () => {
    let cookie = '';

    beforeAll(async () => {
      ({ cookie } = await app.signIn(people().joe.email));
    });

    test.each(cases)('$role on $scope', async ({ role, limits }) => {
      const { joe } = people();
      await setRules(joe, { role, ...limits() });

      const { isOrganizationAdmin, ...own } = (await app.access({ cookie }, organizationId())).json().organization;

      expect(await rightsOf(joe)).toEqual({
        isOrganizationAdmin,
        role: own.role,
        graphs: own.graphs,
        namespaces: own.namespaces,
      });
    });
  });

  test('A member with a role in one namespace has no right in the graph of another', async () => {
    const { joe } = people();

    await setRules(joe, { role: 'namespace-admin', namespaces: [shop.namespaceId] });

    expect(await rightsOf(joe)).toEqual({
      isOrganizationAdmin: false,
      role: null,
      graphs: [{ id: shop.id, role: 'editor' }],
      namespaces: [{ id: shop.namespaceId, role: 'editor' }],
    });
  });

  test('The groups of a member count together, and the highest role wins', async () => {
    const { alice, joe } = people();
    const groupRepo = new OrganizationGroupRepository(app.db);
    const orgRepo = new OrganizationRepository(app.setup.server.log, app.db);
    const [viewer, editor] = await Promise.all(
      (
        [
          { role: 'hub-viewer', resources: [] },
          { role: 'hub-editor', resources: [vault.targetId] },
        ] satisfies { role: OrganizationRole; resources: string[] }[]
      ).map(async ({ role, resources }) => {
        const group = await groupRepo.create({
          organizationId: alice.organizationId,
          name: role,
          description: '',
          kcGroupId: null,
        });
        await groupRepo.updateGroup({
          organizationId: alice.organizationId,
          groupId: group.groupId,
          rules: [{ role, namespaces: [], resources }],
        });
        return group.groupId;
      }),
    );
    const member = await orgRepo.addOrganizationMember({
      userID: joe.userId,
      organizationID: alice.organizationId,
    });

    await orgRepo.updateMemberGroups({ orgMemberID: member.id, groups: [viewer, editor] });

    expect(await rightsOf(joe)).toEqual({
      isOrganizationAdmin: false,
      role: 'viewer',
      graphs: [{ id: vault.id, role: 'editor' }],
      namespaces: [],
    });
  });

  test('A rule that has lost its only graph gives nothing', async () => {
    const { joe } = people();
    const gone = await createGraphIn('gone');
    await setRules(joe, { role: 'hub-admin', resources: [gone.targetId] });

    await app.setup.client.deleteFederatedGraph({ name: 'gone-graph', namespace: 'gone' });

    expect(await rightsOf(joe)).toEqual(nothing);
  });

  test('Every active member is in exactly one entry, also one without a role, and nobody else is', async (testContext) => {
    const { alice, bob, joe, smith, tim, jim } = people();
    await setRules(joe, { role: 'subgraph-admin' });
    const setActive = async (active: boolean) => {
      await app.db
        .update(schema.organizationsMembers)
        .set({ active })
        .where(
          and(
            eq(schema.organizationsMembers.userId, tim.userId),
            eq(schema.organizationsMembers.organizationId, tim.organizationId),
          ),
        );
    };
    await setActive(false);
    testContext.onTestFinished(() => setActive(true));

    const listed = (await entries()).flatMap(({ memberIds }) => memberIds).sort();

    expect(listed).toEqual([alice, bob, joe, smith].map(({ userId }) => userId).sort());
    expect(listed).not.toContain(jim.userId);
    const { organizations } = (await app.call('POST', '/organizations', {}, { ids: [organizationId()] })).json();
    expect(organizations[0].memberIds.sort()).toEqual(listed);
    expect(await rightsOf(joe)).toEqual(nothing);
  });

  test('Members with the same rights share an entry, though their groups are different', async () => {
    const { alice, bob, joe, smith, tim } = people();
    await setRules(joe, { role: 'hub-viewer' });

    const rights = await entries();

    expect(rights).toHaveLength(3);
    expect(rights.map(({ memberIds }) => memberIds.sort())).toEqual(
      expect.arrayContaining([[alice.userId, bob.userId].sort(), [joe.userId, tim.userId].sort(), [smith.userId]]),
    );
  });

  test('A namespace and an organization that ask for another way of signing in take nothing from the answer', async (testContext) => {
    const { alice } = people();
    const before = await rightsOf(alice);
    const google = { allowPasswordLogin: false, allowGoogleLogin: true, allowGithubLogin: false };
    const ofNamespaces = new NamespaceLoginMethodRepository(app.db);
    const ofOrganization = new OrganizationLoginMethodRepository(app.db);
    await ofOrganization.setAllowedLoginMethods({
      organizationId: alice.organizationId,
      allowedSsoProviderIds: [],
      ...google,
    });
    await ofNamespaces.setMappings({
      organizationId: alice.organizationId,
      mappings: [{ namespaceId: vault.namespaceId, ssoProviderIds: [], ...google }],
    });
    testContext.onTestFinished(async () => {
      await ofNamespaces.setMappings({ organizationId: alice.organizationId, mappings: [] });
      await ofOrganization.setAllowedLoginMethods({
        organizationId: alice.organizationId,
        allowedSsoProviderIds: [],
        allowPasswordLogin: false,
        allowGoogleLogin: false,
        allowGithubLogin: false,
      });
    });

    expect(await rightsOf(alice)).toEqual(before);
    expect(before).toEqual({ isOrganizationAdmin: true, role: 'admin', graphs: [], namespaces: [] });
  });

  test('In a deactivated organization everybody is listed without a right', async (testContext) => {
    const everybody = (await entries()).flatMap(({ memberIds }) => memberIds).sort();
    await changeOrganization({ isDeactivated: true });
    testContext.onTestFinished(() => changeOrganization({ isDeactivated: false }));

    const rights = await entries();

    expect(rights).toEqual([{ memberIds: expect.any(Array), ...nothing }]);
    expect(rights[0].memberIds.sort()).toEqual(everybody);
  });

  test('In an organization that is queued for deletion only its admins keep their rights', async (testContext) => {
    const { alice, bob, joe, smith, tim } = people();
    await setRules(joe, { role: 'hub-admin' });
    await changeOrganization({ queuedForDeletionAt: new Date() });
    testContext.onTestFinished(() => changeOrganization({ queuedForDeletionAt: null }));

    const rights = (await entries()).map((entry) => ({ ...entry, memberIds: entry.memberIds.sort() }));

    expect(rights).toHaveLength(2);
    expect(rights).toEqual(
      expect.arrayContaining([
        {
          memberIds: [alice.userId, bob.userId].sort(),
          isOrganizationAdmin: true,
          role: 'admin',
          graphs: [],
          namespaces: [],
        },
        { memberIds: [joe.userId, smith.userId, tim.userId].sort(), ...nothing },
      ]),
    );
  });

  test('An organization that does not exist is answered with 404', async () => {
    const answer = await app.call('GET', `/members?organizationId=${randomUUID()}`);

    expect(answer.statusCode).toBe(404);
    expect(answer.json()).toEqual({ error: 'not_found' });
  });

  test.each(['/members', '/members?organizationId=company-a'])('%s is a mistake of the caller', async (url) => {
    expect((await app.call('GET', url)).statusCode).toBe(400);
  });

  test('Fifty more members with the same groups cost no more queries', async () => {
    const queries: string[] = [];
    const connection = postgres(`postgresql://postgres:changeme@localhost:5432/${dbname}`, { max: 1 });
    const db = drizzle(connection, { schema, logger: { logQuery: (query) => queries.push(query) } });
    const orgRepo = new OrganizationRepository(app.setup.server.log, db);
    const oidcRepo = new OidcRepository(db);
    const orgLoginMethodRepo = new OrganizationLoginMethodRepository(db);
    const hubAccess = new HubAccess(db, {
      orgRepo,
      oidcRepo,
      orgLoginMethodRepo,
      namespaceLoginMethodRepo: new NamespaceLoginMethodRepository(db),
      staffAccess: new StaffAccess(
        { groupRepo: new OrganizationGroupRepository(db), orgRepo, oidcRepo, orgLoginMethodRepo },
        undefined,
      ),
    });
    const measure = async () => {
      queries.length = 0;
      const rights = await hubAccess.rightsOfMembers(organizationId());
      return { queries: queries.length, members: rights!.flatMap(({ memberIds }) => memberIds).length };
    };
    const before = await measure();
    const [{ groupId }] = await app.db
      .select({ groupId: schema.organizationGroupMembers.groupId })
      .from(schema.organizationGroupMembers)
      .innerJoin(
        schema.organizationsMembers,
        eq(schema.organizationsMembers.id, schema.organizationGroupMembers.organizationMemberId),
      )
      .where(eq(schema.organizationsMembers.userId, people().tim.userId));
    const users = Array.from({ length: 50 }, () => ({ id: randomUUID(), email: `${randomUUID()}@example.com` }));
    await app.db.insert(schema.users).values(users);
    const members = await app.db
      .insert(schema.organizationsMembers)
      .values(users.map(({ id }) => ({ userId: id, organizationId: organizationId() })))
      .returning();
    await app.db
      .insert(schema.organizationGroupMembers)
      .values(members.map(({ id }) => ({ organizationMemberId: id, groupId })));

    expect(await measure()).toEqual({ queries: before.queries, members: before.members + 50 });
    await connection.end();
  });
});
