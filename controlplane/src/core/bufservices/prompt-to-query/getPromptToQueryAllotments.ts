import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  GetPromptToQueryAllotmentsRequest,
  GetPromptToQueryAllotmentsResponse,
  PromptToQueryAllotment,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import type { PlainMessage } from '../../../types/index.js';
import {
  organizationResetWindowSeconds,
  PromptToQueryAllotmentRepository,
  WindowUsage,
} from '../../repositories/PromptToQueryAllotmentRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';
import { UnauthorizedError } from '../../errors/errors.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';

const defaultPageSize = 10;
const maxPageSize = 50;

function toAllotmentMessage({
  limit,
  resetWindowSeconds,
  used,
  resetsAt,
}: { limit: number; resetWindowSeconds: number } & WindowUsage): PlainMessage<PromptToQueryAllotment> {
  return {
    limit,
    resetWindowSeconds,
    used,
    resetsAt: resetsAt?.toISOString(),
  };
}

export function getPromptToQueryAllotments(
  opts: RouterOptions,
  req: GetPromptToQueryAllotmentsRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetPromptToQueryAllotmentsResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetPromptToQueryAllotmentsResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);
    if (!authContext.rbac.isOrganizationAdmin) {
      throw new UnauthorizedError();
    }

    const { organizationId } = authContext;
    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);
    const feature = await orgRepo.getEffectiveFeature({ organizationId, featureId: 'prompt-to-query' });
    if (!feature.enabled) {
      return {
        response: {
          code: EnumStatusCode.ERR_UPGRADE_PLAN,
          details: 'Prompt-to-Query feature is not enabled for this organization.',
        },
        members: [],
        totalCount: 0,
      };
    }

    const ptqAllotmentRepo = new PromptToQueryAllotmentRepository(
      logger,
      opts.db,
      organizationId,
      opts.lockAdapter,
      opts.billingDefaultPlanId,
    );

    const [members, totalCount, organizationUsage] = await Promise.all([
      ptqAllotmentRepo.listMemberAllotments({
        offset: Math.max(req.pagination?.offset ?? 0, 0),
        limit: Math.min(Math.max(req.pagination?.limit || defaultPageSize, 1), maxPageSize),
        search: req.search,
      }),
      orgRepo.memberCount(organizationId, req.search),
      ptqAllotmentRepo.getOrganizationUsage(),
    ]);

    return {
      response: { code: EnumStatusCode.OK },
      members: members.map(({ userId, email, active, allotment }) => ({
        orgMemberUserId: userId,
        email,
        active,
        allotment: allotment && toAllotmentMessage(allotment),
      })),
      totalCount,
      organizationAllotment:
        typeof feature.limit === 'number'
          ? toAllotmentMessage({
              limit: feature.limit,
              resetWindowSeconds: organizationResetWindowSeconds,
              ...organizationUsage,
            })
          : undefined,
    };
  });
}
