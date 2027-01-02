import {
  LintSeverity,
  type CompositionError,
  type CompositionWarning,
  type FederatedGraphSchemaChange,
  type GraphPruningIssue,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import type { PlainMessage } from '../../types/index.js';
import type { RBACEvaluator } from './RBACEvaluator.js';
import { collectOperationUsageStats, type InspectorOperationResult } from './SchemaUsageTrafficInspector.js';

type OfGraph<Result> = Result & { federatedGraphId: string };

export type ResultsOfGraphs = {
  compositionErrors: OfGraph<PlainMessage<CompositionError>>[];
  compositionWarnings: OfGraph<PlainMessage<CompositionWarning>>[];
  composedSchemaBreakingChanges: OfGraph<PlainMessage<FederatedGraphSchemaChange>>[];
  graphPruneErrors: OfGraph<PlainMessage<GraphPruningIssue>>[];
  graphPruneWarnings: OfGraph<PlainMessage<GraphPruningIssue>>[];
  operationsByGraphId: Map<string, InspectorOperationResult[]>;
};

export function hideUnreadableGraphs(
  rbac: RBACEvaluator,
  graphs: { id: string; targetId: string; namespaceId: string }[],
  results: ResultsOfGraphs,
) {
  const readableIds = new Set(graphs.filter((graph) => rbac.hasFederatedGraphReadAccess(graph)).map(({ id }) => id));
  const readable = <Result>(all: OfGraph<Result>[]): Result[] =>
    all.filter((result) => readableIds.has(result.federatedGraphId));
  const readableAndOne = <Result>(all: OfGraph<Result>[], withoutName: Result): Result[] => {
    const shown = readable(all);
    return shown.length < all.length ? [...shown, withoutName] : shown;
  };

  const operations = [...results.operationsByGraphId];
  const operationUsageStats = collectOperationUsageStats(
    operations.flatMap(([graphId, ofGraph]) => (readableIds.has(graphId) ? ofGraph : [])),
  );
  const isAnotherGraphHit = operations.some(
    ([graphId, ofGraph]) => !readableIds.has(graphId) && ofGraph.some((operation) => !operation.isSafeOverride),
  );

  return {
    compositionErrors: readableAndOne<PlainMessage<CompositionError>>(results.compositionErrors, {
      message: 'Another graph that uses a subgraph of this proposal does not compose with it.',
      federatedGraphName: '',
      namespace: '',
      featureFlag: '',
    }),
    compositionWarnings: readable<PlainMessage<CompositionWarning>>(results.compositionWarnings),
    composedSchemaBreakingChanges: readableAndOne<PlainMessage<FederatedGraphSchemaChange>>(
      results.composedSchemaBreakingChanges,
      {
        message: 'This proposal breaks the schema of another graph that uses a subgraph of it.',
        changeType: '',
        path: '',
        isBreaking: true,
        federatedGraphName: '',
        featureFlag: '',
      },
    ),
    graphPruneErrors: readableAndOne<PlainMessage<GraphPruningIssue>>(results.graphPruneErrors, {
      graphPruningRuleType: '',
      severity: LintSeverity.error,
      fieldPath: '',
      message: 'This proposal breaks a graph pruning rule in another graph that uses a subgraph of it.',
      federatedGraphName: '',
    }),
    graphPruneWarnings: readable<PlainMessage<GraphPruningIssue>>(results.graphPruneWarnings),
    operationUsageStats: {
      ...operationUsageStats,
      totalOperations: operationUsageStats.totalOperations + (isAnotherGraphHit ? 1 : 0),
    },
  };
}
