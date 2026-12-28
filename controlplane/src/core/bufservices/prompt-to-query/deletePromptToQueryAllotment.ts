import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  DeletePromptToQueryAllotmentRequest,
  DeletePromptToQueryAllotmentResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import type { PlainMessage } from '../../../types/index.js';
import { PromptToQueryAllotmentRepository } from '../../repositories/PromptToQueryAllotmentRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';
import { auditActorType, AuditLogRepository } from '../../repositories/AuditLogRepository.js';
import { UnauthorizedError } from '../../errors/errors.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';

export function deletePromptToQueryAllotment(
  opts: RouterOptions,
  req: DeletePromptToQueryAllotmentRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<DeletePromptToQueryAllotmentResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<DeletePromptToQueryAllotmentResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);
    if (authContext.organizationDeactivated || !authContext.rbac.isOrganizationAdmin) {
      throw new UnauthorizedError();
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
          details: 'User is not a part of this organization.',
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
      if (!(await ptqAllotmentRepo.deleteMemberAllotment(orgMember.orgMemberID))) {
        return {
          response: {
            code: EnumStatusCode.ERR_NOT_FOUND,
            details: 'Allotment not found.',
          },
        };
      }

      await new AuditLogRepository(tx).addAuditLog({
        organizationId: authContext.organizationId,
        organizationSlug: authContext.organizationSlug,
        auditAction: `prompt_to_query_allotment.deleted`,
        action: 'deleted',
        auditableType: 'prompt_to_query_allotment',
        auditableDisplayName: orgMember.email,
        actorId: authContext.userId,
        actorDisplayName: authContext.userDisplayName,
        actorType: auditActorType(authContext),
        apiKeyName: authContext.apiKeyName,
      });

      return { response: { code: EnumStatusCode.OK } };
    });
  });
}
