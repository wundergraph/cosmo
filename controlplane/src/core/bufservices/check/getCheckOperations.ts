import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  GetCheckOperationsRequest,
  GetCheckOperationsResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { FederatedGraphRepository } from '../../repositories/FederatedGraphRepository.js';
import { OperationsRepository } from '../../repositories/OperationsRepository.js';
import { SchemaCheckRepository } from '../../repositories/SchemaCheckRepository.js';
import { SubgraphRepository } from '../../repositories/SubgraphRepository.js';
import type { RouterOptions } from '../../routes.js';
import { clamp, enrichLogger, getLogger, handleError } from '../../util.js';
import { UnauthorizedError } from '../../errors/errors.js';
import type { PlainMessage } from '../../../types/index.js';

export function getCheckOperations(
  opts: RouterOptions,
  req: GetCheckOperationsRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetCheckOperationsResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetCheckOperationsResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const fedGraphRepo = new FederatedGraphRepository(logger, opts.db, authContext.organizationId);
    const subgraphRepo = new SubgraphRepository(logger, opts.db, authContext.organizationId);
    const schemaCheckRepo = new SchemaCheckRepository(opts.db);
    const operationsRepo = new OperationsRepository(opts.db, authContext.organizationId);

    const graph = await fedGraphRepo.byName(req.graphName, req.namespace);

    if (!graph) {
      return {
        canOverrideCheckChanges: false,
        canIgnoreOperations: false,
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Requested graph does not exist',
        },
        operations: [],
        trafficCheckDays: 0,
        createdAt: '',
        clientTrafficCheckSkipped: false,
        totalOperationsCount: 0,
        doAllOperationsHaveIgnoreAllOverride: false,
        doAllOperationsHaveAllTheirChangesMarkedSafe: false,
      };
    }

    if (!authContext.rbac.hasFederatedGraphReadAccess(graph)) {
      throw new UnauthorizedError();
    }

    const check = await subgraphRepo.checkById({
      id: req.checkId,
      federatedGraphTargetId: graph.targetId,
      federatedGraphId: graph.id,
    });
    const checkDetails = await subgraphRepo.checkDetails(req.checkId, graph.targetId, {
      federatedGraphId: graph.id,
      federatedGraphName: graph.name,
      namespaceId: graph.namespaceId,
      schemaCheckRepo,
      operationsRepo,
    });

    if (!check || !checkDetails) {
      return {
        canOverrideCheckChanges: false,
        canIgnoreOperations: false,
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Requested check not found',
        },
        operations: [],
        trafficCheckDays: 0,
        createdAt: '',
        clientTrafficCheckSkipped: false,
        totalOperationsCount: 0,
        doAllOperationsHaveIgnoreAllOverride: false,
        doAllOperationsHaveAllTheirChangesMarkedSafe: false,
      };
    }

    // default to 10 if no limit is provided
    req.limit = clamp(req.limit || 10, 1, 200);
    req.offset = clamp(req.offset || 0, 0, 500_000);

    const affectedOperations = await schemaCheckRepo.getAffectedOperationsByCheckId({
      checkId: req.checkId,
      federatedGraphId: graph.id,
      limit: req.limit,
      offset: req.offset,
      search: req.search,
    });

    const { trafficCheckDays } = await schemaCheckRepo.getFederatedGraphConfigForCheckId(req.checkId, graph.id);

    const overrides = await operationsRepo.getChangeOverrides({
      namespaceId: graph.namespaceId,
    });

    const ignoreAllOverrides = await operationsRepo.getIgnoreAllOverrides({
      namespaceId: graph.namespaceId,
    });

    const affectedOperationsCount = await schemaCheckRepo.getAffectedOperationsCountByCheckId({
      checkId: req.checkId,
      federatedGraphId: graph.id,
      search: req.search,
    });

    const { doAllOperationsHaveIgnoreAllOverride, doAllOperationsHaveAllTheirChangesMarkedSafe } =
      await operationsRepo.getOperationOverrideStatusOfCheck({
        checkId: req.checkId,
        federatedGraphId: graph.id,
        checkDetails,
        overrides,
        ignoreAllOverrides,
      });

    const checkedSubgraphTargets = await schemaCheckRepo.getCheckedSubgraphTargets({ checkId: check.id });

    return {
      canOverrideCheckChanges: authContext.rbac.canOverrideCheckChanges(graph, checkedSubgraphTargets),
      canIgnoreOperations: authContext.rbac.canManageOverrides(graph),
      response: {
        code: EnumStatusCode.OK,
      },
      operations: affectedOperations.map((operation) => ({
        ...operation,
        impactingChanges: [...checkDetails.changes, ...checkDetails.composedSchemaBreakingChanges]
          .filter(({ id }) => operation.schemaChangeIds.includes(id))
          .map((c) => ({
            ...c,
            hasOverride: overrides.some(
              (o) => o.hash === operation.hash && o.changeType === c.changeType && o.path === c.path,
            ),
          })),
        hasIgnoreAllOverride: ignoreAllOverrides.some((io) => io.hash === operation.hash),
      })),
      trafficCheckDays,
      createdAt: check.timestamp,
      clientTrafficCheckSkipped: check.clientTrafficCheckSkipped || false,
      totalOperationsCount: affectedOperationsCount,
      doAllOperationsHaveIgnoreAllOverride,
      doAllOperationsHaveAllTheirChangesMarkedSafe,
    };
  });
}
