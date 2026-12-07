import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { EffectiveFeatures } from '../../src/core/features.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { Authorization } from '../../src/core/services/Authorization.js';
import { RBACEvaluator } from '../../src/core/services/RBACEvaluator.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { SetupTest } from '../test-util.js';

let dbname = '';
let setup: Awaited<ReturnType<typeof SetupTest>>;
let orgRepo: OrganizationRepository;

beforeAll(async () => {
  dbname = await beforeAllSetup();
  setup = await SetupTest({ dbname, setupBilling: { plan: 'scale@1' } });
  orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);
});

afterAll(async () => {
  await setup.server.close();
  await afterAllSetup(dbname);
});

/** Creates an organization owned by Alice, with a billing row on the given plan if there is one. */
async function createOrganization(slug: string, plan?: string) {
  const org = await orgRepo.createOrganization({
    organizationName: slug,
    organizationSlug: slug,
    ownerID: setup.users.adminAliceCompanyA.userId,
  });
  if (plan) {
    await setup.server.db.insert(schema.organizationBilling).values({ organizationId: org.id, plan });
  }
  return org.id;
}

describe('Effective features of an organization on the scale plan', () => {
  let organizationId = '';
  let features: EffectiveFeatures;

  beforeAll(async () => {
    organizationId = await createOrganization('scale-plan', 'scale@1');
    await orgRepo.updateFeature({ organizationId, id: 'federated-graphs', enabled: true, limit: 50 });
    await orgRepo.updateFeature({ organizationId, id: 'rbac', enabled: false });
    await orgRepo.updateFeature({ organizationId, id: 'feature-flags', enabled: false, limit: 1 });

    features = await orgRepo.getEffectiveFeatures({ organizationId });
  });

  test('The federated graph limit comes from the override, not the plan', async () => {
    expect(await orgRepo.getEffectiveFeature({ organizationId, featureId: 'federated-graphs' })).toEqual({
      id: 'federated-graphs',
      enabled: true,
      limit: 50,
      source: 'override',
    });
  });

  test('The member limit comes from the plan', async () => {
    expect(await orgRepo.getEffectiveFeature({ organizationId, featureId: 'users' })).toEqual({
      id: 'users',
      enabled: true,
      limit: 25,
      source: 'plan',
    });
  });

  test('RBAC is disabled by its override although the plan includes it', async () => {
    expect(await orgRepo.getEffectiveFeature({ organizationId, featureId: 'rbac' })).toEqual({
      id: 'rbac',
      enabled: false,
      limit: undefined,
      source: 'override',
    });
  });

  test('The cache warmer, which the plan lacks, is disabled by default', async () => {
    expect(await orgRepo.getEffectiveFeature({ organizationId, featureId: 'cache-warmer' })).toEqual({
      id: 'cache-warmer',
      enabled: false,
      limit: undefined,
      source: 'default',
    });
  });

  test('The feature flag limit of a disabled override still applies', async () => {
    expect(await orgRepo.getEffectiveFeature({ organizationId, featureId: 'feature-flags' })).toEqual({
      id: 'feature-flags',
      enabled: false,
      limit: 1,
      source: 'override',
    });
  });

  test('The trace sampling rate comes from the plan', async () => {
    expect((await orgRepo.getEffectiveFeature({ organizationId, featureId: 'trace-sampling-rate' })).limit).toBe(0.3);
  });

  test('Every feature resolved at once includes the federated graph limit from the override', () => {
    expect(features['federated-graphs']).toEqual({
      id: 'federated-graphs',
      enabled: true,
      limit: 50,
      source: 'override',
    });
  });

  test('Every feature resolved at once includes the member limit from the plan', () => {
    expect(features.users).toEqual({ id: 'users', enabled: true, limit: 25, source: 'plan' });
  });

  test('Every feature resolved at once includes the cache warmer disabled by default', () => {
    expect(features['cache-warmer']).toEqual({
      id: 'cache-warmer',
      enabled: false,
      limit: undefined,
      source: 'default',
    });
  });
});

describe('Effective features of an organization without a billing row', () => {
  let organizationId = '';

  beforeAll(async () => {
    organizationId = await createOrganization('without-billing-row');
  });

  test('The member limit comes from the default plan when the repository has one', async () => {
    const orgRepoWithDefaultPlan = new OrganizationRepository(setup.server.log, setup.server.db, 'developer@1');

    expect(await orgRepoWithDefaultPlan.getEffectiveFeature({ organizationId, featureId: 'users' })).toEqual({
      id: 'users',
      enabled: true,
      limit: 3,
      source: 'plan',
    });
  });

  test('The member limit is unlimited by default when the repository has no default plan', async () => {
    expect(await orgRepo.getEffectiveFeature({ organizationId, featureId: 'users' })).toEqual({
      id: 'users',
      enabled: false,
      limit: undefined,
      source: 'default',
    });
  });
});

describe('Legacy authorization of a member without groups on the scale plan, which includes RBAC', () => {
  /** Asks to change a federated graph that doesn't exist, so the member can't have created it. */
  function authorizeWithoutGroups(organizationId: string) {
    const alice = setup.users.adminAliceCompanyA;
    return new Authorization(setup.server.log).authorize({
      headers: new Headers(),
      graph: { targetId: randomUUID(), targetType: 'federatedGraph' },
      db: setup.server.db,
      authContext: { ...alice, organizationId, rbac: new RBACEvaluator([], alice.userId) },
    });
  }

  test('A member may change a federated graph they did not create when RBAC comes only from the plan', async () => {
    const organizationId = await createOrganization('rbac-from-plan', 'scale@1');

    await expect(authorizeWithoutGroups(organizationId)).resolves.toBeUndefined();
  });

  test('A member may not change a federated graph they did not create when an override enables RBAC', async () => {
    const organizationId = await createOrganization('rbac-override', 'scale@1');
    await orgRepo.updateFeature({ organizationId, id: 'rbac', enabled: true });

    await expect(authorizeWithoutGroups(organizationId)).rejects.toThrow();
  });
});
