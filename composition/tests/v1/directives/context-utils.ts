import { type GraphQLSchema, isObjectType, isInterfaceType, parse, validate } from 'graphql';
import { expect } from 'vitest';
import {
  type ConfigurationData,
  federateSubgraphs,
  federateSubgraphsContract,
  type FederationResult,
  type FederationSuccess,
  normalizeSubgraph,
  type NormalizationResult,
  type NormalizationSuccess,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  type SupportedRouterCompatibilityVersion,
} from '../../../src';
import { createSubgraph } from '../../utils/utils';

// Each compatibility version enables one context capability: 2 a direct scalar binding,
// 3 leaf lists and abstract bindings, 4 input objects. Version 1 rejects every binding.
// The literals keep these fixtures independent of the names that composition exports for the versions.
export const SCALAR_CONTEXT_VERSION = '2' as SupportedRouterCompatibilityVersion;
export const COMPATIBLE_CONTEXT_VERSION = '3' as SupportedRouterCompatibilityVersion;
export const PROJECTION_CONTEXT_VERSION = '4' as SupportedRouterCompatibilityVersion;

export { ROUTER_COMPATIBILITY_VERSION_ONE };

function subgraphsOf(sdlBySubgraphName: Record<string, string>) {
  return Object.entries(sdlBySubgraphName).map(([name, sdl]) => createSubgraph(name, sdl));
}

export function federateContext(
  sdlBySubgraphName: Record<string, string>,
  version: SupportedRouterCompatibilityVersion = SCALAR_CONTEXT_VERSION,
): FederationResult {
  return federateSubgraphs({ subgraphs: subgraphsOf(sdlBySubgraphName), version });
}

// Composes a contract that excludes the fields tagged "internal".
export function federateContextContract(
  sdlBySubgraphName: Record<string, string>,
  version: SupportedRouterCompatibilityVersion = SCALAR_CONTEXT_VERSION,
): FederationResult {
  return federateSubgraphsContract({
    contractTagOptions: { tagNamesToExclude: new Set(['internal']), tagNamesToInclude: new Set() },
    subgraphs: subgraphsOf(sdlBySubgraphName),
    version,
  });
}

export function normalizeContext(
  sdl: string,
  version: SupportedRouterCompatibilityVersion = SCALAR_CONTEXT_VERSION,
  subgraphName = 'a',
): NormalizationResult {
  return normalizeSubgraph({ document: parse(sdl), subgraphName, version });
}

type Result = FederationResult | NormalizationResult;

export function expectSuccess<T extends Result>(result: T): Extract<T, { success: true }> {
  if (!result.success) {
    expect.fail(`expected success, got:\n${result.errors.map((error) => error.message).join('\n')}`);
  }
  return result as Extract<T, { success: true }>;
}

// Each expected error is a list of fragments that one message must contain.
// The fragments fix the coordinates and the subject of a diagnostic, and leave its wording free.
export function expectErrors(result: Result, expected: Array<Array<string>>) {
  expect(result.success, 'expected a failure').toBe(false);
  if (result.success) {
    return;
  }
  const messages = result.errors.map((error) => error.message);
  for (const fragments of expected) {
    expect(
      messages.some((message) => fragments.every((fragment) => message.includes(fragment))),
      `no error contains ${JSON.stringify(fragments)}; errors:\n${messages.join('\n')}`,
    ).toBe(true);
  }
  expect(messages, `unexpected error count; errors:\n${messages.join('\n')}`).toHaveLength(expected.length);
}

export function configurationData(
  result: FederationSuccess | NormalizationSuccess,
  typeName: string,
  subgraphName = 'a',
): ConfigurationData | undefined {
  if ('configurationDataByTypeName' in result) {
    return result.configurationDataByTypeName.get(typeName);
  }
  return result.subgraphConfigBySubgraphName.get(subgraphName)?.configurationDataByTypeName.get(typeName);
}

// Returns the context records of every configuration entry of one subgraph.
export function contextRecords(result: FederationSuccess, subgraphName = 'a') {
  const providers: Array<unknown> = [];
  const contextArguments: Array<unknown> = [];
  for (const data of result.subgraphConfigBySubgraphName.get(subgraphName)?.configurationDataByTypeName.values() ??
    []) {
    providers.push(...(data.contextProviders ?? []));
    contextArguments.push(...(data.contextArguments ?? []));
  }
  return { providers, contextArguments };
}

export function argumentNames(schema: GraphQLSchema, typeName: string, fieldName: string): Array<string> {
  const type = schema.getType(typeName);
  if (!isObjectType(type) && !isInterfaceType(type)) {
    throw new Error(`"${typeName}" is not a composite output type.`);
  }
  return type.getFields()[fieldName].args.map((argument) => argument.name);
}

export function operationErrors(schema: GraphQLSchema, operation: string): Array<string> {
  return validate(schema, parse(operation)).map((error) => error.message);
}
