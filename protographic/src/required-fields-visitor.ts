import {
  ASTNode,
  ASTVisitor,
  DirectiveNode,
  DocumentNode,
  FieldNode,
  getNamedType,
  GraphQLField,
  GraphQLObjectType,
  GraphQLSchema,
  GraphQLType,
  InlineFragmentNode,
  isInterfaceType,
  isObjectType,
  isUnionType,
  Kind,
  parse,
  SelectionSetNode,
  visit,
} from 'graphql';
import { create } from '@bufbuild/protobuf';
import {
  ArgumentMappingSchema,
  FieldMappingSchema,
  type FieldMapping,
} from '@wundergraph/cosmo-connect/dist/node/v1/node_pb';
import {
  CompositeMessageDefinition,
  CompositeMessageKind,
  ProtoFieldType,
  ProtoMessage,
  ProtoMessageField,
  RPCMethod,
  VisitContext,
} from './types.js';
import { KEY_DIRECTIVE_NAME } from './string-constants.js';
import {
  createEntityLookupRequestKeyMessageName,
  createRequestMessageName,
  createRequiredFieldsMethodName,
  createResponseMessageName,
  graphqlFieldToProtoField,
  formatKeyElements,
  graphqlArgumentToProtoField,
} from './naming-conventions.js';
import { createNestedListWrapper, getProtoTypeFromGraphQL, listNameByNestingLevel } from './proto-utils.js';
import { AbstractSelectionRewriter } from './abstract-selection-rewriter.js';

/**
 * A record mapping key directive strings to their corresponding RequiredFieldMapping.
 * Each entity can have multiple @key directives, and each key needs its own RPC mapping.
 */
type RequiredFieldMappings = Record<string, RequiredFieldMapping>;

/**
 * Options for RequiredFieldsVisitor
 */
export type RequiredFieldsVisitorOptions = {
  /** Use wrapper types instead of proto3 optional for nullable scalars. The default is false. */
  useWrapperTypes?: boolean;
  applyResolverMask?: (message: ProtoMessage) => void;
};

/**
 * Represents the mapping configuration for a single @requires field.
 * This mapping is keyed by the @key directive fields string.
 */
export type RequiredFieldMapping = {
  /** The RPC method configuration for resolving this required field */
  rpc?: RPCMethod;
  /** The field mapping between GraphQL and proto field names */
  requiredFieldMapping?: FieldMapping;
};

/**
 * Generates protobuf messages and RPC methods for @requires directive field sets.
 *
 * This visitor processes the field set defined in a @requires directive and generates:
 * - RPC method definitions for fetching required fields
 * - Request/response message definitions
 * - Field mappings between GraphQL and protobuf
 *
 * The visitor handles each @key directive on the entity separately, creating
 * distinct RPC methods for each key since required fields may need to be
 * fetched using different entity keys.
 *
 * @example
 * ```typescript
 * const visitor = new RequiredFieldsVisitor(
 *   schema,
 *   ProductType,
 *   weightField,
 *   'dimensions { width height }'
 * );
 * visitor.visit();
 *
 * const messages = visitor.getMessageDefinitions();
 * const rpcs = visitor.getRPCMethods();
 * const mappings = visitor.getMapping();
 * ```
 */
export class RequiredFieldsVisitor {
  private readonly visitor: ASTVisitor;
  private readonly fieldSetDoc: DocumentNode;

  private ancestors: GraphQLObjectType[] = [];
  private currentType: GraphQLObjectType | undefined;
  private keyDirectives: DirectiveNode[] = [];
  private currentKeyFieldsString = '';

  /** Collected RPC methods for the required fields */
  private rpcMethods: RPCMethod[] = [];
  /** All generated protobuf message definitions */
  private messageDefinitions: ProtoMessage[] = [];
  /** The current required field message being built */
  private requiredFieldMessage: ProtoMessage | undefined;
  /** The current message context during traversal */
  private current: ProtoMessage | undefined;
  /** Stack for tracking nested message contexts */
  private stack: ProtoMessage[] = [];

