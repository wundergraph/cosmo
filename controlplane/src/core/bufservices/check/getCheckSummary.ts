import { create } from '@bufbuild/protobuf';
import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';

import {
  GetCheckSummaryRequest,
  GetCheckSummaryResponse,
  GetCheckSummaryResponse_AffectedGraphSchema,
  LintSeverity,
  type GetCheckSummaryResponse_AffectedGraph,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';

import { FederatedGraphRepository } from '../../repositories/FederatedGraphRepository.js';
import { NamespaceRepository } from '../../repositories/NamespaceRepository.js';
import { OperationsRepository } from '../../repositories/OperationsRepository.js';
import { ProposalRepository } from '../../repositories/ProposalRepository.js';
import { SchemaCheckRepository } from '../../repositories/SchemaCheckRepository.js';
import { SchemaGraphPruningRepository } from '../../repositories/SchemaGraphPruningRepository.js';
import { SchemaLintRepository } from '../../repositories/SchemaLintRepository.js';
import { SubgraphRepository } from '../../repositories/SubgraphRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError, isCheckSuccessful } from '../../util.js';
import { UnauthorizedError } from '../../errors/errors.js';
import type { PlainMessage } from '../../../types/index.js';

export function getCheckSummary(
  opts: RouterOptions,
  req: GetCheckSummaryRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetCheckSummaryResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetCheckSummaryResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const fedGraphRepo = new FederatedGraphRepository(logger, opts.db, authContext.organizationId);
    const subgraphRepo = new SubgraphRepository(logger, opts.db, authContext.organizationId);
    const schemaCheckRepo = new SchemaCheckRepository(opts.db);
    const schemaLintRepo = new SchemaLintRepository(opts.db);
    const schemaGraphPruningRepo = new SchemaGraphPruningRepository(opts.db);
    const namespaceRepo = new NamespaceRepository(opts.db, authContext.organizationId);
    const proposalRepo = new ProposalRepository(opts.db, authContext.organizationId);
    const operationsRepo = new OperationsRepository(opts.db, authContext.organizationId);

    const namespace = await namespaceRepo.byName(req.namespace);
    if (!namespace) {
      return {
        canOverrideCheckChanges: false,
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: `Namespace '${req.namespace}' not found`,
        },
        compositionErrors: [],
        compositionWarnings: [],
        changes: [],
        affectedGraphs: [],
        trafficCheckDays: 0,
        lintIssues: [],
        graphPruningIssues: [],
        isGraphPruningEnabled: false,
        isLintingEnabled: false,
        checkedSubgraphs: [],
        proposalMatches: [],
        isProposalsEnabled: false,
        composedSchemaBreakingChanges: [],
      };
    }

    const graph = await fedGraphRepo.byName(req.graphName, req.namespace);

    if (!graph) {
      return {
        canOverrideCheckChanges: false,
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Requested graph does not exist',
        },
        compositionErrors: [],
        compositionWarnings: [],
        changes: [],
        affectedGraphs: [],
        trafficCheckDays: 0,
        lintIssues: [],
        graphPruningIssues: [],
        isGraphPruningEnabled: false,
        isLintingEnabled: false,
        checkedSubgraphs: [],
        proposalMatches: [],
        composedSchemaBreakingChanges: [],
        isProposalsEnabled: false,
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
      namespaceId: namespace.id,
      schemaCheckRepo,
      operationsRepo,
    });

    if (!check || !checkDetails) {
      return {
        canOverrideCheckChanges: false,
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Requested check not found',
        },
        compositionErrors: [],
        compositionWarnings: [],
        changes: [],
        affectedGraphs: [],
        trafficCheckDays: 0,
        lintIssues: [],
        graphPruningIssues: [],
        isGraphPruningEnabled: false,
        isLintingEnabled: false,
        checkedSubgraphs: [],
        proposalMatches: [],
        isProposalsEnabled: false,
        composedSchemaBreakingChanges: [],
      };
    }

    const { trafficCheckDays } = await schemaCheckRepo.getFederatedGraphConfigForCheckId(req.checkId, graph.id);

    const lintIssues = await schemaLintRepo.getSchemaCheckLintIsssues({ schemaCheckId: req.checkId });
    const graphPruningIssues = await schemaGraphPruningRepo.getSchemaCheckGraphPruningIsssues({
      schemaCheckId: req.checkId,
      federatedGraphId: graph.id,
    });

    const currentAffectedGraph = check.affectedGraphs.find((ag) => ag.id === graph.id);
    if (!currentAffectedGraph) {
      return {
        canOverrideCheckChanges: false,
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Check not found for the current graph',
        },
        compositionErrors: [],
        compositionWarnings: [],
        changes: [],
        affectedGraphs: [],
        trafficCheckDays: 0,
        lintIssues: [],
        graphPruningIssues: [],
        isGraphPruningEnabled: false,
        isLintingEnabled: false,
        checkedSubgraphs: [],
        proposalMatches: [],
        isProposalsEnabled: false,
        composedSchemaBreakingChanges: [],
      };
    }

    const affectedGraphs: GetCheckSummaryResponse_AffectedGraph[] = [];

    const hasLintErrors = lintIssues.some((issue) => issue.severity === LintSeverity.error);
    let hasAffectedOperations = false;
    if (check.hasClientTraffic) {
      const affectedOperations = await schemaCheckRepo.getAffectedOperationsByCheckId({
        checkId: req.checkId,
        federatedGraphId: graph.id,
        limit: 1,
        offset: 0,
      });
      hasAffectedOperations = affectedOperations.length > 0;
    }

    const isLinkedTrafficCheckFailed = check.linkedChecks.some(
      (linkedCheck) => linkedCheck.hasClientTraffic && !linkedCheck.isForcedSuccess,
    );
    const isLinkedPruningCheckFailed = check.linkedChecks.some(
      (linkedCheck) => linkedCheck.hasGraphPruningErrors && !linkedCheck.isForcedSuccess,
    );

    const isBreaking =
      checkDetails.changes.some((change) => change.isBreaking) ||
      checkDetails.composedSchemaBreakingChanges.some((change) => change.isBreaking);

    affectedGraphs.push(
      create(GetCheckSummaryResponse_AffectedGraphSchema, {
        ...currentAffectedGraph,
        name: graph.name,
        isCheckSuccessful: isCheckSuccessful({
          isComposable: checkDetails.compositionErrors.length === 0,
          isBreaking,
          hasClientTraffic: hasAffectedOperations,
          hasLintErrors,
          hasGraphPruningErrors: graphPruningIssues.some((issue) => issue.severity === LintSeverity.error),
          clientTrafficCheckSkipped: check.clientTrafficCheckSkipped,
          hasProposalMatchError: check.proposalMatch === 'error',
          isLinkedTrafficCheckFailed,
          isLinkedPruningCheckFailed,
          checkExtensionDeliveryId: check.checkExtensionDeliveryId,
          checkExtensionErrorMessage: check.checkExtensionErrorMessage,
        }),
        isComposable: checkDetails.compositionErrors.length === 0,
        isBreaking,
        hasClientTraffic: hasAffectedOperations,
        hasLintErrors,
        hasGraphPruningErrors: graphPruningIssues.some((issue) => issue.severity === LintSeverity.error),
      }),
    );

    // checking if the checks for the other affected graphs are successful
    for (const ag of check.affectedGraphs) {
      if (ag.id === graph.id) {
        continue;
      }
      const fedGraph = await fedGraphRepo.byId(ag.id);
      if (!fedGraph) {
        continue;
      }
      const checkDetails = await subgraphRepo.checkDetails(req.checkId, fedGraph.targetId, {
        federatedGraphId: fedGraph.id,
        federatedGraphName: fedGraph.name,
        namespaceId: fedGraph.namespaceId,
        schemaCheckRepo,
        operationsRepo,
      });
      if (!checkDetails) {
        continue;
      }
      const graphPruningIssues = await schemaGraphPruningRepo.getSchemaCheckGraphPruningIsssues({
        schemaCheckId: req.checkId,
        federatedGraphId: fedGraph.id,
      });

      if (check.hasClientTraffic) {
        const affectedOperations = await schemaCheckRepo.getAffectedOperationsByCheckId({
          checkId: req.checkId,
          federatedGraphId: fedGraph.id,
          limit: 1,
          offset: 0,
        });
        hasAffectedOperations = affectedOperations.length > 0;
      }

      const isBreaking =
        checkDetails.changes.some((change) => change.isBreaking) ||
        checkDetails.composedSchemaBreakingChanges.some((change) => change.isBreaking);

      affectedGraphs.push(
        create(GetCheckSummaryResponse_AffectedGraphSchema, {
          ...ag,
          name: fedGraph.name,
          isCheckSuccessful: isCheckSuccessful({
            isComposable: checkDetails.compositionErrors.length === 0,
            isBreaking,
            hasClientTraffic: hasAffectedOperations,
            hasLintErrors,
            hasGraphPruningErrors: graphPruningIssues.some((issue) => issue.severity === LintSeverity.error),
            clientTrafficCheckSkipped: check.clientTrafficCheckSkipped,
            hasProposalMatchError: check.proposalMatch === 'error',
            isLinkedTrafficCheckFailed,
            isLinkedPruningCheckFailed,
            checkExtensionDeliveryId: check.checkExtensionDeliveryId,
            checkExtensionErrorMessage: check.checkExtensionErrorMessage,
          }),
          isComposable: checkDetails.compositionErrors.length === 0,
          isBreaking,
          hasClientTraffic: hasAffectedOperations,
          hasLintErrors,
          hasGraphPruningErrors: graphPruningIssues.some((issue) => issue.severity === LintSeverity.error),
        }),
      );
    }

    const proposal = await proposalRepo.getProposalByCheckId({ checkId: req.checkId });
    const proposalSchemaMatches = await proposalRepo.getProposalSchemaMatchesOfCheck({
      checkId: req.checkId,
      federatedGraphId: graph.id,
    });

    const checkedSubgraphTargets = await schemaCheckRepo.getCheckedSubgraphTargets({ checkId: check.id });

    return {
      canOverrideCheckChanges: authContext.rbac.canOverrideCheckChanges(graph, checkedSubgraphTargets),
      response: {
        code: EnumStatusCode.OK,
      },
      check,
      affectedGraphs,
      proposedSubgraphSchemaSDL: check.proposedSubgraphSchemaSDL,
      changes: checkDetails.changes,
      compositionErrors: checkDetails.compositionErrors,
      trafficCheckDays,
      lintIssues,
      graphPruningIssues,
      compositionWarnings: checkDetails.compositionWarnings,
      proposalId: proposal?.proposalId,
      proposalName: proposal?.proposalName,
      proposalMatches: proposalSchemaMatches,
      isProposalsEnabled: namespace.enableProposals,
      composedSchemaBreakingChanges: checkDetails.composedSchemaBreakingChanges,
    };
  });
}
