import { isBefore, parseJSON, startOfDay } from 'date-fns';
import type { Organization } from '@/components/app-provider';
import { COSMO_AI_TERMS_OF_SERVICE_REVISION_DATE } from '@/components/settings/ai/cosmo-ai-terms-of-service';

export type AiFeatureId = 'ai' | 'prompt-to-query';

/**
 * Whether the organization has accepted the current revision of the terms for the feature. An acceptance made
 * before the terms were last revised no longer counts.
 */
export function hasAcceptedFeatureTerms(
  organization: Pick<Organization, 'acceptedFeatureTerms'>,
  featureId: AiFeatureId,
): boolean {
  const acceptance = organization.acceptedFeatureTerms.find((aft) => aft.featureId === featureId);
  if (!acceptance?.lastAcceptedAt) {
    return false;
  }

  try {
    const acceptedOn = startOfDay(parseJSON(acceptance.lastAcceptedAt));
    return !isNaN(acceptedOn.getTime()) && !isBefore(acceptedOn, COSMO_AI_TERMS_OF_SERVICE_REVISION_DATE);
  } catch {
    return false;
  }
}

/**
 * How the organization can use Prompt-to-Query:
 * - `available`: the feature is enabled for it, and it has accepted the current terms for it.
 * - `terms-not-accepted`: the feature is enabled for it, but an administrator has yet to accept the current terms.
 * - `unavailable`: the feature is not enabled for it.
 */
export type PromptToQueryAccess = 'available' | 'terms-not-accepted' | 'unavailable';

export function promptToQueryAccess(
  organization: Pick<Organization, 'features' | 'acceptedFeatureTerms'>,
): PromptToQueryAccess {
  if (!organization.features.find((f) => f.id === 'prompt-to-query')?.enabled) {
    return 'unavailable';
  }

  return hasAcceptedFeatureTerms(organization, 'prompt-to-query') ? 'available' : 'terms-not-accepted';
}
