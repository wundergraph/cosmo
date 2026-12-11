import {
  getNamedType,
  getNullableType,
  GraphQLList,
  isAbstractType,
  isCompositeType,
  isEnumType,
  isInputObjectType,
  isInterfaceType,
  isLeafType,
  isListType,
  isNonNullType,
  isObjectType,
  isTypeSubTypeOf,
  isUnionType,
  Kind,
  KnownArgumentNamesRule,
  Lexer,
  parse,
  print,
  ProvidedRequiredArgumentsRule,
  Source,
  TokenKind,
  TypeNameMetaFieldDef,
  UniqueArgumentNamesRule,
  UniqueInputFieldNamesRule,
  validate,
  ValuesOfCorrectTypeRule,
  visit,
  type ConstDirectiveNode,
  type FragmentDefinitionNode,
  type GraphQLCompositeType,
  type GraphQLField,
  type GraphQLInputObjectType,
  type GraphQLInputType,
  type GraphQLObjectType,
  type GraphQLOutputType,
  type GraphQLSchema,
  type GraphQLType,
  type SelectionSetNode,
} from 'graphql';
import { type ContextArgument, type ContextProvider } from '../../router-configuration/types';
import { contextRouterCompatibilityVersionMessage, invalidContextArgumentError } from '../../errors/errors';
import {
  isRouterCompatibilityVersionAtLeast,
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

// requireVersion rejects a context shape that the target router cannot execute.
function requireVersion(version: string, requiredVersion: string, shape: string) {
  if (!isRouterCompatibilityVersionAtLeast(version, requiredVersion)) {
    throw new Error(contextRouterCompatibilityVersionMessage(shape, requiredVersion, version));
  }
}

function providesRuntimeType(provider: ContextProvider, typeName: string): boolean {
  return provider.kind === 'concrete' ? provider.typeName === typeName : provider.concreteTypeNames.includes(typeName);
}

function concreteTypes(schema: GraphQLSchema, type: GraphQLCompositeType): ReadonlyArray<GraphQLObjectType> {
  return isAbstractType(type) ? schema.getPossibleTypes(type) : [type];
}

// projectType keeps each list dimension of a selected path and permits null at every level of the projected value.
function projectType(parent: GraphQLOutputType, leaf: GraphQLType): GraphQLType {
  const type = getNullableType(parent);
  return isListType(type) ? new GraphQLList(projectType(type.ofType, leaf)) : leaf;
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

// The @external validation needs every field that a context selection reads, also on the concrete types.
function reference(schema: GraphQLSchema, parent: GraphQLCompositeType, fieldName: string, referenced: Set<string>) {
  referenced.add(`${parent.name}.${fieldName}`);
  for (const concrete of concreteTypes(schema, parent)) {
    referenced.add(`${concrete.name}.${fieldName}`);
  }
}

function contextField(
  schema: GraphQLSchema,
  parent: GraphQLCompositeType,
  selectionSet: SelectionSetNode,
  version: string,
  referenced: Set<string>,
) {
  const [node] = selectionSet.selections;
  if (selectionSet.selections.length !== 1 || node.kind !== Kind.FIELD || node.alias || node.directives?.length) {
    throw new Error('Expected one unaliased context field without directives.');
  }
  if (hasDirective(parent.astNode?.directives, INTERFACE_OBJECT)) {
    throw new Error(`Context selections cannot traverse the @interfaceObject ${parent.name}.`);
  }
  const name = node.name.value;
  const field: GraphQLField<unknown, unknown> | undefined =
    name === TypeNameMetaFieldDef.name
      ? TypeNameMetaFieldDef
      : isUnionType(parent)
        ? undefined
        : parent.getFields()[name];
  if (!field) {
    throw new Error(`Unknown context field ${parent.name}.${name}.`);
  }
  if (node.arguments?.length) {
    requireVersion(version, ROUTER_COMPATIBILITY_VERSION_THREE, 'arguments on a context field');
  }
  if (field !== TypeNameMetaFieldDef) {
    reference(schema, parent, name, referenced);
  }
  return { node, field };
}

// selectedType returns the type of the value that a selection path supplies.
function selectedType(
  schema: GraphQLSchema,
  parent: GraphQLCompositeType,
  selectionSet: SelectionSetNode,
  version: string,
  referenced: Set<string>,
): GraphQLType {
  const { node, field } = contextField(schema, parent, selectionSet, version, referenced);
  const namedType = getNamedType(field.type);
  if (node.selectionSet) {
    requireVersion(version, ROUTER_COMPATIBILITY_VERSION_THREE, 'a nested context selection');
    if (!isCompositeType(namedType)) {
      throw new Error(`Context field ${parent.name}.${field.name} has no fields to select.`);
    }
    return projectType(field.type, selectedType(schema, namedType, node.selectionSet, version, referenced));
  }
  if (!isLeafType(namedType)) {
    throw new Error('Context selections must end at a leaf field.');
  }
  return projectType(field.type, namedType);
}

// wrapperMismatch compares the list and non-null wrappers of a selected field and its input type level by level.
// A non-null output can supply a nullable input, but a nullable output cannot supply a non-null input.
// It returns the reason of the first mismatch.
function wrapperMismatch(outputType: GraphQLType, inputType: GraphQLInputType): string | undefined {
  let output: GraphQLType = outputType;
  let input: GraphQLType = inputType;
  for (;;) {
    if (isNonNullType(input)) {
      if (!isNonNullType(output)) {
        return 'the value can be null where the input type requires a value';
      }
      output = output.ofType;
      input = input.ofType;
      continue;
    }
    output = getNullableType(output);
    if (isListType(input) !== isListType(output)) {
      return 'the list dimensions differ';
    }
    if (!isListType(input) || !isListType(output)) {
      return undefined;
    }
    output = output.ofType;
    input = input.ofType;
  }
}

// assertSupplies reports the selected field and the input coordinate of a wrapper mismatch.
function assertSupplies(
  path: string,
  source: string,
  sourceType: GraphQLType,
  target: string,
  targetType: GraphQLInputType,
) {
  const mismatch = wrapperMismatch(sourceType, targetType);
  if (mismatch) {
    throw new Error(
      `The selected field "${path}" (${source} of type ${sourceType}) cannot supply ${target}` +
        ` of type ${targetType}: ${mismatch}.`,
    );
  }
}

// validateInputFields checks that the selected fields of a composite value give the fields of an input object.
// The selected field names are the input keys, and an omitted optional input field stays absent.
function validateInputFields(
  schema: GraphQLSchema,
  parent: GraphQLCompositeType,
  selectionSet: SelectionSetNode,
  input: GraphQLInputObjectType,
  path: string,
  referenced: Set<string>,
) {
  if (hasDirective(parent.astNode?.directives, INTERFACE_OBJECT)) {
    throw new Error(`Context selections cannot traverse the @interfaceObject ${parent.name}.`);
  }
  const inputFields = input.getFields();
  const selected = new Set<string>();
  for (const node of selectionSet.selections) {
    if (node.kind !== Kind.FIELD || node.alias || node.arguments?.length || node.directives?.length) {
      throw new Error(`The projection of ${input.name} accepts only fields without aliases, arguments or directives.`);
    }
    const name = node.name.value;
    const fieldPath = `${path}.${name}`;
    const field = isUnionType(parent) ? undefined : parent.getFields()[name];
    if (!field) {
      throw new Error(`Unknown context field ${parent.name}.${name}.`);
    }
    const inputField = inputFields[name];
    if (!inputField) {
      throw new Error(`The selected field "${fieldPath}" has no input field in ${input.name}.`);
    }
    if (selected.has(name)) {
      throw new Error(`The selected field "${fieldPath}" is selected more than once.`);
    }
    selected.add(name);
    reference(schema, parent, name, referenced);
    const source = `${parent.name}.${name}`;
    const target = `${input.name}.${name}`;
    assertSupplies(fieldPath, source, field.type, target, inputField.type);
    const namedType = getNamedType(field.type);
    const inputNamedType = getNamedType(inputField.type);
    if (isInputObjectType(inputNamedType)) {
      if (!node.selectionSet || !isCompositeType(namedType)) {
        throw new Error(
          `The selected field "${fieldPath}" (${source}) must select the fields of ${inputNamedType.name}.`,
        );
      }
      validateInputFields(schema, namedType, node.selectionSet, inputNamedType, fieldPath, referenced);
      continue;
    }
    if (node.selectionSet || namedType.name !== inputNamedType.name) {
      throw new Error(
        `The selected field "${fieldPath}" (${source} of type ${field.type}) cannot supply ${target}` +
          ` of type ${inputField.type}.`,
      );
    }
  }
  for (const inputField of Object.values(inputFields)) {
    if (isNonNullType(inputField.type) && inputField.defaultValue === undefined && !selected.has(inputField.name)) {
      throw new Error(`The required input field ${input.name}.${inputField.name} is not selected at "${path}".`);
    }
  }
}

// validateSupply checks that a selection of the parent supplies the argument type.
// An input object argument receives the value of one composite field, and its selection gives the input shape.
function validateSupply(
  schema: GraphQLSchema,
  parent: GraphQLCompositeType,
  selectionSet: SelectionSetNode,
  argumentType: GraphQLInputType,
  version: string,
  referenced: Set<string>,
) {
  const input = getNamedType(argumentType);
  if (!isInputObjectType(input)) {
    const valueType = selectedType(schema, parent, selectionSet, version, referenced);
    if (!isTypeSubTypeOf(schema, valueType, argumentType)) {
      throw new Error(`The context value of type ${valueType} cannot supply the argument type ${argumentType}.`);
    }
    return;
  }
  const { node, field } = contextField(schema, parent, selectionSet, version, referenced);
  const namedType = getNamedType(field.type);
  if (!node.selectionSet || !isCompositeType(namedType)) {
    throw new Error(`Context field ${parent.name}.${field.name} must select the fields of ${input.name}.`);
  }
  // The router passes null for a missing value, so the top level permits null at each list level.
  const mismatch = wrapperMismatch(projectType(field.type, namedType), argumentType);
  if (mismatch) {
    throw new Error(
      `The selected field "${field.name}" (${parent.name}.${field.name} of type ${field.type}) cannot supply` +
        ` the argument type ${argumentType}: ${mismatch}. The router can pass null at each level of the value.`,
    );
  }
  validateInputFields(schema, namedType, node.selectionSet, input, field.name, referenced);
}

// validateLiterals applies the GraphQL rules for field arguments with the provider as the fragment type.
function validateLiterals(schema: GraphQLSchema, provider: GraphQLCompositeType, selectionSet: SelectionSetNode) {
  visit(selectionSet, {
    Variable(node) {
      throw new Error(`Context field arguments must be literals. Found $${node.name.value}.`);
    },
  });
  const fragment: FragmentDefinitionNode = {
    kind: Kind.FRAGMENT_DEFINITION,
    name: { kind: Kind.NAME, value: 'ContextSelection' },
    typeCondition: { kind: Kind.NAMED_TYPE, name: { kind: Kind.NAME, value: provider.name } },
    selectionSet,
  };
  const errors = validate(schema, { kind: Kind.DOCUMENT, definitions: [fragment] }, [
    KnownArgumentNamesRule,
    ProvidedRequiredArgumentsRule,
    UniqueArgumentNamesRule,
    UniqueInputFieldNamesRule,
    ValuesOfCorrectTypeRule,
  ]);
  if (errors.length) {
    throw errors[0];
  }
}

// canReach reports whether a value of the type can be an ancestor of the receiver in the subgraph.
// Another subgraph can add fields to an entity, so a path through an entity can reach every type.
function canReach(schema: GraphQLSchema, from: GraphQLObjectType, receiver: GraphQLObjectType): boolean {
  const visited = new Set<GraphQLCompositeType>([from]);
  const pending: Array<GraphQLCompositeType> = [from];
  for (let type = pending.pop(); type; type = pending.pop()) {
    if (hasDirective(type.astNode?.directives, KEY)) {
      return true;
    }
    const next = isUnionType(type)
      ? type.getTypes()
      : [
          ...Object.values(type.getFields()).map((field) => getNamedType(field.type)),
          ...(isInterfaceType(type) ? schema.getPossibleTypes(type) : []),
        ];
    for (const child of next) {
      if (child === receiver) {
        return true;
      }
      if (isCompositeType(child) && !visited.has(child)) {
        visited.add(child);
        pending.push(child);
      }
    }
  }
  return false;
}

// validateSelection checks the selection against each provider of the context.
// The router passes null for a missing value, so the argument receives the nullable source type.
// A selection with inline fragments selects one field for each concrete type that it names.
function validateSelection(
  schema: GraphQLSchema,
  providers: Array<ContextProvider>,
  receiver: GraphQLObjectType,
  selectionSet: SelectionSetNode,
  argumentType: GraphQLInputType,
  version: string,
  referenced: Set<string>,
) {
  const first = selectionSet.selections[0];
  const usedBranches = new Set<string>();
  for (const provider of providers) {
    if (provider.kind === 'abstract') {
      requireVersion(version, ROUTER_COMPATIBILITY_VERSION_THREE, 'an abstract context provider');
    }
    const type = schema.getType(provider.typeName);
    if (!isCompositeType(type)) {
      throw new Error(`Unknown context provider ${provider.typeName}.`);
    }
    validateLiterals(schema, type, selectionSet);
    if (first.kind === Kind.FIELD) {
      validateSupply(schema, type, selectionSet, argumentType, version, referenced);
      continue;
    }
    requireVersion(version, ROUTER_COMPATIBILITY_VERSION_THREE, 'an inline fragment in a context selection');
    const branches = new Set<string>();
    for (const branch of selectionSet.selections) {
      if (branch.kind !== Kind.INLINE_FRAGMENT || branch.directives?.length || !branch.typeCondition) {
        throw new Error('Expected an inline fragment on an object type.');
      }
      const typeName = branch.typeCondition.name.value;
      const branchType = schema.getType(typeName);
      if (!isObjectType(branchType)) {
        throw new Error(`Context type condition ${typeName} must name an object type.`);
      }
      if (!providesRuntimeType(provider, typeName)) {
        continue;
      }
      if (branches.has(typeName)) {
        throw new Error(`Context selection must select one field for ${typeName}.`);
      }
      branches.add(typeName);
      usedBranches.add(typeName);
      if (!canReach(schema, branchType, receiver)) {
        throw new Error(`The type condition ${typeName} names a type that is never an ancestor of ${receiver.name}.`);
      }
      validateSupply(schema, branchType, branch.selectionSet, argumentType, version, referenced);
    }
    if (!branches.size) {
      throw new Error(`No context branch matches ${provider.typeName}.`);
    }
  }
  if (first.kind !== Kind.FIELD && usedBranches.size !== selectionSet.selections.length) {
    throw new Error('A context type condition matches no provider.');
  }
}

function validateArgumentType(argumentType: GraphQLInputType, version: string) {
  const namedType = getNamedType(argumentType);
  if (isInputObjectType(namedType)) {
    requireVersion(
      version,
      ROUTER_COMPATIBILITY_VERSION_FOUR,
      isListType(argumentType) ? 'a list of input objects argument' : 'an input object argument',
    );
  }
  if (isListType(argumentType)) {
    requireVersion(version, ROUTER_COMPATIBILITY_VERSION_THREE, 'a list argument');
  }
  if (isEnumType(namedType)) {
    requireVersion(version, ROUTER_COMPATIBILITY_VERSION_THREE, 'an enum argument');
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
      // An interface object knows no implementations, so the router cannot select the nearest provider by type.
      // A path that enters through an interface object can use a context on the real interface.
      if (hasDirective(type.astNode?.directives, INTERFACE_OBJECT)) {
        errors.push(
          new Error(`@context cannot appear on the @interfaceObject ${type.name}. Declare it on the real interface.`),
        );
      }
      // An invalid provider stays recorded, so that its arguments give no second error.
      providers.push(
        isAbstractType(type)
          ? {
              kind: 'abstract',
              contextName,
              typeName: type.name,
              concreteTypeNames: schema.getPossibleTypes(type).map((t) => t.name),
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
            requireVersion(version, ROUTER_COMPATIBILITY_VERSION_THREE, 'several contextual arguments on one field');
          }
          if (arg.defaultValue !== undefined) {
            throw new Error('A contextual argument cannot have a default value.');
          }
          // The router sends null when the context value is null.
          if (isNonNullType(arg.type)) {
            throw new Error('A contextual argument must be nullable, so it cannot be a required argument.');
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
          validateSelection(schema, candidates, type, selectionSet, arg.type, version, referenced);
          // Validation uses subgraph type names, and the router reads the selection against the federated schema.
          const federatedSelectionSet = visit(selectionSet, {
            NamedType(node) {
              const value = federatedTypeName(node.name.value);
              return value === node.name.value ? undefined : { ...node, name: { ...node.name, value } };
            },
          });
          argumentsFromContext.push({
            argumentName: arg.name,
            contextName,
            contextSelection: printContextSelection(federatedSelectionSet),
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
