import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { SetupTest } from '../test-util.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import * as schema from '../../src/db/schema.js';

describe('Staff access', () => {
  let dbname = '';

  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  describe('When the staff access group is in company A', () => {
    let setup: Awaited<ReturnType<typeof SetupTest>>;

    beforeAll(async () => {
      // The group ID is chosen up front because staff access is configured before SetupTest creates the organization.
      const staffAccessGroupId = randomUUID();
      setup = await SetupTest({ dbname, enableMultiUsers: true, staffAccessGroupId });

      const companyAOrganizationId = setup.users.adminAliceCompanyA.organizationId;
      const orgRepo = new OrganizationRepository(setup.server.log, setup.server.db);
      const members = await orgRepo.getMembers({ organizationID: companyAOrganizationId });
      const alice = members.find((m) => m.userID === setup.users.adminAliceCompanyA.userId)!;
      const joe = members.find((m) => m.userID === setup.users.devJoeCompanyA!.userId)!;

      await setup.server.db.insert(schema.organizationGroups).values({
        id: staffAccessGroupId,
        organizationId: companyAOrganizationId,
        name: 'staff-access',
        description: 'Staff access to every organization',
        builtin: false,
      });
      await setup.server.db.insert(schema.organizationGroupMembers).values([
        { organizationMemberId: alice.orgMemberID, groupId: staffAccessGroupId },
        { organizationMemberId: joe.orgMemberID, groupId: staffAccessGroupId },
      ]);

      await orgRepo.setOrganizationMemberActive({
        id: joe.orgMemberID,
        organizationId: companyAOrganizationId,
        active: false,
      });
    });

    afterAll(async () => {
      await setup.server.close();
    });

    test('A member of the staff access group signed in with an access token has staff access', async () => {
      setup.authenticator.changeUserWithSuppliedContext({ ...setup.users.adminAliceCompanyA, auth: 'access_token' });

      const response = await setup.client.whoAmI({});

      expect(response.hasStaffAccess).toBe(true);
    });

    test('A member of the staff access group calling with an API key does not have staff access', async () => {
      setup.authenticator.changeUserWithSuppliedContext({ ...setup.users.adminAliceCompanyA, auth: 'api_key' });

      const response = await setup.client.whoAmI({});

      expect(response.hasStaffAccess).toBe(false);
    });

    test('An admin of company A who is not in the staff access group does not have staff access', async () => {
      setup.authenticator.changeUserWithSuppliedContext({ ...setup.users.adminBobCompanyA!, auth: 'access_token' });

      const response = await setup.client.whoAmI({});

      expect(response.hasStaffAccess).toBe(false);
    });

    test('A member of the staff access group whose company A membership is inactive does not have staff access', async () => {
      setup.authenticator.changeUserWithSuppliedContext({ ...setup.users.devJoeCompanyA!, auth: 'access_token' });

      const response = await setup.client.whoAmI({});

      expect(response.hasStaffAccess).toBe(false);
    });

    test('A member of company B signed in with an access token does not have staff access', async () => {
      setup.authenticator.changeUserWithSuppliedContext({ ...setup.users.adminJimCompanyB!, auth: 'access_token' });

      const response = await setup.client.whoAmI({});

      expect(response.hasStaffAccess).toBe(false);
    });
  });

  test('A member of company A signed in with an access token does not have staff access when no staff access group is configured', async (testContext) => {
    const { client, server, users, authenticator } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    authenticator.changeUserWithSuppliedContext({ ...users.adminAliceCompanyA, auth: 'access_token' });

    const response = await client.whoAmI({});

    expect(response.hasStaffAccess).toBe(false);
  });
});
