import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  UpsertPromptToQueryAllotmentRequest,
  UpsertPromptToQueryAllotmentResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import type { PlainMessage } from '../../../types/index.js';
import {
  allotmentSchema,
  PromptToQueryAllotmentRepository,
} from '../../repositories/PromptToQueryAllotmentRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';
import { auditActorType, AuditLogRepository } from '../../repositories/AuditLogRepository.js';
import { UnauthorizedError } from '../../errors/errors.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';

export function upsertPromptToQueryAllotment(
  opts: RouterOptions,
  req: UpsertPromptToQueryAllotmentRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<UpsertPromptToQueryAllotmentResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<UpsertPromptToQueryAllotmentResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);
    if (authContext.organizationDeactivated || !authContext.rbac.isOrganizationAdmin) {
      throw new UnauthorizedError();
    }

    const allotmentParams = allotmentSchema.safeParse(req);
    if (!allotmentParams.success) {
      return {
        response: {
          code: EnumStatusCode.ERR_BAD_REQUEST,
          details: allotmentParams.error.issues[0]?.message,
        },
        created: false,
      };
    }

    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);

    const org = await orgRepo.byId(authContext.organizationId);
    if (!org) {
      return {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Organization not found.',
        },
        created: false,
      };
    }

    const feature = await orgRepo.getEffectiveFeature({ organizationId: org.id, featureId: 'prompt-to-query' });
    if (!feature.enabled) {
      return {
        response: {
          code: EnumStatusCode.ERR_UPGRADE_PLAN,
          details: `Prompt-to-Query feature is not enabled for this organization.`,
        },
        created: false,
      };
    }

    const orgMember = await orgRepo.getOrganizationMember({
      organizationID: authContext.organizationId,
      userID: req.orgMemberUserId,
    });

    if (!orgMember) {
      return {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'The user is not a member of this organization.',
        },
        created: false,
      };
    }

    return opts.db.transaction(async (tx) => {
      const ptqAllotmentRepo = new PromptToQueryAllotmentRepository(
        logger,
        tx,
        org.id,
        opts.lockAdapter,
        opts.billingDefaultPlanId,
      );
      const result = await ptqAllotmentRepo.upsertMemberAllotment({
        organizationMemberId: orgMember.orgMemberID,
        limit: allotmentParams.data.limit,
        resetWindowSeconds: allotmentParams.data.resetWindowSeconds,
      });

      await new AuditLogRepository(tx).addAuditLog({
        organizationId: authContext.organizationId,
        organizationSlug: authContext.organizationSlug,
        auditAction: result.created ? `prompt_to_query_allotment.created` : `prompt_to_query_allotment.updated`,
        action: result.created ? 'created' : 'updated',
        auditableType: 'prompt_to_query_allotment',
        auditableDisplayName: orgMember.email,
        actorId: authContext.userId,
        actorDisplayName: authContext.userDisplayName,
        actorType: auditActorType(authContext),
        apiKeyName: authContext.apiKeyName,
      });

      return { response: { code: EnumStatusCode.OK }, created: result.created };
    });
  });
}
