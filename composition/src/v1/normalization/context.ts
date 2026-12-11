import {
  getNamedType,
  getNullableType,
  isAbstractType,
  isCompositeType,
  isEnumType,
  isInputObjectType,
  isNonNullType,
  isInterfaceType,
  isLeafType,
  isListType,
  isObjectType,
  isTypeSubTypeOf,
  Kind,
  Lexer,
  parse,
  print,
  Source,
  TokenKind,
  visit,
  type ConstDirectiveNode,
  type GraphQLCompositeType,
  type GraphQLField,
  type GraphQLInputType,
  type GraphQLObjectType,
  type GraphQLSchema,
  type SelectionSetNode,
} from 'graphql';
import { type ContextArgument, type ContextProvider } from '../../router-configuration/types';
import { contextRouterCompatibilityVersionMessage, invalidContextArgumentError } from '../../errors/errors';
import {
  ROUTER_COMPATIBILITY_VERSION_FOUR,
  ROUTER_COMPATIBILITY_VERSION_THREE,
} from '../../router-compatibility-version/router-compatibility-version';
import { CONTEXT, FROM_CONTEXT, INTERFACE_OBJECT, KEY, RESOLVABLE } from '../../utils/string-constants';

const CONTEXT_NAME_REGEX = /^[A-Za-z][A-Za-z0-9]*$/;

export type CollectContextsResult = {
  argumentsFromContext: Array<ContextArgument>;
  errors: Array<Error>;
  providers: Array<ContextProvider>;
  // The coordinates of every field that a context selection reads, also on the concrete types.
  referenced: Set<string>;
};

function hasDirective(directives: ReadonlyArray<ConstDirectiveNode> | undefined, name: string): boolean {
  return !!directives?.some((directive) => directive.name.value === name);
}

function stringArgument(directive: ConstDirectiveNode, name: string): string {
  const value = directive.arguments?.find((arg) => arg.name.value === name)?.value;
  if (value?.kind !== Kind.STRING) {
    throw new Error(`@${directive.name.value} requires a string "${name}" argument.`);
  }
  return value.value;
}

function hasResolvableKey(type: GraphQLObjectType): boolean {
  return !!type.astNode?.directives?.some(
    (directive) =>
      directive.name.value === KEY &&
      !directive.arguments?.some(
        (arg) => arg.name.value === RESOLVABLE && arg.value.kind === Kind.BOOLEAN && !arg.value.value,
      ),
  );
}

function laterVersion(shape: string, requiredVersion: string, version: string): Error {
  return new Error(contextRouterCompatibilityVersionMessage(shape, requiredVersion, version));
}

// printContextSelection prints a selection set on one line, for example "{ tier }".
// The tokens of the printed selection keep the values of literals, also of block strings.
export function printContextSelection(selectionSet: SelectionSetNode): string {
  const source = new Source(print(selectionSet));
  const lexer = new Lexer(source);
  const tokens: Array<string> = [];
  let previous = '';
  for (let token = lexer.advance(); token.kind !== TokenKind.EOF; token = lexer.advance()) {
    const text = source.body.slice(token.start, token.end);
    const attached =
      previous === '(' ||
      previous === '[' ||
      previous === '$' ||
      text === ')' ||
      text === ']' ||
      text === ':' ||
      text === '(';
    tokens.push(tokens.length && !attached ? ` ${text}` : text);
    previous = text;
  }
  return tokens.join('');
}

// parseContextReference splits "$member { tier }" or "$member tier" into the context name and its selection set.
function parseContextReference(raw: string): { contextName: string; selectionSet: SelectionSetNode } {
  const lexer = new Lexer(new Source(raw));
  if (lexer.advance().kind !== TokenKind.DOLLAR) {
    throw new Error('Expected a context reference.');
  }
  const name = lexer.advance();
  if (name.kind !== TokenKind.NAME || name.start !== 1) {
    throw new Error('Expected a context name.');
  }
  const start = lexer.advance();
  if (start.kind === TokenKind.EOF) {
    throw new Error('Expected a context selection.');
  }
  const selection = raw.slice(start.start);
  // A new line ends a comment in an unbraced selection.
  const document = parse(start.kind === TokenKind.BRACE_L ? selection : `{ ${selection}\n}`);
  const definition = document.definitions[0];
  if (document.definitions.length !== 1 || definition.kind !== Kind.OPERATION_DEFINITION || definition.name) {
    throw new Error('Expected one context selection set.');
  }
  return { contextName: name.value, selectionSet: definition.selectionSet };
}

