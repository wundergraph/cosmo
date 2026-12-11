import {
  normalizeSubgraph as normalizeSubgraphV1,
  normalizeSubgraphFromString as normalizeSubgraphFromStringV1,
} from '../v1/normalization/normalization-factory';
import { ROUTER_COMPATIBILITY_VERSION_ONE } from '../router-compatibility-version/router-compatibility-version';
import { type NormalizationResult } from './types';
import { type NormalizeSubgraphFromStringParams, type NormalizeSubgraphParams } from './params';

export function normalizeSubgraphFromString({
  noLocation = true,
  options,
  sdlString,
  version = ROUTER_COMPATIBILITY_VERSION_ONE,
}: NormalizeSubgraphFromStringParams): NormalizationResult {
  return normalizeSubgraphFromStringV1({ noLocation, options, sdlString, version });
}

export function normalizeSubgraph({
  document,
  internalGraph,
  options,
  subgraphName,
  version = ROUTER_COMPATIBILITY_VERSION_ONE,
}: NormalizeSubgraphParams): NormalizationResult {
  return normalizeSubgraphV1({ document, internalGraph, options, subgraphName, version });
}