  private currentInlineFragment?: InlineFragmentNode;
  private inlineFragmentStack: InlineFragmentNode[] = [];

  /** Mappings keyed by @key directive fields string */
  private mapping: RequiredFieldMappings = {};

  /** Whether any field argument uses a protobuf wrapper type */
  private _usesWrapperTypes = false;

  /** Generated ListOfX wrapper message definitions, keyed by wrapper name */
  private _nestedListWrappers = new Map<string, string>();

  /**
   * Creates a new RequiredFieldsVisitor.
   *
   * @param schema - The GraphQL schema containing type definitions
   * @param objectType - The entity type that has the @requires directive
   * @param requiredField - The field with the @requires directive
   * @param fieldSet - The field set string from the @requires directive (e.g., "dimensions { width height }")
   * @param options - Optional configuration options
   * @throws Error if the object type is not an entity (has no @key directive)
   */
  constructor(
    private readonly schema: GraphQLSchema,
    private readonly objectType: GraphQLObjectType,
    private readonly requiredField: GraphQLField<any, any, any>,
    fieldSet: string,
    private readonly options: RequiredFieldsVisitorOptions = {},
  ) {
    this.currentType = objectType;
    this.resolveKeyDirectives();
    this.fieldSetDoc = parse(`{ ${fieldSet} }`);
    this.normalizeSelectionSet();
    this.visitor = this.createASTVisitor();
    this.mapping = {};
  }

  /**
   * Executes the visitor, processing the field set for each @key directive.
   * Creates separate RPC methods and mappings for each entity key.
   */
  public visit(): void {
    for (const keyDirective of this.keyDirectives) {
      const rawFieldSet = this.getKeyFieldsString(keyDirective);
      if (rawFieldSet.length === 0) {
        throw new Error(`Required field set is empty for key directive ${keyDirective.name.value}`);
      }

      this.currentKeyFieldsString = formatKeyElements(rawFieldSet).join(' ');

      if (this.mapping[this.currentKeyFieldsString]) {
        continue;
      }

      const argumentMappings = this.requiredField.args.map((arg) =>
        create(ArgumentMappingSchema, {
          original: arg.name,
          mapped: graphqlArgumentToProtoField(arg.name),
        }),
      );

      this.mapping[this.currentKeyFieldsString] = {
        requiredFieldMapping: create(FieldMappingSchema, {
          original: this.requiredField.name,
          mapped: graphqlFieldToProtoField(this.requiredField.name),
          argumentMappings,
        }),
      };
      visit(this.fieldSetDoc, this.visitor);
    }
  }

  /**
   * Normalizes the parsed field set operation by rewriting abstract selections.
   * This ensures consistent handling of interface and union type selections.
   */
  private normalizeSelectionSet(): void {
    const visitor = new AbstractSelectionRewriter(this.fieldSetDoc, this.schema, this.objectType);
    visitor.normalize();
  }

  /**
   * Returns all generated protobuf message definitions.
   *
   * @returns Array of ProtoMessage definitions for request, response, and nested messages
   */
  public getMessageDefinitions(): ProtoMessage[] {
    return this.messageDefinitions;
  }

  /**
   * Returns the generated RPC method definitions.
   *
   * @returns Array of RPCMethod definitions for fetching required fields
   */
  public getRPCMethods(): RPCMethod[] {
    return this.rpcMethods;
  }

  /**
   * Returns the field mappings keyed by @key directive fields string.
   *
   * @returns Record mapping key strings to their RequiredFieldMapping configurations
   */
  public getMapping(): RequiredFieldMappings {
    return this.mapping;
  }

  /**
   * Returns whether any field argument uses a protobuf wrapper type.
   * Used by the caller to determine if the wrappers.proto import is needed.
   */
  public get usesWrapperTypes(): boolean {
    return this._usesWrapperTypes;
  }