function contextField(
  provider: GraphQLCompositeType,
  selectionSet: SelectionSetNode,
  version: string,
): GraphQLField<unknown, unknown> {
  const [node] = selectionSet.selections;
  if (node.kind === Kind.INLINE_FRAGMENT) {
    throw laterVersion('an inline fragment in a context selection', ROUTER_COMPATIBILITY_VERSION_THREE, version);
  }
  if (selectionSet.selections.length !== 1 || node.kind !== Kind.FIELD || node.alias || node.directives?.length) {
    throw new Error('Expected one unaliased context field without directives.');
  }
  if (hasDirective(provider.astNode?.directives, INTERFACE_OBJECT)) {
    throw new Error('Context selections cannot traverse @interfaceObject.');
  }
  const name = node.name.value;
  const field = !isObjectType(provider) ? undefined : provider.getFields()[name];
  if (!field) {
    throw new Error(`Unknown context field ${provider.name}.${name}.`);
  }
  if (node.arguments?.length) {
    throw laterVersion('arguments on a context field', ROUTER_COMPATIBILITY_VERSION_THREE, version);
  }
  if (node.selectionSet) {
    throw laterVersion('a nested context selection', ROUTER_COMPATIBILITY_VERSION_THREE, version);
  }
  if (isListType(getNullableType(field.type))) {
    throw laterVersion('a list-valued context field', ROUTER_COMPATIBILITY_VERSION_THREE, version);
  }
  if (!isLeafType(getNamedType(field.type))) {
    throw new Error('Context selections must end at a leaf field.');
  }
  return field;
}

// validateSelection checks one direct leaf field of a concrete provider.
// The router passes null for a missing value, so the argument receives the nullable source type.
function validateSelection(
  schema: GraphQLSchema,
  provider: ContextProvider,
  selectionSet: SelectionSetNode,
  argumentType: GraphQLInputType,
  version: string,
  referenced: Set<string>,
) {
  if (provider.kind === 'abstract') {
    throw laterVersion('an abstract context provider', ROUTER_COMPATIBILITY_VERSION_THREE, version);
  }
  const type = schema.getType(provider.typeName);
  if (!isCompositeType(type)) {
    throw new Error(`Unknown context provider ${provider.typeName}.`);
  }
  const field = contextField(type, selectionSet, version);
  referenced.add(`${type.name}.${field.name}`);
  const valueType = getNullableType(field.type);
  if (!isTypeSubTypeOf(schema, valueType, argumentType)) {
    throw new Error(
      `Context field ${type.name}.${field.name} of type ${field.type} cannot supply the argument type ${argumentType}.`,
    );
  }
}

function validateArgumentType(argumentType: GraphQLInputType, version: string) {
  if (isListType(argumentType)) {
    throw laterVersion('a list argument', ROUTER_COMPATIBILITY_VERSION_THREE, version);
  }
  if (isInputObjectType(argumentType)) {
    throw laterVersion('an input object argument', ROUTER_COMPATIBILITY_VERSION_FOUR, version);
  }
  if (isEnumType(argumentType)) {
    throw laterVersion('an enum argument', ROUTER_COMPATIBILITY_VERSION_THREE, version);
  }
  if (!isLeafType(argumentType)) {
    throw new Error(`The argument type ${argumentType} cannot receive a context value.`);
  }
}

