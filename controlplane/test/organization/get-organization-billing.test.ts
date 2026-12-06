import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { GetOrganizationBillingResponse_FeatureSource as FeatureSource } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { SetupTest } from '../test-util.js';
import { afterAllSetup, beforeAllSetup, TestUser } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { RBACEvaluator } from '../../src/core/services/RBACEvaluator.js';
import { staffGroup } from '../../src/core/services/StaffAccess.js';

type Setup = Awaited<ReturnType<typeof SetupTest>>;

const olderSubscriptionPeriodStart = new Date('2026-01-01T00:00:00.000Z');
const latestSubscriptionPeriodStart = new Date('2026-06-01T00:00:00.000Z');

describe('GetOrganizationBilling', () => {
  let dbname = '';
  let setup: Setup;

  beforeAll(async () => {
    dbname = await beforeAllSetup();
    setup = await SetupTest({
      dbname,
      enableMultiUsers: true,
      setupBilling: { plan: 'launch@1' },
      billingDefaultPlanId: 'developer@1',
    });

    const companyAOrganizationId = setup.users.adminAliceCompanyA.organizationId;

    // The older subscription is inserted first, so a query without an order would return it.
    await setup.server.db.insert(schema.billingSubscriptions).values([
      {
        id: 'sub_older',
        organizationId: companyAOrganizationId,
        metadata: {},
        status: 'canceled',
        priceId: 'price_older',
        quantity: 1,
        cancelAtPeriodEnd: false,
        canceledAt: new Date('2026-02-01T00:00:00.000Z'),
        currentPeriodStart: olderSubscriptionPeriodStart,
        currentPeriodEnd: new Date('2026-02-01T00:00:00.000Z'),
        createdAt: olderSubscriptionPeriodStart,
      },
      {
        id: 'sub_latest',
        organizationId: companyAOrganizationId,
        metadata: {},
        status: 'active',
        priceId: 'price_latest',
        quantity: 1,
        cancelAtPeriodEnd: true,
        currentPeriodStart: latestSubscriptionPeriodStart,
        currentPeriodEnd: new Date('2026-07-01T00:00:00.000Z'),
        createdAt: latestSubscriptionPeriodStart,
      },
    ]);

    const orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);
    await orgRepo.updateFeature({ organizationId: companyAOrganizationId, id: 'federated-graphs', limit: 5 });
    // An override of -1 is stored as is, but the feature flags feature enforces it as unlimited.
    await orgRepo.updateFeature({
      organizationId: companyAOrganizationId,
      id: 'feature-flags',
      enabled: true,
      limit: -1,
    });

    await setup.server.db
      .update(schema.organizationBilling)
      .set({ isBillDue: true })
      .where(eq(schema.organizationBilling.organizationId, companyAOrganizationId));
  });

  /** Acts as Jim, an admin of company B, in an organization Jim owns whose billing row has no plan. */
  async function actInOrganizationWithoutPlan() {
    const jim = setup.users.adminJimCompanyB!;
    const org = await new OrganizationRepository(setup.server.log, setup.server.db).createOrganization({
      organizationName: 'Organization whose billing row has no plan',
      organizationSlug: 'billing-row-without-plan',
      ownerID: jim.userId,
    });
    await setup.server.db.insert(schema.organizationBilling).values({ organizationId: org.id, plan: null });
    setup.authenticator.changeUserWithSuppliedContext({
      ...jim,
      organizationId: org.id,
      organizationSlug: org.slug,
      organizationName: org.name,
    });
  }

  /** Acts as an API key of company A with the groups of the given member. */
  function actAsApiKeyWithGroupsOf(member: 'adminAliceCompanyA' | 'viewerTimCompanyA') {
    const user = setup.users[member]!;
    setup.authenticator.changeUserWithSuppliedContext({
      ...user,
      auth: 'api_key',
      rbac: new RBACEvaluator(user.rbac.groups, undefined, /* isApiKey */ true),
      hasStaffAccess: false,
      isActingAsStaff: false,
    });
  }

  afterAll(async () => {
    await setup.server.close();
    await afterAllSetup(dbname);
  });

  test('An organization admin gets the plan of the organization', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan).toMatchObject({ id: 'launch@1', name: 'Launch', price: 499 });
  });

  test('An organization admin gets the most recently created subscription of an organization with two subscriptions', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.subscription).toMatchObject({
      status: 'active',
      currentPeriodStart: latestSubscriptionPeriodStart.toISOString(),
      currentPeriodEnd: '2026-07-01T00:00:00.000Z',
      cancelAtPeriodEnd: true,
    });
  });

  test("An organization admin gets the plan's limit for a feature the organization has no value of its own for", async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.features.find((feature) => feature.id === 'users')).toMatchObject({
      id: 'users',
      enabled: true,
      limit: 10,
      source: FeatureSource.PLAN,
    });
  });

  test("An organization admin gets the organization's own limit for a feature, with the override as its source", async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.features.find((feature) => feature.id === 'federated-graphs')).toMatchObject({
      id: 'federated-graphs',
      enabled: true,
      limit: 5,
      source: FeatureSource.OVERRIDE,
    });
  });

  test('An organization admin gets no limit for the feature flags feature the organization overrides with a limit of -1', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.features.find((feature) => feature.id === 'feature-flags')?.limit).toBeUndefined();
  });

  test('An organization admin gets the RBAC feature, which neither the organization nor its plan sets, disabled', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.features.find((feature) => feature.id === 'rbac')).toMatchObject({
      enabled: false,
      source: FeatureSource.DEFAULT,
    });
  });

  test('An organization admin learns that the bill of the organization is due', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.isBillDue).toBe(true);
  });

  test('An organization without a billing row has no bill due', async () => {
    setup.authenticator.changeUser(TestUser.adminJimCompanyB);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.isBillDue).toBe(false);
  });

  test('An organization without a subscription gets no subscription', async () => {
    setup.authenticator.changeUser(TestUser.adminJimCompanyB);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.subscription).toBeUndefined();
  });

  test('An organization without a billing plan of its own gets the default billing plan', async () => {
    setup.authenticator.changeUser(TestUser.adminJimCompanyB);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan).toMatchObject({ id: 'developer@1', name: 'Developer', price: 0 });
  });

  test('An organization whose billing row has no plan gets the default billing plan', async () => {
    await actInOrganizationWithoutPlan();

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan?.id).toBe('developer@1');
  });

  test('An API key with the organization admin role gets the billing plan of the organization', async () => {
    actAsApiKeyWithGroupsOf('adminAliceCompanyA');

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan?.id).toBe('launch@1');
  });

  test('An API key with the organization viewer role is not authorized to get the billing of the organization', async () => {
    actAsApiKeyWithGroupsOf('viewerTimCompanyA');

    const response = await setup.client.getOrganizationBilling({});

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A staff member with the viewer role in the WunderGraph organization is not authorized to get its billing', async () => {
    // Staff are ordinary members of the WunderGraph organization, so they don't act as staff there.
    setup.authenticator.changeUserWithSuppliedContext({
      ...setup.users.viewerTimCompanyA!,
      auth: 'access_token',
      hasStaffAccess: true,
      isActingAsStaff: false,
    });

    const response = await setup.client.getOrganizationBilling({});

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A developer member of the organization is not authorized to get its billing', async () => {
    setup.authenticator.changeUser(TestUser.devJoeCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A viewer member of the organization is not authorized to get its billing', async () => {
    setup.authenticator.changeUser(TestUser.viewerTimCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A staff member with the viewer role acting as staff in the organization gets its billing plan', async () => {
    const jim = setup.users.adminJimCompanyB!;
    const companyA = setup.users.adminAliceCompanyA;
    setup.authenticator.changeUserWithSuppliedContext({
      ...jim,
      organizationId: companyA.organizationId,
      organizationSlug: companyA.organizationSlug,
      organizationName: companyA.organizationName,
      auth: 'access_token',
      rbac: new RBACEvaluator([staffGroup('organization-viewer')], jim.userId),
      hasStaffAccess: true,
      isActingAsStaff: true,
    });

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan?.id).toBe('launch@1');
  });
});
