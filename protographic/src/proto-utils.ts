import {
  GraphQLType,
  isListType,
  isNonNullType,
  isScalarType,
  isEnumType,
  GraphQLNamedType,
  getNamedType,
  GraphQLList,
  GraphQLNonNull,
} from 'graphql';
import {
  CompositeMessageDefinition,
  isUnionMessageDefinition,
  ProtoFieldType,
  ProtoMessage,
  ProtoMessageField,
  ProtoTypeOptions,
  RPCMethod,
  SCALAR_TYPE_MAP,
} from './types.js';
import { unwrapNonNullType, isNestedListType, calculateNestingLevel } from './operations/list-type-utils.js';
import { graphqlFieldToProtoField } from './naming-conventions.js';

const SPACE_INDENT = '  '; // 2 spaces
const LINE_COMMENT_PREFIX = '// ';
const BLOCK_COMMENT_START = '/*';
const BLOCK_COMMENT_END = '*/';

/**
 * Builds a message definition from a ProtoMessage object
 * @param message - The ProtoMessage object
 * @returns The message definition
 */
export function buildProtoMessage(includeComments: boolean, message: ProtoMessage): string[] {
  return buildProtoMessageWithIndent(includeComments, message, 0, new Set());
}

/**
 * Builds a message definition from a ProtoMessage object with an indent level
 * @param includeComments - Whether to include comments
 * @param message - The ProtoMessage object
 * @param indent - The indent level
 * @returns The message lines
 */
function buildProtoMessageWithIndent(
  includeComments: boolean,
  message: ProtoMessage,
  indent: number,
  seenTypes: Set<string>,
): string[] {
  const messageLines = formatComment(includeComments, message.description, indent);

  if (seenTypes.has(message.messageName)) {
    throw new Error(`Duplicate nested message name: ${message.messageName}`);
  }

  seenTypes.add(message.messageName);
  messageLines.push(indentContent(indent, `message ${message.messageName} {`));

  // Build nested messages first - use a new Set for this level since
  // protobuf allows the same message name at different nesting levels
  if (message.nestedMessages && message.nestedMessages.length > 0) {
    const nestedSeenTypes = new Set<string>();
    for (const nestedMessage of message.nestedMessages) {
      messageLines.push(...buildProtoMessageWithIndent(includeComments, nestedMessage, indent + 1, nestedSeenTypes));
    }
  }

  if (message.reservedNumbers && message.reservedNumbers.length > 0) {
    messageLines.push(indentContent(indent + 1, `reserved ${message.reservedNumbers};`));
  }

  const compositeTypeFields = message.fields.filter((f) => f.compositeType);
  for (const compositeTypeField of compositeTypeFields) {
    messageLines.push(
      ...buildCompositeTypeMessage(includeComments, compositeTypeField.compositeType!, indent + 1, seenTypes),
    );
  }

  for (const field of message.fields) {
    if (field.description) {
      messageLines.push(...formatComment(includeComments, field.description, indent + 1));
    }

    if (field.isDeprecated && field.deprecationReason) {
      messageLines.push(
        ...formatComment(includeComments, `Deprecation notice: ${field.deprecationReason}`, indent + 1),
      );
    }

    const label = fieldLabel(field);
    const options = field.isDeprecated ? ' [deprecated = true]' : '';

    messageLines.push(
      indentContent(indent + 1, `${label}${field.typeName} ${field.fieldName} = ${field.fieldNumber}${options};`),
    );
  }
  messageLines.push(indentContent(indent, '}'), '');
  return messageLines;
}

/**
 * Returns the label printed before a field's type, e.g. "repeated " or "optional "
 * @param field - The field to get the label for
 * @returns The label including a trailing space, or an empty string
 */
export function fieldLabel(field: Pick<ProtoMessageField, 'isRepeated' | 'isOptional'>): string {
  if (field.isRepeated) {
    return 'repeated ';
  }

  return field.isOptional ? 'optional ' : '';
}

