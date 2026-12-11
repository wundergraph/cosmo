import { type FederationResult, type FederationResultWithContracts } from './types/types';
import {
  federateSubgraphs as federateSubgraphsV1,
  federateSubgraphsContract as federateSubgraphsContractV1,
  federateSubgraphsWithContracts as federateSubgraphsWithContractsV1,
} from '../v1/federation/federation-factory';
import { ROUTER_COMPATIBILITY_VERSION_ONE } from '../router-compatibility-version/router-compatibility-version';
import {
  type FederateSubgraphsContractParams,
  type FederateSubgraphsParams,
  type FederateSubgraphsWithContractsParams,
} from './types/params';

export function federateSubgraphs({
  options,
  subgraphs,
  version = ROUTER_COMPATIBILITY_VERSION_ONE,
}: FederateSubgraphsParams): FederationResult {
  return federateSubgraphsV1({ options, subgraphs, version });
}

// the flow when publishing a subgraph that also has contracts
export function federateSubgraphsWithContracts({
  options,
  subgraphs,
  tagOptionsByContractName,
  version = ROUTER_COMPATIBILITY_VERSION_ONE,
}: FederateSubgraphsWithContractsParams): FederationResultWithContracts {
  return federateSubgraphsWithContractsV1({ options, subgraphs, tagOptionsByContractName, version });
}

export function federateSubgraphsContract({
  contractTagOptions,
  options,
  subgraphs,
  version = ROUTER_COMPATIBILITY_VERSION_ONE,
}: FederateSubgraphsContractParams): FederationResult {
  return federateSubgraphsContractV1({ contractTagOptions, options, subgraphs, version });
}
