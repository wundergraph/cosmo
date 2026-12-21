import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  Feature,
  UpdateFeatureSettingsRequest,
  UpdateFeatureSettingsResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { PlainMessage, FeatureIds } from '../../../types/index.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';
import { FeatureNotInPlanError, UnauthorizedError } from '../../errors/errors.js';

/** The features an organization admin can switch on and off, and whether each must be offered by the plan. */
const switchableFeatures: Partial<Record<Feature, { id: FeatureIds; requiresPlan: boolean }>> = {
  [Feature.rbac]: { id: 'rbac', requiresPlan: true },
  [Feature.ai]: { id: 'ai', requiresPlan: false },
  [Feature.scim]: { id: 'scim', requiresPlan: true },
  [Feature.promptToQuery]: { id: 'prompt-to-query', requiresPlan: true },
};

export function updateFeatureSettings(
  opts: RouterOptions,
  req: UpdateFeatureSettingsRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<UpdateFeatureSettingsResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<UpdateFeatureSettingsResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);
    if (authContext.organizationDeactivated || !authContext.rbac.isOrganizationAdmin) {
      throw new UnauthorizedError();
    }

    const feature = switchableFeatures[req.featureId];
    if (!feature) {
      throw new Error(`Feature doesnt exist`);
    }

    if (feature.requiresPlan && !authContext.isActingAsStaff) {
      const { source } = await orgRepo.getEffectiveFeature({
        organizationId: authContext.organizationId,
        featureId: feature.id,
      });
      if (source !== 'plan' && source !== 'override') {
        throw new FeatureNotInPlanError();
      }
    }

    await orgRepo.updateFeature({
      organizationId: authContext.organizationId,
      id: feature.id,
      enabled: req.enable,
    });

    return {
      response: {
        code: EnumStatusCode.OK,
      },
    };
  });
}