/**
 * Builds a composite type message
 * @param includeComments - Whether to include comments
 * @param compositeType - The composite type definition
 * @param indent - The indent level
 * @returns The message lines
 * @example
 * ```proto
 * // A union type uses `value`
 * message Animal {
 *   oneof value {
 *     Cat cat = 1;
 *     Dog dog = 2;
 *   }
 * }
 *
 * // An interface type uses `instance`
 * message Animal {
 *   oneof instance {
 *     Cat cat = 1;
 *     Dog dog = 2;
 *   }
 * }
 * ```
 */
function buildCompositeTypeMessage(
  includeComments: boolean,
  compositeType: CompositeMessageDefinition,
  indent: number,
  seenTypes: Set<string>,
): string[] {
  if (seenTypes.has(compositeType.typeName)) {
    return [];
  }

  seenTypes.add(compositeType.typeName);
  const lines: string[] = [];

  if (includeComments && compositeType.description) {
    lines.push(...formatComment(includeComments, compositeType.description, indent));
  }

  let oneOfName = '';
  let compositeTypes: string[] = [];

  if (isUnionMessageDefinition(compositeType)) {
    oneOfName = 'value';
    compositeTypes = compositeType.memberTypes;
  } else {
    oneOfName = 'instance';
    compositeTypes = compositeType.implementingTypes;
  }

  // Create a sorted copy to ensure deterministic field numbers without mutating the input.
  compositeTypes = [...compositeTypes].sort((a, b) => a.localeCompare(b));

  lines.push(
    indentContent(indent, `message ${compositeType.typeName} {`),
    indentContent(indent + 1, `oneof ${oneOfName} {`),
  );

  for (const [index, compositeType] of compositeTypes.entries()) {
    lines.push(
      indentContent(indent + 2, `${compositeType} ${graphqlFieldToProtoField(compositeType)} = ${index + 1};`),
    );
  }

  lines.push(indentContent(indent + 1, '}'));
  lines.push(indentContent(indent, '}'));

  return lines;
}

/**
 * Convert a GraphQL description to Protocol Buffer comment
 * @param description - The GraphQL description text
 * @param indentLevel - The level of indentation for the comment (in number of 2-space blocks)
 * @returns Array of comment lines with proper indentation
 */
