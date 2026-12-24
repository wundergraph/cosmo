import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { and, eq } from 'drizzle-orm';
import Fastify from 'fastify';
import { afterAll, beforeAll, describe, expect, test, vi } from 'vitest';
import { SetupTest } from '../test-util.js';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import AccessTokenAuthenticator from '../../src/core/services/AccessTokenAuthenticator.js';
import ApiKeyAuthenticator from '../../src/core/services/ApiKeyAuthenticator.js';
import { Authentication } from '../../src/core/services/Authentication.js';
import GraphApiTokenAuthenticator from '../../src/core/services/GraphApiTokenAuthenticator.js';
import type { HubAccess } from '../../src/core/services/HubAccess.js';
import { HubGrantAuthenticator } from '../../src/core/services/HubGrantAuthenticator.js';
import WebSessionAuthenticator from '../../src/core/services/WebSessionAuthenticator.js';
import AuthUtils from '../../src/core/auth-utils.js';
import { StaffAccess } from '../../src/core/services/StaffAccess.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { OrganizationGroupRepository } from '../../src/core/repositories/OrganizationGroupRepository.js';
import { OidcRepository } from '../../src/core/repositories/OidcRepository.js';
import { NamespaceLoginMethodRepository } from '../../src/core/repositories/NamespaceLoginMethodRepository.js';
import { OrganizationLoginMethodRepository } from '../../src/core/repositories/OrganizationLoginMethodRepository.js';
import { OrganizationInvitationRepository } from '../../src/core/repositories/OrganizationInvitationRepository.js';
import AuthController, { AuthControllerOptions } from '../../src/core/controllers/auth.js';
import { UserInfoEndpointResponse } from '../../src/types/index.js';
import * as schema from '../../src/db/schema.js';

type Setup = Awaited<ReturnType<typeof SetupTest>>;
type TestUserData = Setup['users']['adminAliceCompanyA'];

/**
 * Creates the staff access group in company A and adds the given members of company A to it. The group ID is chosen
 * up front because staff access is configured when the authenticator is built.
 */
async function createStaffAccessGroup(setup: Setup, members: TestUserData[]) {
  const groupId = randomUUID();
  const companyAOrganizationId = setup.users.adminAliceCompanyA.organizationId;
  const orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);
  const orgMembers = await orgRepo.getMembers({ organizationID: companyAOrganizationId });

  await setup.server.db.insert(schema.organizationGroups).values({
    id: groupId,
    organizationId: companyAOrganizationId,
    name: 'staff-access',
    description: 'Staff access to every organization',
    builtin: false,
  });
  await setup.server.db.insert(schema.organizationGroupMembers).values(
    members.map((member) => ({
      organizationMemberId: orgMembers.find((m) => m.userID === member.userId)!.orgMemberID,
      groupId,
    })),
  );

  return groupId;
}

function authUtilsFor(setup: Setup, user: TestUserData, identityProvider: string | undefined) {
  const authUtils = new AuthUtils(setup.server.db, {
    webBaseUrl: 'https://UNUSED/',
    webErrorPath: 'UNUSED',
    ssoCookieDomain: undefined,
    jwtSecret: 'UNUSED',
    oauth: {
      clientID: 'UNUSED',
      openIdApiBaseUrl: 'UNUSED',
      openIdFrontendUrl: 'UNUSED',
      redirectUri: 'UNUSED',
      logoutRedirectUri: 'UNUSED',
    },
    session: { cookieName: 'UNUSED' },
    pkce: { cookieName: 'UNUSED' },
  });
  authUtils.getUserInfo = vi.fn(() =>
    Promise.resolve({
      preferred_username: user.userDisplayName,
      name: user.email,
      email_verified: true,
      sub: user.userId,
      given_name: 'Test',
      family_name: 'Test',
      email: user.email,
      groups: [],
      identity_provider: identityProvider,
    } as UserInfoEndpointResponse),
  );

  return authUtils;
}

function staffAccessFor(setup: Setup, staffAccessGroupId: string | undefined) {
  const orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);
  return new StaffAccess(
    {
      groupRepo: new OrganizationGroupRepository(setup.server.db),
      orgRepo,
      oidcRepo: new OidcRepository(setup.server.db),
      orgLoginMethodRepo: new OrganizationLoginMethodRepository(setup.server.db),
    },
    staffAccessGroupId,
  );
}

/**
 * A real access-token authenticator for one user. Their Keycloak userinfo reports a password login unless an
 * identity provider is given.
 */