  /**
   * Returns the ListOfX wrapper message definitions generated while resolving
   * required field types, keyed by wrapper name.
   * Used by the caller to include these wrapper messages in the final proto output.
   */
  public get nestedListWrappers(): Map<string, string> {
    return this._nestedListWrappers;
  }

  /**
   * Maps a GraphQL type to its protobuf type and tracks the wrapper types and
   * list wrapper messages it uses, so the caller can include them in the final proto output.
   */
  private getProtoType(graphqlType: GraphQLType): ProtoFieldType {
    const protoType = getProtoTypeFromGraphQL(false, graphqlType, { useWrapperTypes: this.options.useWrapperTypes });
    if (protoType.isWrapper) {
      this._usesWrapperTypes = true;
    }

    this.trackListWrapper(protoType);
    return protoType;
  }

  /**
   * Tracks list wrapper messages produced by getProtoTypeFromGraphQL so the caller
   * can include their definitions in the final proto output.
   */
  private trackListWrapper(protoType: ProtoFieldType): void {
    const listWrapper = protoType.listWrapper;
    if (!listWrapper) {
      return;
    }

    for (let i = 1; i <= listWrapper.nestingLevel; i++) {
      const wrapperName = listNameByNestingLevel(i, listWrapper.baseType);
      if (this._nestedListWrappers.has(wrapperName)) {
        continue;
      }

      this._nestedListWrappers.set(wrapperName, createNestedListWrapper(false, i, listWrapper.baseType));
    }
  }

  /**
   * Resolves all @key directives from the object type.
   * Each key directive will result in a separate RPC method.
   *
   * @throws Error if the object type has no @key directives
   */
  private resolveKeyDirectives(): void {
    this.keyDirectives = this.objectType.astNode?.directives?.filter((d) => d.name.value === KEY_DIRECTIVE_NAME) ?? [];
    if (this.keyDirectives.length === 0) {
      throw new Error('Object type has to be an entity type to make use of the @requires directive');
    }
  }

  /**
   * Creates the AST visitor configuration for traversing the field set document.
   *
   * @returns An ASTVisitor with handlers for Document, Field, InlineFragment, and SelectionSet nodes
   */
  private createASTVisitor(): ASTVisitor {
    return {
      Document: {
        enter: (node) => {
          this.onEnterDocument(node);
        },
        leave: () => {
          this.onLeaveDocument();
        },
      },
      Field: {
        enter: (node, key, parent, path, ancestors) => {
          this.onEnterField({ node, key, parent, path, ancestors });
        },
      },
      InlineFragment: {
        enter: (node, key, parent, path, ancestors) => {
          this.onEnterInlineFragment({ node, key, parent, path, ancestors });
        },
        leave: (node, key, parent, path, ancestors) => {
          this.onLeaveInlineFragment({ node, key, parent, path, ancestors });
        },
      },
      SelectionSet: {
        enter: (node, key, parent, path, ancestors) => {
          this.onEnterSelectionSet({ node, key, parent, path, ancestors });
        },
        leave: (node, key, parent, path, ancestors) => {
          this.onLeaveSelectionSet({ node, key, parent, path, ancestors });
        },
      },
    };
  }

  /**
   * Handles leaving the document node.
   * Finalizes the required field message and generates type field mappings.
   */
  private onLeaveDocument(): void {
    if (this.requiredFieldMessage) {
      this.messageDefinitions.push(this.requiredFieldMessage);
    }
  }