function collectProviders(
  schema: GraphQLSchema,
  federatedTypeName: (name: string) => string,
  errors: Array<Error>,
): Array<ContextProvider> {
  const providers: Array<ContextProvider> = [];
  const mutation = schema.getMutationType();
  const subscription = schema.getSubscriptionType();
  for (const type of Object.values(schema.getTypeMap())) {
    if (!isCompositeType(type)) {
      continue;
    }
    for (const directive of type.astNode?.directives ?? []) {
      if (directive.name.value !== CONTEXT) {
        continue;
      }
      const contextName = stringArgument(directive, 'name');
      if (!CONTEXT_NAME_REGEX.test(contextName)) {
        errors.push(new Error(`Invalid context name "${contextName}" on ${type.name}.`));
      }
      // A hidden selection on these roots would run a second mutation or open a second stream.
      if (type === mutation || type === subscription) {
        errors.push(
          new Error(
            `@context cannot appear on the ${type === mutation ? 'mutation' : 'subscription'} root type` +
              ` "${type.name}" (federated as "${federatedTypeName(type.name)}").` +
              ` Declare the context on the payload type of the root field.`,
          ),
        );
      }
      // An interface object represents the federated interface; its implementations live in other subgraphs.
      // An invalid provider stays recorded, so that its arguments give no second error.
      const abstract = isAbstractType(type);
      providers.push(
        abstract || hasDirective(type.astNode?.directives, INTERFACE_OBJECT)
          ? {
              kind: 'abstract',
              contextName,
              typeName: type.name,
              concreteTypeNames: abstract ? schema.getPossibleTypes(type).map((t) => t.name) : [],
            }
          : { kind: 'concrete', contextName, typeName: type.name },
      );
    }
  }
  return providers;
}

// collectContexts validates the @context declarations and the @fromContext arguments of one subgraph.
// Each invalid argument gives its own error. The metadata uses federated type names.
export function collectContexts(
  schema: GraphQLSchema,
  version: string,
  federatedTypeName: (name: string) => string,
): CollectContextsResult {
  const errors: Array<Error> = [];
  const providers = collectProviders(schema, federatedTypeName, errors);
  const argumentsFromContext: Array<ContextArgument> = [];
  const referenced = new Set<string>();
  const types = Object.values(schema.getTypeMap());
  for (const directive of schema.getDirectives()) {
    if (directive.args.some((arg) => hasDirective(arg.astNode?.directives, FROM_CONTEXT))) {
      errors.push(new Error(`@fromContext cannot appear on arguments of directive @${directive.name}.`));
    }
  }
  for (const type of types.filter(isInterfaceType)) {
    for (const field of Object.values(type.getFields())) {
      if (field.args.some((arg) => hasDirective(arg.astNode?.directives, FROM_CONTEXT))) {
        errors.push(new Error(`@fromContext cannot appear on interface field ${type.name}.${field.name}.`));
      }
    }
  }
  for (const type of types.filter(isObjectType)) {
    for (const field of Object.values(type.getFields())) {
      const contextualArguments = field.args.filter((arg) => hasDirective(arg.astNode?.directives, FROM_CONTEXT));
      for (const [index, arg] of contextualArguments.entries()) {
        const directive = arg.astNode!.directives!.find((d) => d.name.value === FROM_CONTEXT)!;
        try {
          if (index > 0) {
            throw laterVersion(
              'several contextual arguments on one field',
              ROUTER_COMPATIBILITY_VERSION_THREE,
              version,
            );
          }
          if (arg.defaultValue !== undefined) {
            throw new Error('A contextual argument cannot have a default value.');
          }
          // The router sends null when the context value is null.
          if (isNonNullType(arg.type)) {
            throw new Error('A contextual argument must be nullable.');
          }
          if (!hasResolvableKey(type)) {
            throw new Error('The receiving type must have a resolvable @key.');
          }
          const { contextName, selectionSet } = parseContextReference(stringArgument(directive, 'field'));
          const candidates = providers.filter((provider) => provider.contextName === contextName);
          if (!candidates.length) {
            throw new Error(`Unknown context "${contextName}".`);
          }
          validateArgumentType(arg.type, version);
          // The nearest declaration on a path supplies the value, so the selection must suit each provider.
          for (const provider of candidates) {
            validateSelection(schema, provider, selectionSet, arg.type, version, referenced);
          }
          argumentsFromContext.push({
            argumentName: arg.name,
            contextName,
            contextSelection: printContextSelection(selectionSet),
            fieldName: field.name,
            typeName: federatedTypeName(type.name),
          });
        } catch (error) {
          errors.push(
            invalidContextArgumentError(`${type.name}.${field.name}(${arg.name}: ...)`, (error as Error).message),
          );
        }
      }
    }
  }
  return {
    argumentsFromContext,
    errors,
    providers: providers.map((provider): ContextProvider => {
      const typeName = federatedTypeName(provider.typeName);
      return provider.kind === 'concrete'
        ? { ...provider, typeName }
        : { ...provider, typeName, concreteTypeNames: provider.concreteTypeNames.map(federatedTypeName).sort() };
    }),
    referenced,
  };
}