function authenticatorFor(
  setup: Setup,
  user: TestUserData,
  staffAccessGroupId: string | undefined,
  identityProvider?: string,
) {
  const authUtils = authUtilsFor(setup, user, identityProvider);
  const orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);
  const oidcRepo = new OidcRepository(setup.server.db);
  const orgLoginMethodRepo = new OrganizationLoginMethodRepository(setup.server.db);

  return new AccessTokenAuthenticator(
    orgRepo,
    authUtils,
    oidcRepo,
    new NamespaceLoginMethodRepository(setup.server.db),
    orgLoginMethodRepo,
    staffAccessFor(setup, staffAccessGroupId),
  );
}

function requestAuthenticatorFor(setup: Setup, user: TestUserData, staffAccessGroupId: string) {
  const sessionId = randomUUID();
  const webAuth = {
    authenticate: (headers: Headers) =>
      Promise.resolve({
        auth: 'cookie' as const,
        userId: user.userId,
        organizationSlug: headers.get('cosmo-org-slug')!,
        userDisplayName: user.email,
        sessionId,
        idpAlias: null,
      }),
  } as WebSessionAuthenticator;
  return new Authentication(
    webAuth,
    {} as ApiKeyAuthenticator,
    authenticatorFor(setup, user, staffAccessGroupId),
    {} as GraphApiTokenAuthenticator,
    new OrganizationRepository(setup.server.log, setup.server.db),
    new OidcRepository(setup.server.db),
    new NamespaceLoginMethodRepository(setup.server.db),
    new OrganizationLoginMethodRepository(setup.server.db),
    staffAccessFor(setup, staffAccessGroupId),
    new HubGrantAuthenticator(setup.server.db, {} as HubAccess, undefined),
    setup.server.log,
  );
}

const interactiveLogins = [
  ['a browser session', { cookie: 'session=test' }],
  ['a CLI access token', { authorization: 'Bearer token' }],
] as const;

/**
 * The `/session` route as Studio calls it. The user signed in with a password unless an identity provider is given.
 */
async function getSession(setup: Setup, user: TestUserData, staffAccessGroupId: string, identityProvider?: string) {
  const authUtils = authUtilsFor(setup, user, identityProvider);
  authUtils.renewSession = vi.fn(() =>
    Promise.resolve({
      userId: user.userId,
      accessToken: 'token',
      idpAlias: identityProvider ?? null,
      expiresAt: new Date(),
    } as Awaited<ReturnType<AuthUtils['renewSession']>>),
  );

  const server = Fastify();
  await server.register(AuthController, {
    db: setup.server.db,
    organizationRepository: new OrganizationRepository(setup.server.log, setup.server.db),
    orgInvitationRepository: new OrganizationInvitationRepository(setup.server.log, setup.server.db),
    authUtils,
    staffAccess: staffAccessFor(setup, staffAccessGroupId),
  } as AuthControllerOptions);

  try {
    const response = await server.inject({ method: 'GET', url: '/session' });
    return response.json<{ organizations: { slug: string; loginMethodAllowed: boolean }[] }>();
  } finally {
    await server.close();
  }
}

function allowOnlyGoogleLogin(setup: Setup, organizationId: string) {
  return new OrganizationLoginMethodRepository(setup.server.db).setAllowedLoginMethods({
    organizationId,
    allowPasswordLogin: false,
    allowGoogleLogin: true,
    allowGithubLogin: false,
    allowedSsoProviderIds: [],
  });
}

/**
 * Gives a company A developer in the staff access group an admin membership in company B.
 */
async function setupWithCompanyBAdminMembership(dbname: string) {
  const setup = await SetupTest({ dbname, enableMultiUsers: true });
  const joe = setup.users.devJoeCompanyA!;
  const companyBOrganizationId = setup.users.adminJimCompanyB!.organizationId;
  const staffAccessGroupId = await createStaffAccessGroup(setup, [joe]);

  const orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);
  const membership = await orgRepo.addOrganizationMember({
    userID: joe.userId,
    organizationID: companyBOrganizationId,
  });
  const adminGroup = await new OrganizationGroupRepository(setup.server.db).byName({
    organizationId: companyBOrganizationId,
    name: 'admin',
  });
  await orgRepo.updateMemberGroups({ orgMemberID: membership.id, groups: [adminGroup!.groupId] });

  return { setup, staffAccessGroupId, authenticator: authenticatorFor(setup, joe, staffAccessGroupId) };
}

