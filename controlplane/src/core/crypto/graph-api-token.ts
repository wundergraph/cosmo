import type { GraphApiKeyJwtPayload } from '../../types/index.js';
import type { OrganizationRepository } from '../repositories/OrganizationRepository.js';
import { audiences, signJwtHS256 } from './jwt.js';

/**
 * Signs a token that lets a router fetch the given federated graph's config. It carries the organization's enabled
 * graph token features, which the router reads from the token.
 */
export async function signGraphApiToken(
  deps: { orgRepo: OrganizationRepository; jwtSecret: string },
  input: { userId: string; organizationId: string; federatedGraphId: string; expiresAt?: number },
): Promise<string> {
  const features = await deps.orgRepo.getOrganizationGraphTokenFeatures(input.organizationId);

  return signJwtHS256<GraphApiKeyJwtPayload>({
    secret: deps.jwtSecret,
    token: {
      iss: input.userId,
      federated_graph_id: input.federatedGraphId,
      aud: audiences.cosmoGraphKey, // to distinguish from other tokens
      organization_id: input.organizationId,
      exp: input.expiresAt,
      features: features.length > 0 ? features : undefined,
    },
  });
}
