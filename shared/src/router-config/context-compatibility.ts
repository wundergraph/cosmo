import {
  getNamedType,
  GraphQLSchema,
  isEnumType,
  isInputObjectType,
  isListType,
  isNonNullType,
  isObjectType,
  isInterfaceType,
  Kind,
  parse,
  SelectionSetNode,
} from 'graphql';
import type { ContextArgument, ContextProvider } from '@wundergraph/cosmo-connect/dist/node/v1/node_pb';

// Routers of version 2 execute one direct scalar field from the nearest concrete provider.
export const CONTEXT_BASIC_ROUTER_COMPATIBILITY_VERSION = 2;
// Routers of version 3 add abstract providers, fragments, several bindings, nested leaf paths, field arguments,
// enums and leaf lists.
export const CONTEXT_APOLLO_ROUTER_COMPATIBILITY_VERSION = 3;
// Routers of version 4 add object projections into input object arguments, also in lists.
export const CONTEXT_PROJECTION_ROUTER_COMPATIBILITY_VERSION = 4;

function selectionVersion(selectionSet: SelectionSetNode): number {
  const [selection, ...otherSelections] = selectionSet.selections;
  const isDirectField =
    otherSelections.length === 0 &&
    selection.kind === Kind.FIELD &&
    !selection.arguments?.length &&
    !selection.selectionSet;
  return isDirectField ? CONTEXT_BASIC_ROUTER_COMPATIBILITY_VERSION : CONTEXT_APOLLO_ROUTER_COMPATIBILITY_VERSION;
}

function argumentVersion(argument: ContextArgument, schema: GraphQLSchema): number {
  const type = schema.getType(argument.typeName);
  if (!isObjectType(type) && !isInterfaceType(type)) {
    return CONTEXT_BASIC_ROUTER_COMPATIBILITY_VERSION;
  }
  const argumentType = type.getFields()[argument.fieldName]?.args.find(({ name }) => name === argument.argumentName)?.type;
  if (!argumentType) {
    return CONTEXT_BASIC_ROUTER_COMPATIBILITY_VERSION;
  }
  if (isInputObjectType(getNamedType(argumentType))) {
    return CONTEXT_PROJECTION_ROUTER_COMPATIBILITY_VERSION;
  }
  const nullableType = isNonNullType(argumentType) ? argumentType.ofType : argumentType;
  if (isListType(nullableType) || isEnumType(getNamedType(argumentType))) {
    return CONTEXT_APOLLO_ROUTER_COMPATIBILITY_VERSION;
  }
  return CONTEXT_BASIC_ROUTER_COMPATIBILITY_VERSION;
}

/**
 * Returns the lowest router compatibility version that executes the context metadata of one data source,
 * or 0 when the data source carries none.
 * Unknown argument coordinates keep the basic version; the router rejects them when it loads the config.
 */
export function contextRouterCompatibilityVersion(
  providers: ContextProvider[],
  contextArguments: ContextArgument[],
  schema: GraphQLSchema,
): number {
  if (providers.length === 0 && contextArguments.length === 0) {
    return 0;
  }
  let version = CONTEXT_BASIC_ROUTER_COMPATIBILITY_VERSION;
  const contextNames = new Set(providers.map(({ contextName }) => contextName));
  if (contextNames.size < providers.length || providers.some(({ provider }) => provider.case === 'abstract')) {
    version = CONTEXT_APOLLO_ROUTER_COMPATIBILITY_VERSION;
  }
  const coordinates = new Set<string>();
  for (const argument of contextArguments) {
    const coordinate = `${argument.typeName}.${argument.fieldName}`;
    if (coordinates.has(coordinate)) {
      version = Math.max(version, CONTEXT_APOLLO_ROUTER_COMPATIBILITY_VERSION);
    }
    coordinates.add(coordinate);
    const operation = parse(argument.contextSelection).definitions[0];
    if (operation.kind === Kind.OPERATION_DEFINITION) {
      version = Math.max(version, selectionVersion(operation.selectionSet));
    }
    version = Math.max(version, argumentVersion(argument, schema));
  }
  return version;
}