  /**
   * Handles entering the document node.
   * Creates the RPC method definition and all request/response message structures
   * for fetching the required fields.
   *
   * @param node - The document node being entered
   */
  private onEnterDocument(node: DocumentNode): void {
    const requiredFieldsMethodName = createRequiredFieldsMethodName(
      this.objectType.name,
      this.requiredField.name,
      this.currentKeyFieldsString,
    );

    const requestMessageName = createRequestMessageName(requiredFieldsMethodName);
    const responseMessageName = createResponseMessageName(requiredFieldsMethodName);

    this.mapping[this.currentKeyFieldsString].rpc = {
      name: requiredFieldsMethodName,
      request: requestMessageName,
      response: responseMessageName,
    };

    this.rpcMethods.push({
      name: requiredFieldsMethodName,
      request: requestMessageName,
      response: responseMessageName,
    });

    // Request messages
    const contextMessageName = `${requiredFieldsMethodName}Context`;
    const requestMessage: ProtoMessage = {
      messageName: requestMessageName,
      fields: [
        {
          fieldName: 'context',
          typeName: contextMessageName,
          fieldNumber: 1,
          isRepeated: true,
          description: `${contextMessageName} provides the context for the required fields method ${requiredFieldsMethodName}.`,
        },
      ],
    };
    const requireArgsMessageName = `${requiredFieldsMethodName}Args`;
    if (this.requiredField.args.length > 0) {
      requestMessage.fields.push({
        fieldName: 'field_args',
        typeName: requireArgsMessageName,
        fieldNumber: 2,
        description: `${requireArgsMessageName} provides the field arguments for the required field with method ${requiredFieldsMethodName}.`,
      });
    }

    this.messageDefinitions.push(requestMessage);

    const fieldsMessageName = `${requiredFieldsMethodName}Fields`;
    const entityKeyRequestMessageName = createEntityLookupRequestKeyMessageName(
      this.objectType.name,
      this.currentKeyFieldsString,
    );

    this.messageDefinitions.push({
      messageName: contextMessageName,
      fields: [
        {
          fieldName: 'key',
          typeName: entityKeyRequestMessageName,
          fieldNumber: 1,
        },
        {
          fieldName: 'fields',
          typeName: fieldsMessageName,
          fieldNumber: 2,
        },
      ],
    });

    if (this.requiredField.args.length > 0) {
      const requireArgsMessage: ProtoMessage = {
        messageName: requireArgsMessageName,
        fields: this.requiredField.args.map((d, i): ProtoMessageField => {
          const protoType = this.getProtoType(d.type);
          return {
            fieldName: graphqlArgumentToProtoField(d.name),
            typeName: protoType.typeName,
            fieldNumber: i + 1,
            isRepeated: protoType.isRepeated,
            isOptional: protoType.isOptional,
          };
        }),
      };

      this.options.applyResolverMask?.(requireArgsMessage);
      this.messageDefinitions.push(requireArgsMessage);
    }

    // Define the prototype for the required fields message.
    // This will be added to the message definitions when the document is left.
    this.requiredFieldMessage = {
      messageName: fieldsMessageName,
      fields: [],
    };

    // Response messages
    const resultMessageName = `${requiredFieldsMethodName}Result`;
    this.messageDefinitions.push({
      messageName: responseMessageName,
      fields: [
        {
          fieldName: 'result',
          typeName: resultMessageName,
          fieldNumber: 1,
          isRepeated: true,
          description: `${resultMessageName} provides the result for the required fields method ${requiredFieldsMethodName}.`,
        },
      ],
    });

    // Get the type name from the required field
    const typeInfo = this.getProtoType(this.requiredField.type);

    this.messageDefinitions.push({
      messageName: resultMessageName,
      fields: [
        {
          fieldName: graphqlFieldToProtoField(this.requiredField.name),
          typeName: typeInfo.typeName,
          fieldNumber: 1,
          isRepeated: typeInfo.isRepeated,
          isOptional: typeInfo.isOptional,
        },
      ],
    });

    this.stack.push(this.requiredFieldMessage);
    this.current = this.requiredFieldMessage;
  }

