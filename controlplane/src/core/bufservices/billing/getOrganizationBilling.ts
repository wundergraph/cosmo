import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  GetOrganizationBillingRequest,
  GetOrganizationBillingResponse,
  GetOrganizationBillingResponse_FeatureSource,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { UnauthorizedError } from '../../errors/errors.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';
import type { PlainMessage } from '../../../types/index.js';
import type { EffectiveFeature } from '../../features.js';

const featureSources: Record<EffectiveFeature['source'], GetOrganizationBillingResponse_FeatureSource> = {
  override: GetOrganizationBillingResponse_FeatureSource.OVERRIDE,
  plan: GetOrganizationBillingResponse_FeatureSource.PLAN,
  default: GetOrganizationBillingResponse_FeatureSource.DEFAULT,
};

export function getOrganizationBilling(
  opts: RouterOptions,
  req: GetOrganizationBillingRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetOrganizationBillingResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetOrganizationBillingResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    // Staff of any role may read billing, so support can answer billing questions without admin rights. Unlike the
    // billing handlers that change a subscription, this one also serves deactivated organizations, so staff can
    // still report on them.
    if (!authContext.rbac.isOrganizationAdmin && !authContext.isActingAsStaff) {
      throw new UnauthorizedError();
    }

    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);
    const billing = await orgRepo.getBilling(authContext.organizationId);

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      plan: billing.plan,
      isBillDue: billing.isBillDue,
      subscription: billing.subscription
        ? {
            status: billing.subscription.status,
            trialEnd: billing.subscription.trialEnd?.toISOString(),
            currentPeriodStart: billing.subscription.currentPeriodStart.toISOString(),
            currentPeriodEnd: billing.subscription.currentPeriodEnd.toISOString(),
            cancelAtPeriodEnd: billing.subscription.cancelAtPeriodEnd,
            cancelAt: billing.subscription.cancelAt?.toISOString(),
            canceledAt: billing.subscription.canceledAt?.toISOString(),
          }
        : undefined,
      features: billing.features.map((feature) => ({
        id: feature.id,
        enabled: feature.enabled,
        limit: feature.limit,
        source: featureSources[feature.source],
      })),
    };
  });
}
