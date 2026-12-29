import { OverrideChange } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { SchemaCheckRepository } from '../../repositories/SchemaCheckRepository.js';
import { SubgraphRepository } from '../../repositories/SubgraphRepository.js';
import { UnauthorizedError } from '../../errors/errors.js';
import type { AuthContext, FederatedGraphDTO, PlainMessage } from '../../../types/index.js';

/**
 * Returns `undefined` when the check does not belong to the federated graph, and throws an `UnauthorizedError` when
 * the user may not override its changes or force it to succeed.
 */
export async function findCheckToOverride({
  subgraphRepo,
  schemaCheckRepo,
  authContext,
  graph,
  checkId,
}: {
  subgraphRepo: SubgraphRepository;
  schemaCheckRepo: SchemaCheckRepository;
  authContext: AuthContext;
  graph: FederatedGraphDTO;
  checkId: string;
}) {
  const check = await subgraphRepo.checkById({
    id: checkId,
    federatedGraphTargetId: graph.targetId,
    federatedGraphId: graph.id,
  });
  if (!check || !check.affectedGraphs.some((ag) => ag.id === graph.id)) {
    return undefined;
  }

  const checkedSubgraphs = await schemaCheckRepo.getCheckedSubgraphTargets({ checkId: check.id });
  if (!authContext.rbac.canOverrideCheckChanges(graph, checkedSubgraphs)) {
    throw new UnauthorizedError();
  }

  return check;
}

/**
 * Overrides are stored per namespace, so a check approver who is not granted the graph's whole namespace may only
 * override the changes that the given check reports for the given operation.
 */
export async function canOverrideOperationChanges({
  subgraphRepo,
  schemaCheckRepo,
  authContext,
  graph,
  checkId,
  operationHash,
  changes,
}: {
  subgraphRepo: SubgraphRepository;
  schemaCheckRepo: SchemaCheckRepository;
  authContext: AuthContext;
  graph: FederatedGraphDTO;
  checkId?: string;
  operationHash: string;
  changes: PlainMessage<OverrideChange>[];
}) {
  if (authContext.rbac.canManageOverrides(graph)) {
    return true;
  }

  if (!checkId) {
    return false;
  }

  const check = await findCheckToOverride({ subgraphRepo, schemaCheckRepo, authContext, graph, checkId });
  if (!check) {
    return false;
  }

  const checkChanges = await schemaCheckRepo.getBreakingChangesOfOperation({
    checkId: check.id,
    operationHash,
  });

  return changes.every((change) =>
    checkChanges.some(({ changeType, path }) => changeType === change.changeType && path === change.path),
  );
}