  /**
   * Handles entering a field node during traversal.
   * Adds the field to the current proto message with appropriate type mapping.
   *
   * @param ctx - The visit context containing the field node and its ancestors
   * @throws Error if the field definition is not found on the current type
   */
  private onEnterField(ctx: VisitContext<FieldNode>): void {
    if (!this.current || ctx.node.name.value === '__typename') {
      return;
    }

    const fieldDefinition = this.fieldDefinition(ctx.node.name.value);
    if (!fieldDefinition) {
      throw new Error(`Field definition not found for field ${ctx.node.name.value}`);
    }

    let compositeType: CompositeMessageDefinition | undefined;
    if (this.isCompositeType(fieldDefinition.type)) {
      compositeType = this.handleCompositeType(fieldDefinition);
    }

    const protoFieldName = graphqlFieldToProtoField(fieldDefinition.name);

    // Check if field already exists to avoid duplicates when reusing nested messages
    if (this.current.fields.some((f) => f.fieldName === protoFieldName)) {
      return;
    }

    const typeInfo = this.getProtoType(fieldDefinition.type);
    this.current.fields.push({
      fieldName: protoFieldName,
      typeName: typeInfo.typeName,
      fieldNumber: this.current?.fields.length + 1,
      isRepeated: typeInfo.isRepeated,
      isOptional: typeInfo.isOptional,
      graphqlName: fieldDefinition.name,
      compositeType,
    });
  }

  /**
   * Handles entering an inline fragment node.
   * Pushes the current inline fragment onto the stack for nested fragment handling.
   *
   * @param ctx - The visit context containing the inline fragment node
   */
  private onEnterInlineFragment(ctx: VisitContext<InlineFragmentNode>): void {
    if (this.currentInlineFragment) {
      this.inlineFragmentStack.push(this.currentInlineFragment);
    }

    this.currentInlineFragment = ctx.node;
  }

  /**
   * Handles leaving an inline fragment node.
   * Records union member types when processing union type fragments.
   *
   * @param ctx - The visit context containing the inline fragment node
   */
  private onLeaveInlineFragment(ctx: VisitContext<InlineFragmentNode>): void {
    this.currentInlineFragment = this.inlineFragmentStack.pop() ?? undefined;
  }

  /**
   * Handles entering a selection set node.
   * Creates a new nested proto message for object type selections and updates
   * the current type context for proper field resolution.
   *
   * @param ctx - The visit context containing the selection set node and its parent
   */
  private onEnterSelectionSet(ctx: VisitContext<SelectionSetNode>): any {
    if (!ctx.parent || !this.current) {
      return false;
    }

    let currentType: GraphQLObjectType | undefined;
    if (this.isFieldNode(ctx.parent)) {
      currentType = this.findObjectTypeForField(ctx.parent.name.value) ?? undefined;
    } else if (this.isInlineFragmentNode(ctx.parent)) {
      const typeName = ctx.parent.typeCondition?.name.value;
      if (typeName) {
        currentType = this.findObjectType(typeName);
      }
    } else {
      return false;
    }

    if (!this.currentType || !currentType) {
      return false;
    }

    this.ancestors.push(this.currentType);
    this.currentType = currentType;

    if (!this.current.nestedMessages) {
      this.current.nestedMessages = [];
    }

    // Check if a nested message with the same name already exists
    const existingNested = this.current.nestedMessages.find((msg) => msg.messageName === this.currentType?.name);

    let nested: ProtoMessage;
    if (existingNested) {
      // Reuse the existing nested message to avoid duplicates
      nested = existingNested;
    } else {
      // Create a new nested message for the current type
      nested = {
        messageName: this.currentType?.name ?? '',
        fields: [],
      };
      this.current.nestedMessages.push(nested);
    }

    this.stack.push(this.current);
    this.current = nested;
  }

  /**
   * Handles leaving a selection set node.
   * Restores the previous type and message context when ascending the tree,
   * but only if onEnterSelectionSet actually pushed state.
   *
   * @param ctx - The visit context containing the selection set node
   */
  private onLeaveSelectionSet(ctx: VisitContext<SelectionSetNode>): void {
    this.currentType = this.ancestors.pop() ?? this.currentType;
    this.current = this.stack.pop();
  }

