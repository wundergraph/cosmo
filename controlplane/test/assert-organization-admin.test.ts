import { describe, expect, test } from 'vitest';
import { UnauthorizedError } from '../src/core/errors/errors.js';
import type { OrganizationRepository } from '../src/core/repositories/OrganizationRepository.js';
import { RBACEvaluator } from '../src/core/services/RBACEvaluator.js';
import type { OrganizationRole } from '../src/db/models.js';
import { assertOrganizationAdmin } from '../src/core/util.js';

/** An API key's own permissions, from the group it was created with. */
function apiKeyRbac(role: OrganizationRole) {
  return new RBACEvaluator(
    [
      {
        groupId: role,
        name: role,
        description: '',
        builtin: true,
        kcGroupId: null,
        rules: [{ role, namespaces: [], resources: [] }],
      },
    ],
    undefined,
    true,
  );
}

/** An organization in which the API key's owner has the given admin status. */
function orgRepoWithOwner(isOrganizationAdmin: boolean) {
  return {
    getOrganizationMember: () => Promise.resolve({ rbac: { isOrganizationAdmin } }),
  } as unknown as OrganizationRepository;
}

const orgRepoWithAdminOwner = orgRepoWithOwner(true);

describe('Organization admin check', () => {
  test('An API key in the viewer group is not an admin, even when its owner is', async () => {
    await expect(
      assertOrganizationAdmin(
        orgRepoWithAdminOwner,
        { auth: 'api_key', organizationId: 'organization', rbac: apiKeyRbac('organization-viewer') },
        'owner',
      ),
    ).rejects.toBeInstanceOf(UnauthorizedError);
  });

  test('An API key in the admin group whose owner is an admin is an admin', async () => {
    await expect(
      assertOrganizationAdmin(
        orgRepoWithAdminOwner,
        { auth: 'api_key', organizationId: 'organization', rbac: apiKeyRbac('organization-admin') },
        'owner',
      ),
    ).resolves.toBeUndefined();
  });

  test('An API key in the admin group is not an admin once its owner is no longer one', async () => {
    await expect(
      assertOrganizationAdmin(
        orgRepoWithOwner(false),
        { auth: 'api_key', organizationId: 'organization', rbac: apiKeyRbac('organization-admin') },
        'owner',
      ),
    ).rejects.toBeInstanceOf(UnauthorizedError);
  });

  // Keys from before groups existed had admin access, and still do.
  test('A legacy API key without a group whose owner is an admin is an admin', async () => {
    await expect(
      assertOrganizationAdmin(
        orgRepoWithAdminOwner,
        { auth: 'api_key', organizationId: 'organization', rbac: new RBACEvaluator([], undefined, true) },
        'owner',
      ),
    ).resolves.toBeUndefined();
  });
});
