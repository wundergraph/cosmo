import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { GetOrganizationBillingResponse_FeatureSource as FeatureSource } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { SetupTest } from '../test-util.js';
import { afterAllSetup, beforeAllSetup, TestUser } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { featureIds } from '../../src/core/features.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { RBACEvaluator } from '../../src/core/services/RBACEvaluator.js';
import { staffGroup, StaffRole } from '../../src/core/services/StaffAccess.js';

type Setup = Awaited<ReturnType<typeof SetupTest>>;

/** A subscription row with the fields these tests don't care about filled in. */
function subscription(
  values: Pick<
    typeof schema.billingSubscriptions.$inferInsert,
    'id' | 'organizationId' | 'status' | 'createdAt' | 'currentPeriodStart' | 'currentPeriodEnd'
  > &
    Partial<typeof schema.billingSubscriptions.$inferInsert>,
): typeof schema.billingSubscriptions.$inferInsert {
  return { metadata: {}, priceId: `price_${values.id}`, quantity: 1, cancelAtPeriodEnd: false, ...values };
}

describe('GetOrganizationBilling', () => {
  let dbname = '';
  let setup: Setup;
  let organizationWithoutPlan: { id: string; slug: string; name: string };

  beforeAll(async () => {
    dbname = await beforeAllSetup();
    setup = await SetupTest({
      dbname,
      enableMultiUsers: true,
      setupBilling: { plan: 'launch@1' },
      billingDefaultPlanId: 'developer@1',
    });

    const companyAOrganizationId = setup.users.adminAliceCompanyA.organizationId;
    const orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);

    organizationWithoutPlan = await orgRepo.createOrganization({
      organizationName: 'Organization whose billing row has no plan',
      organizationSlug: 'billing-row-without-plan',
      ownerID: setup.users.adminJimCompanyB!.userId,
      enableSplitConfigLoading: false,
    });
    await setup.server.db
      .insert(schema.organizationBilling)
      .values({ organizationId: organizationWithoutPlan.id, plan: null });

    await setup.server.db.insert(schema.billingSubscriptions).values([
      // Company A pays for an older subscription, and a later checkout's payment failed.
      subscription({
        id: 'sub_live',
        organizationId: companyAOrganizationId,
        status: 'active',
        createdAt: new Date('2026-01-01T00:00:00.000Z'),
        trialEnd: new Date('2026-01-15T00:00:00.000Z'),
        currentPeriodStart: new Date('2026-06-01T00:00:00.000Z'),
        currentPeriodEnd: new Date('2026-07-01T00:00:00.000Z'),
        cancelAtPeriodEnd: true,
        cancelAt: new Date('2026-07-01T00:00:00.000Z'),
        canceledAt: new Date('2026-05-20T00:00:00.000Z'),
      }),
      subscription({
        id: 'sub_failed_checkout',
        organizationId: companyAOrganizationId,
        status: 'incomplete_expired',
        createdAt: new Date('2026-06-10T00:00:00.000Z'),
        currentPeriodStart: new Date('2026-06-10T00:00:00.000Z'),
        currentPeriodEnd: new Date('2026-07-10T00:00:00.000Z'),
      }),
      // Neither subscription of the organization without a plan is live.
      subscription({
        id: 'sub_canceled',
        organizationId: organizationWithoutPlan.id,
        status: 'canceled',
        createdAt: new Date('2026-01-01T00:00:00.000Z'),
        currentPeriodStart: new Date('2026-01-01T00:00:00.000Z'),
        currentPeriodEnd: new Date('2026-02-01T00:00:00.000Z'),
      }),
      subscription({
        id: 'sub_expired',
        organizationId: organizationWithoutPlan.id,
        status: 'incomplete_expired',
        createdAt: new Date('2026-03-01T00:00:00.000Z'),
        currentPeriodStart: new Date('2026-03-01T00:00:00.000Z'),
        currentPeriodEnd: new Date('2026-04-01T00:00:00.000Z'),
      }),
    ]);

    await orgRepo.updateFeature({ organizationId: companyAOrganizationId, id: 'federated-graphs', limit: 5 });
    // An override of -1 is stored as is, but the feature flags feature enforces it as unlimited.
    await orgRepo.updateFeature({
      organizationId: companyAOrganizationId,
      id: 'feature-flags',
      enabled: true,
      limit: -1,
    });
    await orgRepo.updateFeature({
      organizationId: companyAOrganizationId,
      id: 'trace-sampling-rate',
      enabled: true,
      limit: 0.1,
    });
    await orgRepo.updateFeature({
      organizationId: companyAOrganizationId,
      id: 'persisted-operations',
      enabled: false,
      limit: 500,
    });

    await setup.server.db
      .update(schema.organizationBilling)
      .set({ isBillDue: true })
      .where(eq(schema.organizationBilling.organizationId, companyAOrganizationId));
  });

  afterAll(async () => {
    await setup.server.close();
    await afterAllSetup(dbname);
  });

  /** Acts as Jim, an admin of company B, in the organization Jim owns whose billing row has no plan. */
  function actInOrganizationWithoutPlan() {
    setup.authenticator.changeUserWithSuppliedContext({
      ...setup.users.adminJimCompanyB!,
      organizationId: organizationWithoutPlan.id,
      organizationSlug: organizationWithoutPlan.slug,
      organizationName: organizationWithoutPlan.name,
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

  /** Acts as Jim, a staff member with the given role, acting as staff in company A. */
  function actAsStaffInCompanyA(role: StaffRole) {
    const jim = setup.users.adminJimCompanyB!;
    const companyA = setup.users.adminAliceCompanyA;
    setup.authenticator.changeUserWithSuppliedContext({
      ...jim,
      organizationId: companyA.organizationId,
      organizationSlug: companyA.organizationSlug,
      organizationName: companyA.organizationName,
      auth: 'access_token',
      rbac: new RBACEvaluator([staffGroup(role)], jim.userId),
      hasStaffAccess: true,
      isActingAsStaff: true,
    });
  }

  /** An organization's billing, read by a repository that has no default billing plan. */
  function billingWithoutDefaultPlan(organizationId: string) {
    return new OrganizationRepository(setup.server.log, setup.server.db).getBilling(organizationId);
  }

  async function featureOfCompanyA(id: string) {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);
    const response = await setup.client.getOrganizationBilling({});
    return response.features.find((feature) => feature.id === id);
  }

  test('An organization admin gets the plan of the organization', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan).toMatchObject({ id: 'launch@1', name: 'Launch', price: 499 });
  });

  test('An organization admin gets the live subscription rather than a newer subscription whose checkout failed', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.subscription).toMatchObject({
      status: 'active',
      currentPeriodStart: '2026-06-01T00:00:00.000Z',
      currentPeriodEnd: '2026-07-01T00:00:00.000Z',
    });
  });

  test('An organization admin gets the trial end and cancellation of the subscription', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.subscription).toMatchObject({
      trialEnd: '2026-01-15T00:00:00.000Z',
      cancelAtPeriodEnd: true,
      cancelAt: '2026-07-01T00:00:00.000Z',
      canceledAt: '2026-05-20T00:00:00.000Z',
    });
  });

  test('An organization with no live subscription gets its most recently created subscription', async () => {
    actInOrganizationWithoutPlan();

    const response = await setup.client.getOrganizationBilling({});

    expect(response.subscription?.status).toBe('incomplete_expired');
  });

  test('An organization admin gets every feature', async () => {
    setup.authenticator.changeUser(TestUser.adminAliceCompanyA);

    const response = await setup.client.getOrganizationBilling({});

    expect(response.features.map((feature) => feature.id).sort()).toEqual([...featureIds].sort());
  });

  test("An organization admin gets the plan's limit for a feature the organization has no value of its own for", async () => {
    expect(await featureOfCompanyA('users')).toMatchObject({
      enabled: true,
      limit: 10,
      source: FeatureSource.PLAN,
    });
  });

  test("An organization admin gets the organization's own limit for a feature, with the override as its source", async () => {
    expect(await featureOfCompanyA('federated-graphs')).toMatchObject({
      enabled: true,
      limit: 5,
      source: FeatureSource.OVERRIDE,
    });
  });

  test('An organization admin gets no limit for the feature flags feature the organization overrides with a limit of -1', async () => {
    expect((await featureOfCompanyA('feature-flags'))?.limit).toBeUndefined();
  });

  test('An organization admin gets the fractional trace sampling rate the organization overrides', async () => {
    expect((await featureOfCompanyA('trace-sampling-rate'))?.limit).toBeCloseTo(0.1);
  });

  test('An organization admin gets the limit of a disabled persisted operations override, which still applies', async () => {
    expect(await featureOfCompanyA('persisted-operations')).toMatchObject({
      enabled: false,
      limit: 500,
      source: FeatureSource.OVERRIDE,
    });
  });

  test('An organization admin gets the RBAC feature, which neither the organization nor its plan sets, disabled', async () => {
    expect(await featureOfCompanyA('rbac')).toMatchObject({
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
    actInOrganizationWithoutPlan();

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan?.id).toBe('developer@1');
  });

  describe('Without a default billing plan configured', () => {
    test('An organization without a billing row has no plan', async () => {
      const billing = await billingWithoutDefaultPlan(setup.users.adminJimCompanyB!.organizationId);

      expect(billing.plan).toBeUndefined();
    });

    test('An organization whose billing row has no plan, and which has no overrides, gets every feature from its default', async () => {
      const billing = await billingWithoutDefaultPlan(organizationWithoutPlan.id);
      const sources = new Set(billing.features.map((feature) => feature.source));

      expect([...sources]).toEqual(['default']);
    });
  });

  test('An admin of a deactivated organization gets its billing plan', async () => {
    setup.authenticator.changeUserWithSuppliedContext({
      ...setup.users.adminAliceCompanyA,
      organizationDeactivated: true,
    });

    const response = await setup.client.getOrganizationBilling({});

    expect(response.plan?.id).toBe('launch@1');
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

  test.each<StaffRole>(['organization-viewer', 'organization-developer'])(
    'A staff member with the %s role acting as staff in the organization gets its billing plan',
    async (role) => {
      actAsStaffInCompanyA(role);

      const response = await setup.client.getOrganizationBilling({});

      expect(response.plan?.id).toBe('launch@1');
    },
  );
});
