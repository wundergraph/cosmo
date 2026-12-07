import { describe, expect, test } from 'vitest';
import type { OidcRepository } from '../src/core/repositories/OidcRepository.js';
import type { OrganizationLoginMethodRepository } from '../src/core/repositories/OrganizationLoginMethodRepository.js';
import { resolveLogin } from '../src/core/util.js';

/** An organization with no SSO providers of its own and no login-method restrictions. */
const deps = {
  oidcRepo: { getOidcProviderByAlias: () => Promise.resolve(undefined) } as unknown as OidcRepository,
  orgLoginMethodRepo: {
    isLoginMethodAllowed: () => Promise.resolve(true),
  } as unknown as OrganizationLoginMethodRepository,
};

describe('Resolving how an actor signed in', () => {
  test("A sign-in through another organization's SSO reads as a password login in a customer organization", async () => {
    const login = await resolveLogin(deps, { organizationId: 'organization', idpAlias: 'other-org-sso' });

    expect(login).toEqual({ loginMethod: { type: 'password' }, isAllowed: true });
  });

  test("A sign-in through another organization's SSO is not allowed by an organization that refuses it", async () => {
    const login = await resolveLogin(deps, {
      organizationId: 'organization',
      idpAlias: 'other-org-sso',
      refusesOtherOrganizationsSso: true,
    });

    expect(login.isAllowed).toBe(false);
  });

  test("A Google sign-in is allowed by an organization that refuses other organizations' SSO", async () => {
    const login = await resolveLogin(deps, {
      organizationId: 'organization',
      idpAlias: 'google',
      refusesOtherOrganizationsSso: true,
    });

    expect(login.isAllowed).toBe(true);
  });

  test("A password sign-in is allowed by an organization that refuses other organizations' SSO", async () => {
    const login = await resolveLogin(deps, {
      organizationId: 'organization',
      idpAlias: null,
      refusesOtherOrganizationsSso: true,
    });

    expect(login.isAllowed).toBe(true);
  });
});
