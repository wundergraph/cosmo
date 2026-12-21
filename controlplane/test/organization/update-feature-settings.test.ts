import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { Feature } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { afterAll, beforeAll, describe, expect, onTestFinished, test } from 'vitest';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { RBACEvaluator } from '../../src/core/services/RBACEvaluator.js';
import { staffGroup, type StaffRole } from '../../src/core/services/StaffAccess.js';
import { afterAllSetup, beforeAllSetup, createTestGroup, createTestRBACEvaluator } from '../../src/core/test-util.js';
import { SetupTest } from '../test-util.js';

let dbname = '';

async function setUpStaffActingInCompanyA(role: StaffRole) {
  const setup = await SetupTest({ dbname, enableMultiUsers: true });
  onTestFinished(() => setup.server.close());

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
  return setup;
}

describe('UpdateFeatureSettings', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  test('Should enable the rbac feature', async (testContext) => {
    const { client, server, users } = await SetupTest({ dbname, enabledFeatures: ['rbac'] });
    testContext.onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({
      featureId: Feature.rbac,
      enable: true,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'rbac',
    });
    expect(feature.enabled).toBe(true);
  });

  test('Should disable the rbac feature', async (testContext) => {
    const { client, server, users } = await SetupTest({ dbname, enabledFeatures: ['rbac'] });
    testContext.onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({
      featureId: Feature.rbac,
      enable: false,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'rbac',
    });
    expect(feature.enabled).toBe(false);
  });

  test('Should enable the ai feature', async (testContext) => {
    const { client, server, users } = await SetupTest({ dbname, enabledFeatures: ['ai'] });
    testContext.onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({
      featureId: Feature.ai,
      enable: true,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'ai',
    });
    expect(feature.enabled).toBe(true);
  });

  test('Should enable the scim feature', async (testContext) => {
    const { client, server, users } = await SetupTest({ dbname, enabledFeatures: ['scim'] });
    testContext.onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({
      featureId: Feature.scim,
      enable: true,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'scim',
    });
    expect(feature.enabled).toBe(true);
  });

  test.each([
    { feature: Feature.rbac, featureId: 'rbac' },
    { feature: Feature.scim, featureId: 'scim' },
    { feature: Feature.promptToQuery, featureId: 'prompt-to-query' },
  ] as const)(
    'An organization admin cannot enable $featureId when the organization has no plan and no override for it',
    async ({ feature, featureId }) => {
      const { client, server, users } = await SetupTest({ dbname });
      onTestFinished(() => server.close());

      const response = await client.updateFeatureSettings({ featureId: feature, enable: true });

      expect(response.response?.code).toBe(EnumStatusCode.ERR_UPGRADE_PLAN);
      expect(response.response?.details).toBe("The organization's plan does not include this feature.");

      const orgRepo = new OrganizationRepository(server.log, server.db);
      const override = await orgRepo.getFeatureOverride({
        organizationId: users.adminAliceCompanyA.organizationId,
        featureId,
      });
      expect(override).toBeUndefined();
    },
  );

  test('An organization admin cannot disable RBAC when the organization has no plan and no override for it', async () => {
    const { client, server, users } = await SetupTest({ dbname });
    onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({ featureId: Feature.rbac, enable: false });

    expect(response.response?.code).toBe(EnumStatusCode.ERR_UPGRADE_PLAN);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const override = await orgRepo.getFeatureOverride({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'rbac',
    });
    expect(override).toBeUndefined();
  });

  test('An organization admin cannot enable RBAC when the organization is on the launch plan', async () => {
    const { client, server } = await SetupTest({ dbname, setupBilling: { plan: 'launch@1' } });
    onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({ featureId: Feature.rbac, enable: true });

    expect(response.response?.code).toBe(EnumStatusCode.ERR_UPGRADE_PLAN);
  });

  test('An organization admin can enable RBAC when the organization is on the scale plan', async () => {
    const { client, server, users } = await SetupTest({ dbname, setupBilling: { plan: 'scale@1' } });
    onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({ featureId: Feature.rbac, enable: true });

    expect(response.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'rbac',
    });
    expect(feature.enabled).toBe(true);
  });

  test('An organization admin can enable RBAC again after disabling it when the organization has an override for it', async () => {
    const { client, server, users } = await SetupTest({ dbname, enabledFeatures: ['rbac'] });
    onTestFinished(() => server.close());

    const disableResponse = await client.updateFeatureSettings({ featureId: Feature.rbac, enable: false });
    expect(disableResponse.response?.code).toBe(EnumStatusCode.OK);

    const enableResponse = await client.updateFeatureSettings({ featureId: Feature.rbac, enable: true });
    expect(enableResponse.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'rbac',
    });
    expect(feature.enabled).toBe(true);
  });

  test('An organization admin can enable Cosmo AI when the organization has no plan and no override for it', async () => {
    const { client, server, users } = await SetupTest({ dbname });
    onTestFinished(() => server.close());

    const response = await client.updateFeatureSettings({ featureId: Feature.ai, enable: true });

    expect(response.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'ai',
    });
    expect(feature.enabled).toBe(true);
  });

  test('A staff admin acting as staff can enable RBAC when the organization has no plan and no override for it', async () => {
    const { client, server, users } = await setUpStaffActingInCompanyA('organization-admin');

    const response = await client.updateFeatureSettings({ featureId: Feature.rbac, enable: true });

    expect(response.response?.code).toBe(EnumStatusCode.OK);

    const orgRepo = new OrganizationRepository(server.log, server.db);
    const feature = await orgRepo.getEffectiveFeature({
      organizationId: users.adminAliceCompanyA.organizationId,
      featureId: 'rbac',
    });
    expect(feature.enabled).toBe(true);
  });

  test.each(['organization-developer', 'organization-viewer'] as const)(
    'A staff %s acting as staff cannot enable RBAC',
    async (role) => {
      const { client } = await setUpStaffActingInCompanyA(role);

      const response = await client.updateFeatureSettings({ featureId: Feature.rbac, enable: true });

      expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    },
  );

  test.each([
    'organization-developer',
    'organization-viewer',
    'organization-apikey-manager',
    'namespace-admin',
    'namespace-viewer',
    'graph-admin',
    'graph-viewer',
    'subgraph-admin',
    'subgraph-publisher',
    'subgraph-viewer',
  ])('%s (non-admin) should NOT be able to update feature settings', async (role) => {
    const { client, server, authenticator, users } = await SetupTest({ dbname, enabledFeatures: ['rbac'] });
    onTestFinished(() => server.close());

    authenticator.changeUserWithSuppliedContext({
      ...users.adminAliceCompanyA,
      rbac: createTestRBACEvaluator(createTestGroup({ role })),
    });

    const response = await client.updateFeatureSettings({
      featureId: Feature.rbac,
      enable: true,
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('organization-admin should be able to update feature settings', async (testContext) => {
    const { client, server, authenticator, users } = await SetupTest({ dbname, enabledFeatures: ['rbac'] });
    testContext.onTestFinished(() => server.close());

    authenticator.changeUserWithSuppliedContext({
      ...users.adminAliceCompanyA,
      rbac: createTestRBACEvaluator(createTestGroup({ role: 'organization-admin' })),
    });

    const response = await client.updateFeatureSettings({
      featureId: Feature.rbac,
      enable: true,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
  });
});
