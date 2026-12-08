import { randomUUID } from 'node:crypto';
import type { ServiceImpl } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { ExpiresAt, type PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { and, eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test, type TestContext, vi } from 'vitest';
import { createNamespace, SetupTest } from '../test-util.js';
import { afterAllSetup, beforeAllSetup, genID, TestUser } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import Mailer from '../../src/core/services/Mailer.js';
import { OidcRepository } from '../../src/core/repositories/OidcRepository.js';
import { OrganizationGroupRepository } from '../../src/core/repositories/OrganizationGroupRepository.js';
import { isAllowedWhileActingAsStaff } from '../../src/core/services/StaffAccess.js';
import { LoginMethod } from '../../src/types/index.js';

type Setup = Awaited<ReturnType<typeof SetupTest>>;

/**
 * Alice is an admin of company A only. This acts as her with the auth context staff access gives her in the
 * organization of the given user. In company B she has no member record.
 */
function actAsStaffAdminIn(
  setup: Setup,
  organization: Setup['users']['adminAliceCompanyA'],
  loginMethod?: LoginMethod,
) {
  const alice = setup.users.adminAliceCompanyA;
  setup.authenticator.changeUserWithSuppliedContext({
    ...alice,
    organizationId: organization.organizationId,
    organizationSlug: organization.organizationSlug,
    organizationName: organization.organizationName,
    auth: 'access_token',
    hasStaffAccess: true,
    isActingAsStaff: organization.organizationId !== alice.organizationId,
    loginMethod,
  });
}

type PlatformMethod = keyof ServiceImpl<typeof PlatformService>;

/**
 * Changes staff acting as staff may not make, because they are not on the staff allow list. Each would leave behind
 * members, credentials, sign-in configuration or event deliveries that outlive staff access, or would act on the
 * customer's behalf where they can see it.
 */
const changesStaffMayNotMake: [string, PlatformMethod][] = [
  ['invite a user', 'inviteUser'],
  ['invite users', 'inviteUsers'],
  ["change a member's groups", 'updateOrgMemberGroup'],
  ['create a graph token', 'createFederatedGraphToken'],
  ['generate a router token', 'generateRouterToken'],
  ['change the group of an API key', 'updateAPIKey'],
  ['migrate a graph from Apollo', 'migrateFromApollo'],
  ['create an integration', 'createIntegration'],
  ["change an integration's endpoint", 'updateIntegrationConfig'],
  ['create a webhook', 'createOrganizationWebhookConfig'],
  ['change a webhook', 'updateOrganizationWebhookConfig'],
  ['delete a group and move its members to another group', 'deleteOrganizationGroup'],
  ['add an OIDC provider', 'createOIDCProvider'],
  ['change the group mappers of an OIDC provider', 'updateIDPMappers'],
  ['change the rules of a group', 'updateOrganizationGroup'],
  ['stream the audit log', 'upsertAuditLogStreamConfig'],
  ['send subgraph checks to an endpoint', 'configureSubgraphCheckExtensions'],
  // Deleting the provider also deletes the login rules that require it, which opens the organization to every method.
  ['delete the OIDC provider', 'deleteOIDCProvider'],
  // A check can post a commit status to the customer's pull request and call their check extension.
  ['check a subgraph schema', 'checkSubgraphSchema'],
  ["send a delivery to the customer's webhook endpoint", 'redeliverWebhook'],
];

/**
 * Changes staff acting as staff may make for support: removing access during an incident, or reproducing a customer's
 * problem.
 */
const changesStaffMayMakeForSupport: [string, PlatformMethod][] = [
  ['delete an API key', 'deleteAPIKey'],
  ['delete a router token', 'deleteRouterToken'],
  ['remove a member', 'removeOrganizationMember'],
  ['remove an invitation', 'removeInvitation'],
  ['delete a webhook', 'deleteOrganizationWebhookConfig'],
  ['delete an integration', 'deleteIntegration'],
  ['delete the audit log stream', 'deleteAuditLogStreamConfig'],
  ['check a federated graph', 'checkFederatedGraph'],
  ['test the audit log stream', 'testAuditLogStreamConfig'],
  ["change which login methods reach the organization's namespaces", 'updateNamespaceLoginMethods'],
];

/**
 * Changes to a staff member's own account, which don't touch the organization they have open.
 */
const changesToOwnAccount: [string, PlatformMethod][] = [
  ['create an organization', 'createOrganization'],
  ['accept or decline an invitation', 'acceptOrDeclineInvitation'],
  ['delete their own user', 'deleteUser'],
  ['finish signing up', 'initializeCosmoUser'],
];

/**
 * Reads whose names don't start with get, list or is. The proto marks them as having no side effects.
 */
const readsNamedOtherwise: [string, PlatformMethod][] = [
  ['check the traffic of a persisted operation', 'checkPersistedOperationTraffic'],
  ['preview deleting a client', 'previewDeleteClient'],
  ['verify that an API key can access a graph', 'verifyAPIKeyGraphAccess'],
];

/**
 * Creates an organization as a staff admin while they have company B open, and returns the new organization's audit
 * entries.
 */
async function createOrganizationFromCompanyB(dbname: string, testContext: TestContext) {
  const setup = await SetupTest({ dbname, enableMultiUsers: true });
  testContext.onTestFinished(() => setup.server.close());
  actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);
  const slug = genID('stafforg');
  const response = await setup.client.createOrganization({ name: slug, slug });
  const auditEntries = await setup.server.db
    .select({
      auditAction: schema.auditLogs.auditAction,
      organizationId: schema.auditLogs.organizationId,
      actorType: schema.auditLogs.actorType,
    })
    .from(schema.auditLogs)
    .where(eq(schema.auditLogs.organizationSlug, response.organization!.slug))
    .orderBy(schema.auditLogs.auditAction);
  return { organizationId: response.organization!.id, auditEntries };
}

