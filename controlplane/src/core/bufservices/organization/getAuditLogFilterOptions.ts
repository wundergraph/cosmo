import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  GetAuditLogFilterOptionsRequest,
  GetAuditLogFilterOptionsResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { AuditLogRepository } from '../../repositories/AuditLogRepository.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError, validateDateRanges } from '../../util.js';
import { UnauthorizedError } from '../../errors/errors.js';
import type { PlainMessage } from '../../../types/index.js';

export function getAuditLogFilterOptions(
  opts: RouterOptions,
  req: GetAuditLogFilterOptionsRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetAuditLogFilterOptionsResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetAuditLogFilterOptionsResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const orgRepo = new OrganizationRepository(logger, opts.db);
    const auditLogRepo = new AuditLogRepository(opts.db);

    if (!authContext.rbac.isOrganizationAdmin) {
      throw new UnauthorizedError();
    }

    const analyticsRetention = await orgRepo.getEffectiveFeature({
      organizationId: authContext.organizationId,
      featureId: 'analytics-retention',
    });

    const { dateRange } = validateDateRanges({
      limit: analyticsRetention.limit,
      dateRange: {
        start: req.startDate,
        end: req.endDate,
      },
    });

    if (!dateRange) {
      return {
        response: {
          code: EnumStatusCode.ERR,
          details: 'Invalid date range',
        },
        people: [],
        agentNames: [],
      };
    }

    const options = await auditLogRepo.getFilterOptions({
      organizationId: authContext.organizationId,
      startDate: dateRange.start,
      endDate: dateRange.end,
      hasHub: opts.hasHub,
    });

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      ...options,
    };
  });
}
