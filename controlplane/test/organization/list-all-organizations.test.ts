import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { and, eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { SetupTest } from '../test-util.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import * as schema from '../../src/db/schema.js';

type Setup = Awaited<ReturnType<typeof SetupTest>>;

const defaultPlanId = 'developer@1';

/** Acts as Alice, an admin of company A, with staff access. */
function actAsStaff(setup: Setup) {
  setup.authenticator.changeUserWithSuppliedContext({
    ...setup.users.adminAliceCompanyA,
    auth: 'access_token',
    hasStaffAccess: true,
    isActingAsStaff: false,
  });
}

/** A short random tag, so the organizations a test creates are the only ones its query matches. */
function uniqueTag() {
  return randomUUID().slice(0, 8);
}

describe('ListAllOrganizations', () => {
  let dbname = '';
  let setup: Setup;
  let orgRepo: OrganizationRepository;
  const slugTag = uniqueTag();
  const nameTag = uniqueTag();
  const pagedOrganizationSlugs = ['first', 'second', 'third'].map((position) => `${slugTag}-${position}`);

  function createOrganization(name: string, slug: string) {
    return orgRepo.createOrganization({
      organizationName: name,
      organizationSlug: slug,
      ownerID: setup.users.adminAliceCompanyA.userId,
    });
  }

  async function listedOrganization(slug: string) {
    const response = await setup.client.listAllOrganizations({ query: slug });
    return response.organizations.find((org) => org.slug === slug);
  }

  beforeAll(async () => {
    dbname = await beforeAllSetup();
    setup = await SetupTest({ dbname, enableMultiUsers: true, billingDefaultPlanId: defaultPlanId });
    orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);

    const createdAt = Date.now();
    for (const [index, slug] of pagedOrganizationSlugs.entries()) {
      const org = await createOrganization(`Organization ${index} ${nameTag}`, slug);
      // Inserts close together can share a timestamp, and the listing orders by creation time.
      await setup.server.db
        .update(schema.organizations)
        .set({ createdAt: new Date(createdAt + index * 1000) })
        .where(eq(schema.organizations.id, org.id));
    }
  });

  afterAll(async () => {
    await setup.server.close();
    await afterAllSetup(dbname);
  });

  test('A staff member lists company B, which they are not a member of', async () => {
    actAsStaff(setup);
    const companyB = setup.users.adminJimCompanyB!;

    const listed = await listedOrganization(companyB.organizationSlug);

    expect(listed?.id).toBe(companyB.organizationId);
  });

  test('An admin of company A without staff access is not authorized to list all organizations', async () => {
    setup.authenticator.changeUserWithSuppliedContext(setup.users.adminAliceCompanyA);

    const response = await setup.client.listAllOrganizations({});

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A query in upper case lists the organizations whose slug contains it in lower case', async () => {
    actAsStaff(setup);

    const response = await setup.client.listAllOrganizations({ query: slugTag.toUpperCase() });

    expect(response.organizations.map((org) => org.slug)).toEqual(pagedOrganizationSlugs);
  });

  test('A query in upper case lists the organizations whose name contains it in lower case', async () => {
    actAsStaff(setup);

    const response = await setup.client.listAllOrganizations({ query: nameTag.toUpperCase() });

    expect(response.organizations.map((org) => org.slug)).toEqual(pagedOrganizationSlugs);
  });

  test('A query containing a percent sign only lists organizations whose name contains the percent sign', async () => {
    actAsStaff(setup);
    const tag = uniqueTag();
    await createOrganization(`${tag}% off`, `${tag}-percent`);
    await createOrganization(`${tag}0 off`, `${tag}-zero`);

    const response = await setup.client.listAllOrganizations({ query: `${tag}%` });

    expect(response.organizations.map((org) => org.slug)).toEqual([`${tag}-percent`]);
  });

  test('A query containing an underscore only lists organizations whose name contains the underscore', async () => {
    actAsStaff(setup);
    const tag = uniqueTag();
    await createOrganization(`${tag}_a`, `${tag}-underscore`);
    await createOrganization(`${tag}xa`, `${tag}-letter`);

    const response = await setup.client.listAllOrganizations({ query: `${tag}_a` });

    expect(response.organizations.map((org) => org.slug)).toEqual([`${tag}-underscore`]);
  });

  test('A query with surrounding spaces lists the organizations whose slug contains it without them', async () => {
    actAsStaff(setup);

    const response = await setup.client.listAllOrganizations({ query: ` ${slugTag} ` });

    expect(response.organizations.map((org) => org.slug)).toEqual(pagedOrganizationSlugs);
  });

  test('The total count of a two-organization page is all three organizations matching the query', async () => {
    actAsStaff(setup);

    const response = await setup.client.listAllOrganizations({ query: slugTag, pagination: { limit: 2, offset: 0 } });

    expect(response.totalCount).toBe(3);
  });

  test('The first page of two lists the two oldest matching organizations', async () => {
    actAsStaff(setup);

    const response = await setup.client.listAllOrganizations({ query: slugTag, pagination: { limit: 2, offset: 0 } });

    expect(response.organizations.map((org) => org.slug)).toEqual(pagedOrganizationSlugs.slice(0, 2));
  });

  test('The second page of two lists the newest matching organization', async () => {
    actAsStaff(setup);

    const response = await setup.client.listAllOrganizations({ query: slugTag, pagination: { limit: 2, offset: 2 } });

    expect(response.organizations.map((org) => org.slug)).toEqual(pagedOrganizationSlugs.slice(2));
  });

  test('A deactivated organization is listed with its deactivation reason and time', async () => {
    actAsStaff(setup);
    const slug = `${uniqueTag()}-deactivated`;
    const org = await createOrganization('Deactivated organization', slug);
    const deactivatedAt = new Date('2026-11-01T12:00:00.000Z');
    await setup.server.db
      .update(schema.organizations)
      .set({ isDeactivated: true, deactivationReason: 'Unpaid invoices', deactivatedAt })
      .where(eq(schema.organizations.id, org.id));

    const listed = await listedOrganization(slug);

    expect(listed?.deactivation).toEqual(
      expect.objectContaining({ reason: 'Unpaid invoices', initiatedAt: deactivatedAt.toISOString() }),
    );
  });

  test('An organization queued for deletion is listed with when and by whom it was queued', async () => {
    actAsStaff(setup);
    const slug = `${uniqueTag()}-deleting`;
    const org = await createOrganization('Organization queued for deletion', slug);
    const queuedAt = new Date('2026-11-02T12:00:00.000Z');
    await setup.server.db
      .update(schema.organizations)
      .set({ queuedForDeletionAt: queuedAt, queuedForDeletionBy: 'alice@example.com' })
      .where(eq(schema.organizations.id, org.id));

    const listed = await listedOrganization(slug);

    expect(listed?.deletion).toEqual(
      expect.objectContaining({ queuedAt: queuedAt.toISOString(), queuedBy: 'alice@example.com' }),
    );
  });

  test('The member count of an organization counts only its active members', async () => {
    actAsStaff(setup);
    const slug = `${uniqueTag()}-members`;
    const org = await createOrganization('Organization with an inactive member', slug);
    await orgRepo.addOrganizationMember({ userID: setup.users.adminAliceCompanyA.userId, organizationID: org.id });
    await orgRepo.addOrganizationMember({ userID: setup.users.adminBobCompanyA!.userId, organizationID: org.id });
    await setup.server.db
      .update(schema.organizationsMembers)
      .set({ active: false })
      .where(
        and(
          eq(schema.organizationsMembers.organizationId, org.id),
          eq(schema.organizationsMembers.userId, setup.users.adminBobCompanyA!.userId),
        ),
      );

    const listed = await listedOrganization(slug);

    expect(listed?.memberCount).toBe(1);
  });

  test('An organization without a billing row is listed on the default plan', async () => {
    actAsStaff(setup);
    const slug = `${uniqueTag()}-default-plan`;
    await createOrganization('Organization on the default plan', slug);

    const listed = await listedOrganization(slug);

    expect(listed?.plan).toBe(defaultPlanId);
  });

  test('An organization with a billing row is listed on its own plan', async () => {
    actAsStaff(setup);
    const slug = `${uniqueTag()}-scale-plan`;
    const org = await createOrganization('Organization on the scale plan', slug);
    await setup.server.db.insert(schema.organizationBilling).values({ organizationId: org.id, plan: 'scale@1' });

    const listed = await listedOrganization(slug);

    expect(listed?.plan).toBe('scale@1');
  });
});