const restrictToGoogleLogin = {
  allowedSsoProviderIds: [],
  allowPasswordLogin: false,
  allowGoogleLogin: true,
  allowGithubLogin: false,
  confirmNamespaceChanges: false,
};

describe('Staff member actions, with company A as the WunderGraph organization, which owns the staff access group, and company B as a customer organization', () => {
  let dbname = '';

  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  test('A staff admin can list the namespaces of company B', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);

    const response = await setup.client.getNamespaces({});

    expect(response.response?.code).toBe(EnumStatusCode.OK);
  });

  test.for(changesStaffMayNotMake)('Staff acting as staff cannot %s', ([, method]) => {
    expect(isAllowedWhileActingAsStaff(method)).toBe(false);
  });

  test.for(changesStaffMayMakeForSupport)('Staff acting as staff can %s', ([, method]) => {
    expect(isAllowedWhileActingAsStaff(method)).toBe(true);
  });

  test.for(changesToOwnAccount)('Staff acting as staff can %s', ([, method]) => {
    expect(isAllowedWhileActingAsStaff(method)).toBe(true);
  });

  test.for(readsNamedOtherwise)('Staff acting as staff can %s', ([, method]) => {
    expect(isAllowedWhileActingAsStaff(method)).toBe(true);
  });

  test('A staff admin is refused when they invite a user to company B', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);

    const response = await setup.client.inviteUser({ email: 'staff@example.com', groups: [] });

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A staff admin is not refused when they delete a company B API key', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);

    const response = await setup.client.deleteAPIKey({ name: 'key' });

    expect(response.response?.code).not.toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  describe('When a staff admin creates an organization while they have company B open', () => {
    test("The organization and namespace creation are recorded in the new organization's audit log", async (testContext) => {
      const { organizationId, auditEntries } = await createOrganizationFromCompanyB(dbname, testContext);

      expect(auditEntries.map(({ auditAction, organizationId }) => ({ auditAction, organizationId }))).toEqual([
        { auditAction: 'namespace.created', organizationId },
        { auditAction: 'organization.created', organizationId },
      ]);
    });

    test('The organization and namespace creation record them as a user, because they are its member', async (testContext) => {
      const { auditEntries } = await createOrganizationFromCompanyB(dbname, testContext);

      expect(auditEntries.map(({ auditAction, actorType }) => ({ auditAction, actorType }))).toEqual([
        { auditAction: 'namespace.created', actorType: 'user' },
        { auditAction: 'organization.created', actorType: 'user' },
      ]);
    });
  });

  test('A staff admin who is not a member of company B can rename company B', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);

    const response = await setup.client.updateOrganizationDetails({
      organizationName: 'Renamed by staff',
      organizationSlug: setup.users.adminJimCompanyB!.organizationSlug,
      userID: '',
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
  });

  test("A staff admin's rename of company B is recorded in company B's audit log with the staff actor type", async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);
    await setup.client.updateOrganizationDetails({
      organizationName: 'Renamed by staff',
      organizationSlug: setup.users.adminJimCompanyB!.organizationSlug,
      userID: '',
    });

    const [entry] = await setup.server.db
      .select({ actorType: schema.auditLogs.actorType })
      .from(schema.auditLogs)
      .where(
        and(
          eq(schema.auditLogs.organizationId, setup.users.adminJimCompanyB!.organizationId),
          eq(schema.auditLogs.auditAction, 'organization_details.updated'),
        ),
      );

    expect(entry.actorType).toBe('staff');
  });

  test('A staff admin who belongs only to company A can queue company B for deletion', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);
    // Queueing a deletion emails the organization's admins, and the test environment has no mail server.
    const sendEmail = vi.spyOn(Mailer.prototype, 'sendOrganizationDeletionQueuedEmail').mockResolvedValue();
    testContext.onTestFinished(() => sendEmail.mockRestore());

    const response = await setup.client.deleteOrganization({ userID: '' });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
  });

  test('A staff admin who is not a member of company B can delete a namespace in company B', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    setup.authenticator.changeUser(TestUser.adminJimCompanyB);
    const namespace = await createNamespace(setup.client, genID('staff_ns'));
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);

    const response = await setup.client.deleteNamespace({ name: namespace });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
  });

  test('A staff admin who is not a member of company B cannot create an API key in company B', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    const companyB = setup.users.adminJimCompanyB!;
    const viewerGroup = await new OrganizationGroupRepository(setup.server.db).byName({
      organizationId: companyB.organizationId,
      name: 'viewer',
    });
    actAsStaffAdminIn(setup, companyB);

    const response = await setup.client.createAPIKey({
      name: 'staff-key',
      expires: ExpiresAt.NEVER,
      userID: '',
      groupId: viewerGroup!.groupId,
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A staff admin can create an API key in company A', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    const alice = setup.users.adminAliceCompanyA;
    const viewerGroup = await new OrganizationGroupRepository(setup.server.db).byName({
      organizationId: alice.organizationId,
      name: 'viewer',
    });
    actAsStaffAdminIn(setup, alice);

    const response = await setup.client.createAPIKey({
      name: 'staff-key',
      expires: ExpiresAt.NEVER,
      userID: '',
      groupId: viewerGroup!.groupId,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
  });

  test('WhoAmI in company B names the company A SSO provider a staff admin signed in through', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => setup.server.close());
    const provider = await new OidcRepository(setup.server.db).addOidcProvider({
      name: 'Company A SSO',
      organizationId: setup.users.adminAliceCompanyA.organizationId,
      endpoint: 'UNUSED',
      alias: 'company-a-sso',
    });
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!, {
      type: 'sso',
      ssoProviderId: provider.id,
      alias: 'company-a-sso',
    });

    const response = await setup.client.whoAmI({});

    expect(response.loginMethod?.ssoProviderName).toBe('Company A SSO');
  });

  test('A staff admin signed in with a password can restrict company B to Google login', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true, enabledFeatures: ['login-method-restrictions'] });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!, { type: 'password' });

    const response = await setup.client.updateOrganizationLoginMethods(restrictToGoogleLogin);

    expect(response.response?.code).toBe(EnumStatusCode.OK);
  });

  test('A staff admin signed in with a password cannot restrict company A to Google login', async (testContext) => {
    const setup = await SetupTest({ dbname, enableMultiUsers: true, enabledFeatures: ['login-method-restrictions'] });
    testContext.onTestFinished(() => setup.server.close());
    actAsStaffAdminIn(setup, setup.users.adminAliceCompanyA, { type: 'password' });

    const response = await setup.client.updateOrganizationLoginMethods(restrictToGoogleLogin);

    expect(response.response?.code).toBe(EnumStatusCode.ERR);
  });
});
