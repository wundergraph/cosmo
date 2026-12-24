import { HandlerContext } from '@connectrpc/connect';
import { z } from 'zod';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  AuditLog,
  GetAuditLogsRequest,
  GetAuditLogsResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { AuditLogRepository } from '../../repositories/AuditLogRepository.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';
import type { RouterOptions } from '../../routes.js';
import { clamp, enrichLogger, getLogger, handleError, validateDateRanges } from '../../util.js';
import { UnauthorizedError } from '../../errors/errors.js';
import type { PlainMessage } from '../../../types/index.js';

export function getAuditLogs(
  opts: RouterOptions,
  req: GetAuditLogsRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetAuditLogsResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetAuditLogsResponse>>(ctx, logger, async () => {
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
        logs: [],
        count: 0,
      };
    }

    if (req.actorId && !z.guid().safeParse(req.actorId).success) {
      return {
        response: {
          code: EnumStatusCode.ERR,
          details: 'Invalid actor ID',
        },
        logs: [],
        count: 0,
      };
    }

    // default to 10 if no limit is provided
    req.limit = clamp(req.limit || 10, 1, 50);
    req.offset = clamp(req.offset || 0, 0, 500_000);

    const filter = {
      organizationId: authContext.organizationId,
      startDate: dateRange.start,
      endDate: dateRange.end,
      actorId: req.actorId,
      agentName: req.agentName,
      hasHub: opts.hasHub,
    };

    const auditLogs = await auditLogRepo.getAuditLogs({ ...filter, limit: req.limit, offset: req.offset });
    const auditLogsCount = await auditLogRepo.getAuditLogsCount(filter);

    const logs = auditLogs.map((log) => ({
      actorDisplayName: log.actorDisplayName ?? '',
      actorType: log.actorType ?? '',
      apiKeyName: log.apiKeyName ?? '',
      auditAction: log.auditAction,
      createdAt: log.createdAt.toISOString(),
      auditableDisplayName: log.auditableDisplayName ?? '',
      targetType: log.targetType ?? '',
      action: log.action,
      targetDisplayName: log.targetDisplayName ?? '',
      id: log.id,
      targetNamespaceDisplayName: log.targetNamespaceDisplayName ?? '',
      targetNamespaceId: log.targetNamespaceId ?? '',
      agentName: log.agentName ?? undefined,
      occurredAt: log.occurredAt?.toISOString(),
    }));

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      logs,
      count: auditLogsCount,
    };
  });
}