describe('Staff access, with company A as the WunderGraph organization, which owns the staff access group, and company B as a customer organization', () => {
  let dbname = '';

  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  describe('When the staff access group in company A has an admin and a developer, and company B only allows Google login', () => {
    let setup: Setup;
    let staffAccessGroupId: string;
    let companyBSlug: string;
    let companyASsoProviderId: string;

    beforeAll(async () => {
      setup = await SetupTest({ dbname, enableMultiUsers: true });
      const provider = await new OidcRepository(setup.server.db).addOidcProvider({
        name: 'Company A SSO',
        organizationId: setup.users.adminAliceCompanyA.organizationId,
        endpoint: 'UNUSED',
        alias: 'company-a-sso',
      });
      companyASsoProviderId = provider.id;
      await new OidcRepository(setup.server.db).addOidcProvider({
        name: 'Company B SSO',
        organizationId: setup.users.adminJimCompanyB!.organizationId,
        endpoint: 'UNUSED',
        alias: 'company-b-sso',
      });
      staffAccessGroupId = await createStaffAccessGroup(setup, [
        setup.users.adminAliceCompanyA,
        setup.users.devJoeCompanyA!,
      ]);
      companyBSlug = setup.users.adminJimCompanyB!.organizationSlug;
      await allowOnlyGoogleLogin(setup, setup.users.adminJimCompanyB!.organizationId);
    });

    afterAll(async () => {
      await setup.server.close();
    });

    test('A company A admin in the staff access group signed in with a password is an admin of company B', async () => {
      const authenticator = authenticatorFor(setup, setup.users.adminAliceCompanyA, staffAccessGroupId);

      const authContext = await authenticator.authenticate('token', companyBSlug);

      expect(authContext.rbac.isOrganizationAdmin).toBe(true);
    });

    test("A company A admin in the staff access group signed in through company A's SSO provider is reported in company B as signed in through it", async () => {
      const authenticator = authenticatorFor(
        setup,
        setup.users.adminAliceCompanyA,
        staffAccessGroupId,
        'company-a-sso',
      );

      const authContext = await authenticator.authenticate('token', companyBSlug);

      expect(authContext.loginMethod).toEqual({
        type: 'sso',
        ssoProviderId: companyASsoProviderId,
        alias: 'company-a-sso',
      });
    });

    test('A company A admin in the staff access group has staff access in company B', async () => {
      const authenticator = authenticatorFor(setup, setup.users.adminAliceCompanyA, staffAccessGroupId);

      const authContext = await authenticator.authenticate('token', companyBSlug);

      expect(authContext.hasStaffAccess).toBe(true);
    });

    test("A company A admin in the staff access group signed in through company B's SSO provider does not have staff access", async () => {
      const staffMembership = await staffAccessFor(setup, staffAccessGroupId).staffMembership({
        auth: 'access_token',
        userId: setup.users.adminAliceCompanyA.userId,
        idpAlias: 'company-b-sso',
      });

      expect(staffMembership).toBeUndefined();
    });

    test('A company A admin in the staff access group is acting as staff in company B', async () => {
      const authenticator = authenticatorFor(setup, setup.users.adminAliceCompanyA, staffAccessGroupId);

      const authContext = await authenticator.authenticate('token', companyBSlug);

      expect(authContext.isActingAsStaff).toBe(true);
    });

    test('A company A admin in the staff access group is not acting as staff in company A', async () => {
      const authenticator = authenticatorFor(setup, setup.users.adminAliceCompanyA, staffAccessGroupId);

      const authContext = await authenticator.authenticate('token', setup.users.adminAliceCompanyA.organizationSlug);

      expect(authContext.isActingAsStaff).toBe(false);
    });

    test('A company A developer in the staff access group is a developer of company B', async () => {
      const authenticator = authenticatorFor(setup, setup.users.devJoeCompanyA!, staffAccessGroupId);

      const authContext = await authenticator.authenticate('token', companyBSlug);

      expect(authContext.rbac.isOrganizationAdminOrDeveloper).toBe(true);
    });

    test('A company A developer in the staff access group is not an admin of company B', async () => {
      const authenticator = authenticatorFor(setup, setup.users.devJoeCompanyA!, staffAccessGroupId);

      const authContext = await authenticator.authenticate('token', companyBSlug);

      expect(authContext.rbac.isOrganizationAdmin).toBe(false);
    });

    test('A company A admin outside the staff access group cannot authenticate to company B', async () => {
      const authenticator = authenticatorFor(setup, setup.users.adminBobCompanyA!, staffAccessGroupId);

      await expect(authenticator.authenticate('token', companyBSlug)).rejects.toThrow(
        'User is not a member of the organization',
      );
    });

    test("A company A admin signed in through company B's SSO provider cannot authenticate to company A", async () => {
      const authenticator = authenticatorFor(setup, setup.users.adminBobCompanyA!, staffAccessGroupId, 'company-b-sso');

      await expect(
        authenticator.authenticate('token', setup.users.adminAliceCompanyA.organizationSlug),
      ).rejects.toThrow('Your login method is not permitted for this organization');
    });

    test("Studio is told that a company A admin signed in through company B's SSO provider may not use company A", async () => {
      const session = await getSession(setup, setup.users.adminBobCompanyA!, staffAccessGroupId, 'company-b-sso');

      expect(
        session.organizations.find((o) => o.slug === setup.users.adminAliceCompanyA.organizationSlug)
          ?.loginMethodAllowed,
      ).toBe(false);
    });

    test('Staff access is looked up once when the same staff member signs in twice in a row', async (testContext) => {
      const activeMembership = vi.spyOn(OrganizationGroupRepository.prototype, 'activeMembership');
      testContext.onTestFinished(() => activeMembership.mockRestore());
      const staffAccess = staffAccessFor(setup, staffAccessGroupId);
      const actor = {
        auth: 'access_token' as const,
        userId: setup.users.adminAliceCompanyA.userId,
        idpAlias: undefined,
      };

      await staffAccess.staffMembership(actor);
      await staffAccess.staffMembership(actor);

      expect(activeMembership).toHaveBeenCalledTimes(1);
    });

    test('Authenticating a company A admin in the staff access group to company A reads their company A groups once', async (testContext) => {
      const getOrganizationMemberGroups = vi.spyOn(OrganizationRepository.prototype, 'getOrganizationMemberGroups');
      testContext.onTestFinished(() => getOrganizationMemberGroups.mockRestore());
      const authenticator = authenticatorFor(setup, setup.users.adminAliceCompanyA, staffAccessGroupId);

      await authenticator.authenticate('token', setup.users.adminAliceCompanyA.organizationSlug);

      expect(getOrganizationMemberGroups).toHaveBeenCalledTimes(1);
    });

    test('A company B admin does not have staff access', async () => {
      const staffMembership = await staffAccessFor(setup, staffAccessGroupId).staffMembership({
        auth: 'access_token',
        userId: setup.users.adminJimCompanyB!.userId,
        idpAlias: undefined,
      });

      expect(staffMembership).toBeUndefined();
    });
  });

  describe('When a company A developer in the staff access group also has a company B admin membership', () => {
    test('Their company B admin membership determines their role in company B', async (testContext) => {
      const { setup, authenticator } = await setupWithCompanyBAdminMembership(dbname);
      testContext.onTestFinished(() => setup.server.close());

      const authContext = await authenticator.authenticate('token', setup.users.adminJimCompanyB!.organizationSlug);

      expect(authContext.rbac.isOrganizationAdmin).toBe(true);
    });

    test('They have staff access and act as a company B member in company B', async (testContext) => {
      const { setup, authenticator } = await setupWithCompanyBAdminMembership(dbname);
      testContext.onTestFinished(() => setup.server.close());

      const authContext = await authenticator.authenticate('token', setup.users.adminJimCompanyB!.organizationSlug);

      expect(authContext.hasStaffAccess).toBe(true);
      expect(authContext.isActingAsStaff).toBe(false);
    });

    test("When they sign in through company B's SSO provider, they are reported in company B as signed in through it", async (testContext) => {
      const { setup, staffAccessGroupId } = await setupWithCompanyBAdminMembership(dbname);
      testContext.onTestFinished(() => setup.server.close());
      const provider = await new OidcRepository(setup.server.db).addOidcProvider({
        name: 'Company B SSO',
        organizationId: setup.users.adminJimCompanyB!.organizationId,
        endpoint: 'UNUSED',
        alias: 'company-b-member-sso',
      });
      const authenticator = authenticatorFor(
        setup,
        setup.users.devJoeCompanyA!,
        staffAccessGroupId,
        'company-b-member-sso',
      );

      const authContext = await authenticator.authenticate('token', setup.users.adminJimCompanyB!.organizationSlug);

      expect(authContext.loginMethod).toEqual({
        type: 'sso',
        ssoProviderId: provider.id,
        alias: 'company-b-member-sso',
      });
    });

    test.for(interactiveLogins)(
      'Company B rejects their password login through %s when it only allows Google login',
      async ([, loginHeaders], testContext) => {
        const { setup, staffAccessGroupId } = await setupWithCompanyBAdminMembership(dbname);
        testContext.onTestFinished(() => setup.server.close());
        const companyB = setup.users.adminJimCompanyB!;
        await allowOnlyGoogleLogin(setup, companyB.organizationId);
        const authenticator = requestAuthenticatorFor(setup, setup.users.devJoeCompanyA!, staffAccessGroupId);

        await expect(
          authenticator.authenticate(new Headers({ ...loginHeaders, 'cosmo-org-slug': companyB.organizationSlug })),
        ).rejects.toThrow('Your login method is not permitted for this organization');
      },
    );

    test('Company B namespace login rules restrict their company B admin membership', async (testContext) => {
      const { setup, authenticator } = await setupWithCompanyBAdminMembership(dbname);
      testContext.onTestFinished(() => setup.server.close());
      const companyB = setup.users.adminJimCompanyB!;
      const [namespace] = await setup.server.db
        .select({ id: schema.namespaces.id })
        .from(schema.namespaces)
        .where(eq(schema.namespaces.organizationId, companyB.organizationId));
      await setup.server.db.insert(schema.namespaceLoginMethods).values({
        namespaceId: namespace.id,
        isGoogleLogin: true,
      });

      const authContext = await authenticator.authenticate('token', companyB.organizationSlug);

      expect(authContext.rbac.idpNamespaceAccess).toEqual({ kind: 'none' });
      expect(authContext.rbac.canCreateFederatedGraph(namespace)).toBe(false);
    });

    test('Studio marks company B unavailable to them when company B only allows Google login and they signed in with a password', async (testContext) => {
      const { setup, staffAccessGroupId } = await setupWithCompanyBAdminMembership(dbname);
      testContext.onTestFinished(() => setup.server.close());
      const companyB = setup.users.adminJimCompanyB!;
      await allowOnlyGoogleLogin(setup, companyB.organizationId);

      const session = await getSession(setup, setup.users.devJoeCompanyA!, staffAccessGroupId);

      expect(session.organizations.find((o) => o.slug === companyB.organizationSlug)?.loginMethodAllowed).toBe(false);
    });
  });

  test.for(interactiveLogins)(
    'A staff admin using %s can create a graph and accept feature terms in an organization they create, while both actions are denied in company B without a membership',
    async ([, loginHeaders], testContext) => {
      const setup = await SetupTest({ dbname, enableMultiUsers: true });
      testContext.onTestFinished(() => setup.server.close());
      const alice = setup.users.adminAliceCompanyA;
      const staffAccessGroupId = await createStaffAccessGroup(setup, [alice]);
      const authenticator = requestAuthenticatorFor(setup, alice, staffAccessGroupId);
      const authenticate = vi.spyOn(setup.authenticator, 'authenticate');
      testContext.onTestFinished(() => authenticate.mockRestore());
      authenticate.mockImplementation((headers) => authenticator.authenticate(headers));

      const supportRequest = {
        headers: { ...loginHeaders, 'cosmo-org-slug': setup.users.adminJimCompanyB!.organizationSlug },
      };
      const slug = genID('stafforg');
      const created = await setup.client.createOrganization({ name: slug, slug }, supportRequest);
      expect(created.response?.code).toBe(EnumStatusCode.OK);

      const memberRequest = { headers: { ...loginHeaders, 'cosmo-org-slug': created.organization!.slug } };
      const graph = { name: 'staff-graph', namespace: 'default', routingUrl: 'https://router.example.com' };
      const graphCreated = await setup.client.createFederatedGraph(graph, memberRequest);
      const termsAccepted = await setup.client.acceptFeatureTerms({}, memberRequest);
      expect(graphCreated.response?.code).toBe(EnumStatusCode.OK);
      expect(termsAccepted.response?.code).toBe(EnumStatusCode.OK);

      const [auditEntry] = await setup.server.db
        .select({ actorType: schema.auditLogs.actorType, actorId: schema.auditLogs.actorId })
        .from(schema.auditLogs)
        .where(
          and(
            eq(schema.auditLogs.organizationId, created.organization!.id),
            eq(schema.auditLogs.auditAction, 'federated_graph.created'),
          ),
        );
      expect(auditEntry).toEqual({ actorType: 'user', actorId: alice.userId });

      const graphDenied = await setup.client.createFederatedGraph(graph, supportRequest);
      const termsDenied = await setup.client.acceptFeatureTerms({}, supportRequest);
      expect(graphDenied.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
      expect(termsDenied.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    },
  );

  test('A company A admin in the staff access group cannot authenticate to company B when company A does not allow password login', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    const staffAccessGroupId = await createStaffAccessGroup(setup, [setup.users.adminAliceCompanyA]);
    await allowOnlyGoogleLogin(setup, setup.users.adminAliceCompanyA.organizationId);
    const authenticator = authenticatorFor(setup, setup.users.adminAliceCompanyA, staffAccessGroupId);

    await expect(authenticator.authenticate('token', setup.users.adminJimCompanyB!.organizationSlug)).rejects.toThrow(
      'User is not a member of the organization',
    );
  });

  test('A company A admin in the staff access group cannot authenticate to company B when no staff access group is configured', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    await createStaffAccessGroup(setup, [setup.users.adminAliceCompanyA]);
    const authenticator = authenticatorFor(setup, setup.users.adminAliceCompanyA, undefined);

    await expect(authenticator.authenticate('token', setup.users.adminJimCompanyB!.organizationSlug)).rejects.toThrow(
      'User is not a member of the organization',
    );
  });

  test('An API key from company A never has staff access, even when its user is in the staff access group', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    const staffAccessGroupId = await createStaffAccessGroup(setup, [setup.users.adminAliceCompanyA]);
    const staffMembership = await staffAccessFor(setup, staffAccessGroupId).staffMembership({
      auth: 'api_key',
      userId: setup.users.adminAliceCompanyA.userId,
      idpAlias: undefined,
    });

    expect(staffMembership).toBeUndefined();
  });

  test('A company A viewer in the staff access group cannot update a company B subgraph they created', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    const tim = setup.users.viewerTimCompanyA!;
    const staffAccessGroupId = await createStaffAccessGroup(setup, [tim]);
    const authenticator = authenticatorFor(setup, tim, staffAccessGroupId);

    const authContext = await authenticator.authenticate('token', setup.users.adminJimCompanyB!.organizationSlug);

    expect(
      authContext.rbac.canUpdateSubGraph({
        targetId: randomUUID(),
        namespaceId: randomUUID(),
        creatorUserId: tim.userId,
      }),
    ).toBe(false);
  });

  test.for([
    ['company B', (setup: Setup) => setup.users.adminJimCompanyB!.organizationSlug],
    ['company A', (setup: Setup) => setup.users.adminAliceCompanyA.organizationSlug],
  ] as const)(
    'Each web request from a company A admin in the staff access group to %s checks their staff access again',
    async ([, organizationSlugOf], testContext) => {
      const setup = await SetupTest({ dbname, enableMultiUsers: true });
      testContext.onTestFinished(() => setup.server.close());
      const alice = setup.users.adminAliceCompanyA;
      const staffAccessGroupId = await createStaffAccessGroup(setup, [alice]);
      const staffAccess = staffAccessFor(setup, staffAccessGroupId);
      const staffMembership = vi.spyOn(staffAccess, 'staffMembership');
      const sessionId = randomUUID();
      const webAuth = {
        authenticate: () =>
          Promise.resolve({
            auth: 'cookie',
            userId: alice.userId,
            organizationSlug: organizationSlugOf(setup),
            userDisplayName: alice.email,
            sessionId,
            idpAlias: null,
          }),
      } as unknown as WebSessionAuthenticator;
      const authentication = new Authentication(
        webAuth,
        {} as ApiKeyAuthenticator,
        {} as AccessTokenAuthenticator,
        {} as GraphApiTokenAuthenticator,
        new OrganizationRepository(setup.server.log, setup.server.db),
        new OidcRepository(setup.server.db),
        new NamespaceLoginMethodRepository(setup.server.db),
        new OrganizationLoginMethodRepository(setup.server.db),
        staffAccess,
        new HubGrantAuthenticator(setup.server.db, {} as HubAccess, undefined),
        setup.server.log,
      );

      await authentication.authenticate(new Headers());
      await authentication.authenticate(new Headers());

      expect(staffMembership).toHaveBeenCalledTimes(2);
    },
  );
});