export function formatComment(
  includeComments: boolean,
  description: string | undefined | null,
  indentLevel = 0,
): string[] {
  if (!includeComments || !description) {
    return [];
  }

  // Sanitize description to prevent breaking block comments.
  // Replace "/*" and "*/" with safe alternatives so they don't interfere
  // with the BLOCK_COMMENT_START/BLOCK_COMMENT_END markers.
  const sanitized = description.replace(/\/\*/g, '/ *').replace(/\*\//g, '* /');

  // Use 2-space indentation consistently
  const indent = SPACE_INDENT.repeat(indentLevel);
  const lines = sanitized.trim().split('\n');

  return lines.length === 1
    ? [`${indent}${LINE_COMMENT_PREFIX}${lines[0]}`]
    : [
        `${indent}${BLOCK_COMMENT_START}`,
        ...lines.map((line) => `${indent} * ${line}`),
        `${indent} ${BLOCK_COMMENT_END}`,
      ];
}

export function renderRPCMethod(includeComments: boolean, rpcMethod: RPCMethod): string[] {
  const lines: string[] = [];

  if (includeComments && rpcMethod.description) {
    lines.push(...formatComment(includeComments, rpcMethod.description, 1));
  }

  lines.push(indentContent(1, `rpc ${rpcMethod.name}(${rpcMethod.request}) returns (${rpcMethod.response}) {}`));
  return lines;
}

const scalarWrappers = new Map([
  ['string', 'StringValue'],
  ['bytes', 'BytesValue'],
  ['bool', 'BoolValue'],
  ['int32', 'Int32Value'],
  ['int64', 'Int64Value'],
  ['uint32', 'UInt32Value'],
  ['uint64', 'UInt64Value'],
  ['float', 'FloatValue'],
  ['double', 'DoubleValue'],
]);

const scalarImports = new Map([
  ['google.type.Decimal', 'google/type/decimal.proto'],
  ['google.protobuf.Timestamp', 'google/protobuf/timestamp.proto'],
  ['google.protobuf.Duration', 'google/protobuf/duration.proto'],
  ['google.protobuf.Struct', 'google/protobuf/struct.proto'],
  ['google.protobuf.Value', 'google/protobuf/struct.proto'],
  ['google.protobuf.ListValue', 'google/protobuf/struct.proto'],
]);

/**
 * Map GraphQL type to Protocol Buffer type
 *
 * Determines the appropriate Protocol Buffer type for a given GraphQL type.
 * Nullable scalar fields use proto3 optional, or wrapper types when useWrapperTypes is set,
 * to distinguish between unset fields and zero values.
 *
 * @param graphqlType - The GraphQL type to convert
 * @param options - Options that control how nullable scalars are mapped
 * @returns The corresponding Protocol Buffer type name
 */
export function getProtoTypeFromGraphQL(
  includeComments: boolean,
  graphqlType: GraphQLType,
  options: ProtoTypeOptions = {},
): ProtoFieldType {
  // Nullable lists need to be handled first, otherwise they will be treated as scalar types
  if (isListType(graphqlType) || (isNonNullType(graphqlType) && isListType(graphqlType.ofType))) {
    return handleListType(includeComments, graphqlType, options);
  }
  if (isScalarType(graphqlType)) {
    const name = graphqlType.name;
    const mappings = options.customScalarMappings;
    const typeName =
      mappings && Object.prototype.hasOwnProperty.call(mappings, name)
        ? mappings[name]
        : (SCALAR_TYPE_MAP[name] ?? 'string');
    const importPath = scalarImports.get(typeName);
    if (importPath) {
      // Message fields already track presence, including in legacy wrapper mode.
      options.addImport?.(importPath);
      return { typeName, isRepeated: false, isWrapper: false };
    }

    const wrapper = scalarWrappers.get(typeName);
    if (!wrapper) {
      throw new Error(`Unsupported protobuf type "${typeName}" for scalar "${name}" in SDL mode.`);
    }
    if (options.ignoreNullability) {
      return { typeName, isRepeated: false, isWrapper: false };
    }
    if (options.useWrapperTypes) {
      return { typeName: `google.protobuf.${wrapper}`, isRepeated: false, isWrapper: true };
    }
    return { typeName, isRepeated: false, isWrapper: false, isOptional: true };
  }

  if (isEnumType(graphqlType)) {
    return { typeName: graphqlType.name, isRepeated: false, isWrapper: false };
  }

  if (isNonNullType(graphqlType)) {
    return getProtoTypeFromGraphQL(includeComments, graphqlType.ofType, { ...options, ignoreNullability: true });
  }
  // Named types (object, interface, union, input)
  const namedType = graphqlType as GraphQLNamedType;
  if (namedType && typeof namedType.name === 'string') {
    return { typeName: namedType.name, isRepeated: false, isWrapper: false };
  }

  return { typeName: 'string', isRepeated: false, isWrapper: false }; // Default fallback
}

/**
 * Converts GraphQL list types to appropriate Protocol Buffer representations.
 *
 * For non-nullable, single-level lists (e.g., [String!]!), generates simple repeated fields.
 * For nullable lists (e.g., [String]) or nested lists (e.g., [[String]]), creates wrapper
 * messages to properly handle nullability in proto3.
 *
 * Examples:
 * - [String!]! → repeated string field_name = 1;
 * - [String] → ListOfString field_name = 1; (with wrapper message)
 * - [[String!]!]! → ListOfListOfString field_name = 1; (with nested wrapper messages)
 * - [[String]] → ListOfListOfString field_name = 1; (with nested wrapper messages)
 *
 * @param graphqlType - The GraphQL list type to convert
 * @returns ProtoType object containing the type name and whether it should be repeated
 */
export function handleListType(
  includeComments: boolean,
  graphqlType: GraphQLList<GraphQLType> | GraphQLNonNull<GraphQLList<GraphQLType>>,
  options: ProtoTypeOptions = {},
): ProtoFieldType {
  const listType = unwrapNonNullType(graphqlType);
  const isNullableList = !isNonNullType(graphqlType);
  const isNested = isNestedListType(listType);

  // Simple non-nullable lists can use repeated fields directly
  if (!isNullableList && !isNested) {
    return {
      ...getProtoTypeFromGraphQL(includeComments, getNamedType(listType), { ...options, ignoreNullability: true }),
      isRepeated: true,
    };
  }

  // Nullable or nested lists need wrapper messages
  const baseType = getNamedType(listType);
  const nestingLevel = calculateNestingLevel(listType);

  // For nested lists, always use full nesting level to preserve inner list nullability
  // For single-level nullable lists, use nesting level 1
  const wrapperNestingLevel = isNested ? nestingLevel : 1;

  // Generate all required wrapper messages
  const wrapperName = listNameByNestingLevel(wrapperNestingLevel, baseType);

  // For nested lists, never use repeated at field level to preserve nullability
  return {
    typeName: wrapperName,
    isWrapper: false,
    isRepeated: false,
    listWrapper: { baseType, nestingLevel: wrapperNestingLevel },
  };
}

export function listNameByNestingLevel(nestingLevel: number, baseType: GraphQLNamedType): string {
  return `${'ListOf'.repeat(nestingLevel)}${baseType.name}`;
}
/**
 * Creates wrapper messages for nullable or nested GraphQL lists.
 *
 * Generates Protocol Buffer message definitions to handle list nullability and nesting.
 * The wrapper messages are stored and later included in the final proto output.
 *
 * For level 1: Creates simple wrapper like:
 *   message ListOfString {
 *     repeated string items = 1;
 *   }
 *
 * For level > 1: Creates nested wrapper structures like:
 *   message ListOfListOfString {
 *     message List {
 *       repeated ListOfString items = 1;
 *     }
 *     List list = 1;
 *   }
 *
 * @param includeComments - Whether to include descriptive comments in the output
 * @param level - The nesting level (1 for simple wrapper, >1 for nested structures)
 * @param baseType - The GraphQL base type being wrapped (e.g., String, User, etc.)
 * @returns The generated wrapper message definition as a proto message string.
 *          Constructs a `wrapperName` (e.g., "ListOfString", "ListOfListOfUser") and
 *          uses `buildWrapperMessage(includeComments, wrapperName, level, baseType)`
 *          to render the full message text.
 */
export function createNestedListWrapper(
  includeComments: boolean,
  level: number,
  baseType: GraphQLNamedType,
  options: ProtoTypeOptions = {},
): string {
  const wrapperName = `${'ListOf'.repeat(level)}${baseType.name}`;
  return buildWrapperMessage(includeComments, wrapperName, level, baseType, options).join('\n');
}

/**
 * Builds the message lines for a wrapper message
 */
function buildWrapperMessage(
  includeComments: boolean,
  wrapperName: string,
  level: number,
  baseType: GraphQLNamedType,
  options: ProtoTypeOptions,
): string[] {
  const lines: string[] = [];

  // Add comment if enabled
  if (includeComments) {
    lines.push(...formatComment(includeComments, `Wrapper message for a list of ${baseType.name}.`, 0));
  }

  lines.push(`message ${wrapperName} {`);
  let innerWrapperName = '';
  innerWrapperName =
    level > 1
      ? `${'ListOf'.repeat(level - 1)}${baseType.name}`
      : getProtoTypeFromGraphQL(includeComments, baseType, { ...options, ignoreNullability: true }).typeName;

  lines.push(
    indentContent(1, `message List {`),
    indentContent(2, `repeated ${innerWrapperName} items = 1;`),
    indentContent(1, `}`),
    indentContent(1, `List list = 1;`),
    `}`,
  );

  return lines;
}

/**
 * Indents the content by the given indent level
 * @param indentLevel - The indent level
 * @param content - The content to indent
 * @returns The indented content
 */
const indentContent = (indentLevel: number, content: string): string => SPACE_INDENT.repeat(indentLevel) + content;
