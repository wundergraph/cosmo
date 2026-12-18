import { describe, expect, test } from 'vitest';
import { decodeJWT } from '../src/core/crypto/jwt.js';
import { signGraphApiToken } from '../src/core/crypto/graph-api-token.js';
import type { OrganizationRepository } from '../src/core/repositories/OrganizationRepository.js';
import type { GraphApiKeyJwtPayload } from '../src/types/index.js';

function orgRepoWithGraphTokenFeatures(features: string[]) {
  return { getOrganizationGraphTokenFeatures: () => Promise.resolve(features) } as unknown as OrganizationRepository;
}

const input = { userId: 'user', organizationId: 'organization', federatedGraphId: 'graph' };

describe('Graph API tokens', () => {
  test("A graph API token carries the organization's enabled graph token features", async () => {
    const token = await signGraphApiToken(
      { orgRepo: orgRepoWithGraphTokenFeatures(['split-config-loading']), jwtSecret: 'secret' },
      input,
    );

    expect(decodeJWT<GraphApiKeyJwtPayload>(token).features).toEqual(['split-config-loading']);
  });

  test('A graph API token for an organization without graph token features carries none', async () => {
    const token = await signGraphApiToken({ orgRepo: orgRepoWithGraphTokenFeatures([]), jwtSecret: 'secret' }, input);

    expect(decodeJWT<GraphApiKeyJwtPayload>(token).features).toBeUndefined();
  });

  test('A graph API token does not expire unless an expiry is given', async () => {
    const token = await signGraphApiToken({ orgRepo: orgRepoWithGraphTokenFeatures([]), jwtSecret: 'secret' }, input);

    expect(decodeJWT<GraphApiKeyJwtPayload>(token).exp).toBeUndefined();
  });

  test('A graph API token given an expiry expires then', async () => {
    const token = await signGraphApiToken(
      { orgRepo: orgRepoWithGraphTokenFeatures([]), jwtSecret: 'secret' },
      { ...input, expiresAt: 1_900_000_000 },
    );

    expect(decodeJWT<GraphApiKeyJwtPayload>(token).exp).toBe(1_900_000_000);
  });
});