  /**
   * Handles composite types (interfaces and unions) by setting up the
   * appropriate composite type metadata on the current message.
   *
   * @param fieldDefinition - The field definition with a composite type
   */
  private handleCompositeType(fieldDefinition: GraphQLField<any, any, any>): CompositeMessageDefinition | undefined {
    if (!this.current) {
      return undefined;
    }
    const compositeType = getNamedType(fieldDefinition.type);

    if (isInterfaceType(compositeType)) {
      return {
        kind: CompositeMessageKind.INTERFACE,
        implementingTypes: this.schema.getImplementations(compositeType).objects.map((o) => o.name),
        typeName: compositeType.name,
      };
    }

    if (isUnionType(compositeType)) {
      return {
        kind: CompositeMessageKind.UNION,
        memberTypes: this.schema.getPossibleTypes(compositeType).map((t) => t.name),
        typeName: compositeType.name,
      };
    }

    return undefined;
  }

  /**
   * Type guard to check if a node is a FieldNode.
   *
   * @param node - The AST node or array of nodes to check
   * @returns True if the node is a FieldNode
   */
  private isFieldNode(node: ASTNode | ReadonlyArray<ASTNode>): node is FieldNode {
    if (Array.isArray(node)) {
      return false;
    }
    return (node as ASTNode).kind === Kind.FIELD;
  }

  /**
   * Type guard to check if a node is an InlineFragmentNode.
   *
   * @param node - The AST node or array of nodes to check
   * @returns True if the node is an InlineFragmentNode
   */
  private isInlineFragmentNode(node: ASTNode | ReadonlyArray<ASTNode>): node is InlineFragmentNode {
    if (Array.isArray(node)) {
      return false;
    }
    return (node as ASTNode).kind === Kind.INLINE_FRAGMENT;
  }

  /**
   * Finds the GraphQL object type for a field by looking up the field's return type.
   *
   * @param fieldName - The name of the field to look up
   * @returns The GraphQL object type if the field returns an object type, undefined otherwise
   */
  private findObjectTypeForField(fieldName: string): GraphQLObjectType | undefined {
    const fields = this.currentType?.getFields() ?? {};
    const field = fields[fieldName];
    if (!field) {
      return undefined;
    }

    const namedType = getNamedType(field.type);
    if (isObjectType(namedType)) {
      return namedType;
    }

    return undefined;
  }

  /**
   * Retrieves the field definition for a field name from the current type.
   *
   * @param fieldName - The name of the field to look up
   * @returns The GraphQL field definition, or undefined if not found
   */
  private fieldDefinition(fieldName: string): GraphQLField<any, any, any> | undefined {
    return this.currentType?.getFields()[fieldName];
  }

  /**
   * Finds a GraphQL object type by name from the schema's type map.
   *
   * @param typeName - The name of the type to find
   * @returns The GraphQL object type if found and is an object type, undefined otherwise
   */
  private findObjectType(typeName: string): GraphQLObjectType | undefined {
    const type = this.schema.getTypeMap()[typeName];
    if (!type) {
      return undefined;
    }

    if (!isObjectType(type)) {
      return undefined;
    }
    return type;
  }

  /**
   * Extracts the fields string from a @key directive's fields argument.
   *
   * @param directive - The @key directive node
   * @returns The fields string value, or empty string if not found
   */
  private getKeyFieldsString(directive: DirectiveNode): string {
    const fieldsArg = directive.arguments?.find((arg) => arg.name.value === 'fields');
    if (!fieldsArg) {
      return '';
    }

    return fieldsArg.value.kind === Kind.STRING ? fieldsArg.value.value : '';
  }

  /**
   * Checks if a GraphQL type is a composite type (interface or union).
   *
   * @param type - The GraphQL type to check
   * @returns True if the type is an interface or union type
   */
  private isCompositeType(type: GraphQLType): boolean {
    const namedType = getNamedType(type);
    return isInterfaceType(namedType) || isUnionType(namedType);
  }
}
