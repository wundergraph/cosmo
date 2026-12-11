import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  GetGraphMetricsHealthRequest,
  GetGraphMetricsHealthResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { FederatedGraphRepository } from '../../repositories/FederatedGraphRepository.js';
import { MetricsRepository } from '../../repositories/analytics/MetricsRepository.js';
import type { RouterOptions } from '../../routes.js';
import { UnauthorizedError } from '../../errors/errors.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';
import type { PlainMessage } from '../../../types/index.js';

export function getGraphMetricsHealth(
  opts: RouterOptions,
  req: GetGraphMetricsHealthRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetGraphMetricsHealthResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetGraphMetricsHealthResponse>>(ctx, logger, async () => {
    if (!opts.chClient) {
      return {
        response: {
          code: EnumStatusCode.ERR_ANALYTICS_DISABLED,
        },
        sendsCumulativeMetrics: false,
      };
    }
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const fedGraphRepo = new FederatedGraphRepository(logger, opts.db, authContext.organizationId);
    const graph = await fedGraphRepo.byName(req.federatedGraphName, req.namespace);
    if (!graph) {
      return {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: `Federated graph '${req.federatedGraphName}' not found`,
        },
        sendsCumulativeMetrics: false,
      };
    }

    if (!authContext.rbac.hasFederatedGraphReadAccess(graph)) {
      throw new UnauthorizedError();
    }

    const metricsRepo = new MetricsRepository(opts.chClient);
    const cumulativeMetricsLastSeenAt = await metricsRepo.getCumulativeMetricsLastSeenAt({
      organizationId: authContext.organizationId,
      graphId: graph.id,
    });

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      sendsCumulativeMetrics: cumulativeMetricsLastSeenAt !== undefined,
      cumulativeMetricsLastSeenAt: cumulativeMetricsLastSeenAt?.toISOString(),
    };
  });
}
