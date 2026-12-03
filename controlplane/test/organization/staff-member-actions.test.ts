import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { and, eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test, vi } from 'vitest';
import { createNamespace, SetupTest } from '../test-util.js';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import Mailer from '../../src/core/services/Mailer.js';
import { OidcRepository } from '../../src/core/repositories/OidcRepository.js';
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
    actAsStaffAdminIn(setup, setup.users.adminJimCompanyB!);
    const namespace = await createNamespace(setup.client, genID('staff_ns'));

    const response = await setup.client.deleteNamespace({ name: namespace });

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
