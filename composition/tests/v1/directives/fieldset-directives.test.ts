import { describe, expect, test } from 'vitest';
import {
  abstractTypeInKeyFieldSetErrorMessage,
  argumentsInKeyFieldSetErrorMessage,
  type ConfigurationData,
  duplicateFieldInFieldSetErrorMessage,
  externalEntityExtensionKeyFieldWarning,
  fieldAlreadyProvidedWarning,
  type FieldName,
  FIRST_ORDINAL,
  INTERFACE,
  invalidDirectiveError,
  invalidInlineFragmentTypeConditionErrorMessage,
  invalidProvidesOrRequiresDirectivesError,
  invalidSelectionOnUnionErrorMessage,
  invalidSelectionSetDefinitionErrorMessage,
  invalidSelectionSetErrorMessage,
  KEY,
  kindToNodeType,
  nonExternalConditionalFieldError,
  nonExternalConditionalFieldWarning,
  numberToOrdinal,
  OBJECT,
  parse,
  PROVIDES,
  QUERY,
  REQUIRES,
  requiresDefinedOnNonEntityFieldWarning,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  SCALAR,
  STRING_SCALAR,
  type Subgraph,
  type TypeName,
  undefinedFieldInFieldSetErrorMessage,
  unexpectedArgumentErrorMessage,
  UNION,
  unparsableFieldSetErrorMessage,
} from '../../../src';
import {
  EXTERNAL_DIRECTIVE,
  INACCESSIBLE_DIRECTIVE,
  KEY_DIRECTIVE,
  OPENFED_FIELD_SET,
  REQUIRES_DIRECTIVE,
  SCHEMA_QUERY_DEFINITION,
} from '../utils/utils';
import {
  createSubgraph,
  federateSubgraphsSuccess,
  normalizeString,
  normalizeSubgraphFailure,
  normalizeSubgraphSuccess,
  schemaToSortedNormalizedString,
} from '../../utils/utils';
import { Kind } from 'graphql';

describe('openfed_FieldSet tests', () => {
  describe('@key FieldSets', () => {
    test('that a complex key FieldSet is validated', () => {
      const { warnings } = normalizeSubgraphSuccess(naaaf, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(warnings).toHaveLength(0);
    });

    test('that referencing undefined arguments in the FieldSet returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaag, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          unexpectedArgumentErrorMessage(`id(undefinedArg: "hi")`, 'Entity.id', 'undefinedArg'),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that referencing defined arguments in the FieldSet returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaah, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          argumentsInKeyFieldSetErrorMessage(`id(undefinedArg: "hi")`, 'Entity.id'),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that including a field that defines an argument in the FieldSet returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaai, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [argumentsInKeyFieldSetErrorMessage(`id`, 'Entity.id')]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that including an undefined field in the FieldSet returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaaj, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          undefinedFieldInFieldSetErrorMessage(`name`, 'Entity', 'name'),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that including an interface in the FieldSet returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(subgraphL, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          abstractTypeInKeyFieldSetErrorMessage(`id`, 'Entity.id', INTERFACE, INTERFACE),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that including a Union in the FieldSet returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaak, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          abstractTypeInKeyFieldSetErrorMessage(`id`, 'Entity.id', UNION, UNION),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that an empty key returns a parse error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaal, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          unparsableFieldSetErrorMessage('', new Error(`Syntax Error: Expected Name, found "}".`)),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that an empty selection set returns a parse error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaam, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          unparsableFieldSetErrorMessage('id { }', new Error(`Syntax Error: Expected Name, found "}".`)),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a consecutive selection set returns a parse error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaan, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          unparsableFieldSetErrorMessage('id { { name } }', new Error(`Syntax Error: Expected Name, found "{".`)),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a selection set on a type without fields returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaao, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          invalidSelectionSetDefinitionErrorMessage('id { something }', ['Entity.id'], 'ID', SCALAR),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that an object-like without a selection set returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaap, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          invalidSelectionSetErrorMessage('id', ['Entity.id'], OBJECT, OBJECT),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a nested object-like without a selection set returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaaq, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          invalidSelectionSetErrorMessage(
            'id { object { object } }',
            ['AnotherObject.object'],
            'YetAnotherObject',
            OBJECT,
          ),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a duplicated field returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaar, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          duplicateFieldInFieldSetErrorMessage('id name age size id', 'Entity.id'),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a duplicated nested field returns an error', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaas, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', FIRST_ORDINAL, [
          duplicateFieldInFieldSetErrorMessage(
            'id { object { object { name } object { name } } }',
            'AnotherObject.object',
          ),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that __typename is a valid key', () => {
      const { schema, warnings } = normalizeSubgraphSuccess(naaad, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          KEY_DIRECTIVE +
            `
          type Entity @key(fields: "__typename") {
            id: ID!
          }
        ` +
            OPENFED_FIELD_SET,
        ),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that an error is returned if a selection is made on __typename', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaae, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(KEY, 'Entity', numberToOrdinal(1), [
          invalidSelectionSetDefinitionErrorMessage(
            '__typename { __typename } ',
            ['Entity.__typename'],
            STRING_SCALAR,
            kindToNodeType(Kind.SCALAR_TYPE_DEFINITION),
          ),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that __typename keys create an entity link between subgraphs', () => {
      const { federatedGraphSchema, warnings } = federateSubgraphsSuccess(
        [sbaaa, sbaab],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(0);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            `
          type Entity {
            id: ID!
            name: String!
          }
          
          type Query {
            entities: [Entity!]!
          }
        `,
        ),
      );
    });

    test('that __typename keys create an implicit entity link between subgraphs', () => {
      const { federatedGraphSchema, warnings } = federateSubgraphsSuccess(
        [sbaac, sbaad],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(0);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            `
          type Entity {
            id: ID!
            name: String!
          }
          
          type Query {
            entities: [Entity!]!
          }
        `,
        ),
      );
    });
  });

  describe('@requires FieldSets', () => {
    test('that a warning is returned for an unconditionally provided @external field that is also required', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        subgraphA,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              isRootNode: true,
              fieldNames: new Set<string>(['id', 'name']),
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(2);
      expect(warnings).toStrictEqual([
        externalEntityExtensionKeyFieldWarning('Entity', 'id', ['Entity.id'], subgraphA.name),
        fieldAlreadyProvidedWarning('Entity.id', REQUIRES, 'Entity.name', subgraphA.name),
      ]);
    });

    test('that a @requires directive is ignored when declared on a non-entity parent', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        naaat,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Object',
            {
              fieldNames: new Set<string>(['id', 'name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(2);
      expect(warnings[0]).toStrictEqual(requiresDefinedOnNonEntityFieldWarning(`Object.name`, naaat.name));
      expect(warnings[1]).toStrictEqual(
        nonExternalConditionalFieldWarning('Object.name', naaat.name, 'Object.id', 'id', REQUIRES),
      );
    });

    test('that a @requires FieldSet supports an immediate inline fragment', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        naaau,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<string>(['name']),
              fieldNames: new Set<string>(['id', 'age']),
              isRootNode: true,
              keys: [{ fieldName: '', selectionSet: 'id' }],
              requires: [{ fieldName: 'age', selectionSet: '... on Entity { name }' }],
              typeName: 'Entity',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet returns an error for an invalid inline fragment', () => {
      const { errors, warnings } = normalizeSubgraphFailure(subgraphO, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidProvidesOrRequiresDirectivesError(REQUIRES, [
          ` On field "Entity.age":\n -` +
            invalidInlineFragmentTypeConditionErrorMessage('... on I { name }', [], 'I', OBJECT, 'Entity', INTERFACE),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet supports multiple inline fragments', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        subgraphP,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<string>(['name']),
              fieldNames: new Set<string>(['id', 'age']),
              isRootNode: true,
              keys: [{ fieldName: '', selectionSet: 'id' }],
              requires: [{ fieldName: 'age', selectionSet: 'name { ... on I { ... on I { name } } }' }],
              typeName: 'Entity',
            },
          ],
          [
            'I',
            {
              fieldNames: new Set<string>(['name']),
              isRootNode: false,
              typeName: 'I',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet supports an inline fragment with a valid type condition', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        naaav,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<string>(['interface']),
              fieldNames: new Set<string>(['id', 'age']),
              isRootNode: true,
              keys: [{ fieldName: '', selectionSet: 'id' }],
              requires: [{ fieldName: 'age', selectionSet: 'interface { ... on Object { age } }' }],
              typeName: 'Entity',
            },
          ],
          [
            'I',
            {
              fieldNames: new Set<string>(['name']),
              isRootNode: false,
              typeName: 'I',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['name', 'age']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet returns an error for an inline fragment with an invalid type condition on an interface', () => {
      const { errors, warnings } = normalizeSubgraphFailure(subgraphQ, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidProvidesOrRequiresDirectivesError(REQUIRES, [
          ` On field "Entity.age":\n -` +
            invalidInlineFragmentTypeConditionErrorMessage(
              'interface { ... on Object { age } }',
              ['Entity.interface'],
              OBJECT,
              INTERFACE,
              'I',
              OBJECT,
            ),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet supports an inline fragment with a valid type condition on a union', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        naaaw,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<string>(['union']),
              fieldNames: new Set<string>(['id', 'age']),
              isRootNode: true,
              keys: [{ fieldName: '', selectionSet: 'id' }],
              requires: [{ fieldName: 'age', selectionSet: 'union { ... on Object { age } }' }],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['name', 'age']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet returns an error if a union does not define a fragment', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaax, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidProvidesOrRequiresDirectivesError(REQUIRES, [
          ` On field "Entity.name":\n -` + invalidSelectionOnUnionErrorMessage('union { name }', ['Entity.union'], 'U'),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet returns an error for an inline fragment with an invalid type condition on a union', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaay, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidProvidesOrRequiresDirectivesError(REQUIRES, [
          ` On field "Entity.age":\n -` +
            invalidInlineFragmentTypeConditionErrorMessage(
              'union { ... on AnotherObject { age } }',
              ['Entity.union'],
              'AnotherObject',
              UNION,
              'U',
              OBJECT,
            ),
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet allows undefined optional arguments', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        naaaz,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<string>(['object']),
              fieldNames: new Set<string>(['id', 'age']),
              isRootNode: true,
              keys: [{ fieldName: '', selectionSet: 'id' }],
              requires: [{ fieldName: 'age', selectionSet: 'object { name }' }],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet allows defined optional arguments', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        nbaaa,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<string>(['object']),
              fieldNames: new Set<string>(['id', 'age']),
              isRootNode: true,
              keys: [{ fieldName: '', selectionSet: 'id' }],
              requires: [{ fieldName: 'age', selectionSet: 'object(arg: "string") { name }' }],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a @requires FieldSet allows inline fragments #1', () => {
      const { configurationDataByTypeName, schema, warnings } = normalizeSubgraphSuccess(
        subgraphH,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            EXTERNAL_DIRECTIVE +
            INACCESSIBLE_DIRECTIVE +
            KEY_DIRECTIVE +
            REQUIRES_DIRECTIVE +
            `
            type Entity @key(fields: "id") {
              id: ID!
              interface: InterfaceOne @external
              requirerOne: String! @requires(fields: "interface {
                ... on InterfaceTwo {
                  ... on ObjectOne {
                    isObjectOne
                  }
                  name
                  ... on ObjectTwo {
                    isObjectTwo
                  }
                }
                age
              }")
              requirerTwo: String! @requires(fields: "interface {
                ... on InterfaceOne {
                  age
                }
              }")
            }

            interface InterfaceOne {
              age: Int!
            }

            interface InterfaceTwo implements InterfaceOne {
              age: Int!
              name: String!
            }

            type ObjectOne implements InterfaceOne & InterfaceTwo @inaccessible {
              age: Int!
              isObjectOne: Boolean!
              name: String!
            }

            type ObjectTwo implements InterfaceOne & InterfaceTwo {
              age: Int!
              isObjectTwo: Boolean!
              name: String!
            }

            type Query {
              entity: Entity!
            }
          ` +
            OPENFED_FIELD_SET,
        ),
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Query',
            {
              fieldNames: new Set<string>(['entity']),
              isRootNode: true,
              typeName: 'Query',
            },
          ],
          [
            'Entity',
            {
              externalFieldNames: new Set<string>(['interface']),
              fieldNames: new Set<string>(['id', 'requirerOne', 'requirerTwo']),
              isRootNode: true,
              keys: [{ fieldName: '', selectionSet: 'id' }],
              requires: [
                {
                  fieldName: 'requirerOne',
                  selectionSet:
                    'interface { age ... on InterfaceTwo { name ... on ObjectOne { isObjectOne } ... on ObjectTwo { isObjectTwo } } }',
                },
                { fieldName: 'requirerTwo', selectionSet: 'interface { ... on InterfaceOne { age } }' },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'InterfaceOne',
            {
              fieldNames: new Set<string>(['age']),
              isRootNode: false,
              typeName: 'InterfaceOne',
            },
          ],
          [
            'InterfaceTwo',
            {
              fieldNames: new Set<string>(['age', 'name']),
              isRootNode: false,
              typeName: 'InterfaceTwo',
            },
          ],
          [
            'ObjectOne',
            {
              fieldNames: new Set<string>(['age', 'name', 'isObjectOne']),
              isRootNode: false,
              typeName: 'ObjectOne',
            },
          ],
          [
            'ObjectTwo',
            {
              fieldNames: new Set<string>(['age', 'name', 'isObjectTwo']),
              isRootNode: false,
              typeName: 'ObjectTwo',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a warning is returned if a provided __typename is required in a V1 subgraph', () => {
      const { configurationDataByTypeName, schema, warnings } = normalizeSubgraphSuccess(
        naaaa,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toStrictEqual(
        nonExternalConditionalFieldWarning('Entity.name', naaaa.name, 'Entity.__typename', '__typename', REQUIRES),
      );
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${KEY_DIRECTIVE}
          ${REQUIRES_DIRECTIVE}
          type Entity @key(fields: "id") {
            id: ID!
            name: String! @requires(fields: "__typename")
          }
          ${OPENFED_FIELD_SET}
        `),
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<FieldName>(['id', 'name']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
        ]),
      );
    });

    test('that an error is returned if a provided __typename is required in a V2 subgraph', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaab, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(warnings).toHaveLength(0);
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        nonExternalConditionalFieldError({
          directiveCoords: 'Entity.name',
          directiveName: REQUIRES,
          fieldSet: '__typename',
          subgraphName: naaab.name,
          targetCoords: 'Entity.__typename',
        }),
      );
    });

    test('that a required __typename is valid in a V1 subgraph', () => {
      const { configurationDataByTypeName, schema, warnings } = normalizeSubgraphSuccess(
        saaaa,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(0);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            EXTERNAL_DIRECTIVE +
            KEY_DIRECTIVE +
            REQUIRES_DIRECTIVE +
            `
          type Entity @key(fields: "id") {
            id: ID!
            name: String! @requires(fields: "object { __typename }")
            object: Object! @external
          }
          
          type Object {
            name: String!
          }
          
          type Query {
            entities: [Entity!]!
          }
          ` +
            OPENFED_FIELD_SET,
        ),
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<FieldName>(['object']),
              fieldNames: new Set<FieldName>(['id', 'name']),
              isRootNode: true,
              requires: [
                {
                  fieldName: 'name',
                  selectionSet: 'object { __typename }',
                },
              ],
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            QUERY,
            {
              fieldNames: new Set<FieldName>(['entities']),
              isRootNode: true,
              typeName: QUERY,
            },
          ],
        ]),
      );
    });

    test('that a warning is returned if a nested provided __typename is required in a V1 subgraph #1', () => {
      const { configurationDataByTypeName, schema, warnings } = normalizeSubgraphSuccess(
        saaab,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toStrictEqual(
        nonExternalConditionalFieldWarning(
          'Entity.name',
          saaab.name,
          'Object.__typename',
          'object { __typename }',
          REQUIRES,
        ),
      );
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            KEY_DIRECTIVE +
            REQUIRES_DIRECTIVE +
            `
          type Entity @key(fields: "id") {
            id: ID!
            name: String! @requires(fields: "object { __typename }")
            object: Object!
          }
          
          type Object {
            name: String!
          }
          
          type Query {
            entities: [Entity!]!
          }
          ` +
            OPENFED_FIELD_SET,
        ),
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<FieldName>(['id', 'name', 'object']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            QUERY,
            {
              fieldNames: new Set<FieldName>(['entities']),
              isRootNode: true,
              typeName: QUERY,
            },
          ],
        ]),
      );
    });

    test('that a warning is returned if a nested provided __typename is required in a V1 subgraph #2', () => {
      const { configurationDataByTypeName, schema, warnings } = normalizeSubgraphSuccess(
        saaac,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(2);
      expect(warnings[0]).toStrictEqual(
        nonExternalConditionalFieldWarning(
          'Entity.name',
          saaac.name,
          'Object.__typename',
          'object { __typename name }',
          REQUIRES,
        ),
      );
      expect(warnings[1]).toStrictEqual(
        nonExternalConditionalFieldWarning(
          'Entity.name',
          saaac.name,
          'Object.name',
          'object { __typename name }',
          REQUIRES,
        ),
      );
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            KEY_DIRECTIVE +
            REQUIRES_DIRECTIVE +
            `
          type Entity @key(fields: "id") {
            id: ID!
            name: String! @requires(fields: "object { __typename name }")
            object: Object!
          }
          
          type Object {
            name: String!
          }
          
          type Query {
            entities: [Entity!]!
          }
          ` +
            OPENFED_FIELD_SET,
        ),
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<FieldName>(['id', 'name', 'object']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            QUERY,
            {
              fieldNames: new Set<FieldName>(['entities']),
              isRootNode: true,
              typeName: QUERY,
            },
          ],
        ]),
      );
    });

    test('that a warning is returned if a nested provided __typename is required in a V1 subgraph #3', () => {
      const { configurationDataByTypeName, schema, warnings } = normalizeSubgraphSuccess(
        saaad,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toStrictEqual(
        nonExternalConditionalFieldWarning(
          'Entity.name',
          saaad.name,
          'Object.__typename',
          'object { __typename name }',
          REQUIRES,
        ),
      );
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            EXTERNAL_DIRECTIVE +
            KEY_DIRECTIVE +
            REQUIRES_DIRECTIVE +
            `
          type Entity @key(fields: "id") {
            id: ID!
            name: String! @requires(fields: "object { __typename name }")
            object: Object!
          }
          
          type Object {
            name: String! @external
          }
          
          type Query {
            entities: [Entity!]!
          }
          ` +
            OPENFED_FIELD_SET,
        ),
      );
      expect(configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<FieldName>(['id', 'name', 'object']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              requires: [
                {
                  fieldName: 'name',
                  selectionSet: 'object { __typename name }',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              externalFieldNames: new Set<FieldName>(['name']),
              fieldNames: new Set<FieldName>(),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            QUERY,
            {
              fieldNames: new Set<FieldName>(['entities']),
              isRootNode: true,
              typeName: QUERY,
            },
          ],
        ]),
      );
    });

    test('that a nested __typename can be required', () => {
      const { federatedGraphSchema, subgraphConfigBySubgraphName, warnings } = federateSubgraphsSuccess(
        [saaaa, saaae],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(0);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            `
          type Entity {
            id: ID!
            name: String!
            object: Object!
          }
          
          type Object {
            name: String!
          }
          
          type Query {
            entities: [Entity!]!
          }
          `,
        ),
      );
      const saaaaConfig = subgraphConfigBySubgraphName.get(saaaa.name);
      expect(saaaaConfig).toBeDefined();
      expect(saaaaConfig!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<FieldName>(['object']),
              fieldNames: new Set<FieldName>(['id', 'name']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              requires: [
                {
                  fieldName: 'name',
                  selectionSet: 'object { __typename }',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            QUERY,
            {
              fieldNames: new Set<FieldName>(['entities']),
              isRootNode: true,
              typeName: QUERY,
            },
          ],
        ]),
      );
      const saaaeConfig = subgraphConfigBySubgraphName.get(saaae.name);
      expect(saaaeConfig).toBeDefined();
      expect(saaaeConfig!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<FieldName>(['id', 'object']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['name']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
    });

    test('that an error is returned if a selection set is added to __typename', () => {
      const { errors, warnings } = normalizeSubgraphFailure(naaac, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toStrictEqual(
        nonExternalConditionalFieldWarning(
          'Entity.name',
          naaac.name,
          'Entity.__typename',
          '__typename { __typename }',
          REQUIRES,
        ),
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidProvidesOrRequiresDirectivesError(REQUIRES, [
          ` On field "Entity.name":\n -` +
            invalidSelectionSetDefinitionErrorMessage(
              '__typename { __typename }',
              ['Entity.__typename'],
              STRING_SCALAR,
              kindToNodeType(Kind.SCALAR_TYPE_DEFINITION),
            ),
        ]),
      );
    });

    test('that __typename is valid on a Union', () => {
      const a = createSubgraph(
        'a',
        `
        type Entity @key(fields: "id") @shareable {
          id: ID!
          name: String! @requires(fields: "union { __typename }")
          union: Union! @external
        }
        
        type Object @shareable {
          id: ID!
        }
        
        type Query {
          entities: [Entity!]!
        }
        
        union Union = Object
        `,
      );
      const b = createSubgraph(
        'b',
        `
        type Entity @key(fields: "id") @shareable {
          id: ID!
          union: Union!
        }
        
        type Object @shareable {
          id: ID!
        }
        
        union Union = Object
        `,
      );
      const { federatedGraphClientSchema, federatedGraphSchema, subgraphConfigBySubgraphName, warnings } =
        federateSubgraphsSuccess([a, b], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(warnings).toHaveLength(0);
      expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
        normalizeString(
          `
          ${SCHEMA_QUERY_DEFINITION}
          
        type Entity {
          id: ID!
          name: String!
          union: Union!
        }
        
        type Object {
          id: ID!
        }
        
        type Query {
          entities: [Entity!]!
        }
        
        union Union = Object
          `,
        ),
      );
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(
          `
          ${SCHEMA_QUERY_DEFINITION}
          
        type Entity {
          id: ID!
          name: String!
          union: Union!
        }
        
        type Object {
          id: ID!
        }
        
        type Query {
          entities: [Entity!]!
        }
        
        union Union = Object
          `,
        ),
      );
      const aConfig = subgraphConfigBySubgraphName.get(a.name);
      expect(aConfig).toBeDefined();
      expect(aConfig!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<FieldName>(['union']),
              fieldNames: new Set<FieldName>(['id', 'name']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              requires: [
                {
                  fieldName: 'name',
                  selectionSet: 'union { __typename }',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['id']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            QUERY,
            {
              fieldNames: new Set<FieldName>(['entities']),
              isRootNode: true,
              typeName: QUERY,
            },
          ],
        ]),
      );
      const bConfig = subgraphConfigBySubgraphName.get(b.name);
      expect(bConfig).toBeDefined();
      expect(bConfig!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<FieldName>(['id', 'union']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['id']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
    });

    test('that __typename is valid on a Union with another selection', () => {
      const a = createSubgraph(
        'a',
        `
        type Entity @key(fields: "id") @shareable {
          id: ID!
          name: String! @requires(fields: "union { __typename ... on Object { id } }")
          union: Union! @external
        }
        
        type Object @shareable {
          id: ID!
        }
        
        type Query {
          entities: [Entity!]!
        }
        
        union Union = Object
        `,
      );
      const b = createSubgraph(
        'b',
        `
        type Entity @key(fields: "id") @shareable {
          id: ID!
          union: Union!
        }
        
        type Object @shareable {
          id: ID!
        }
        
        union Union = Object
        `,
      );
      const { federatedGraphClientSchema, federatedGraphSchema, subgraphConfigBySubgraphName, warnings } =
        federateSubgraphsSuccess([a, b], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(warnings).toHaveLength(0);
      expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
        normalizeString(
          `
          ${SCHEMA_QUERY_DEFINITION}
          
        type Entity {
          id: ID!
          name: String!
          union: Union!
        }
        
        type Object {
          id: ID!
        }
        
        type Query {
          entities: [Entity!]!
        }
        
        union Union = Object
          `,
        ),
      );
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(
          `
          ${SCHEMA_QUERY_DEFINITION}
          
        type Entity {
          id: ID!
          name: String!
          union: Union!
        }
        
        type Object {
          id: ID!
        }
        
        type Query {
          entities: [Entity!]!
        }
        
        union Union = Object
          `,
        ),
      );
      const aConfig = subgraphConfigBySubgraphName.get(a.name);
      expect(aConfig).toBeDefined();
      expect(aConfig!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              externalFieldNames: new Set<FieldName>(['union']),
              fieldNames: new Set<FieldName>(['id', 'name']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              requires: [
                {
                  fieldName: 'name',
                  selectionSet: 'union { __typename ... on Object { id } }',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['id']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            QUERY,
            {
              fieldNames: new Set<FieldName>(['entities']),
              isRootNode: true,
              typeName: QUERY,
            },
          ],
        ]),
      );
      const bConfig = subgraphConfigBySubgraphName.get(b.name);
      expect(bConfig).toBeDefined();
      expect(bConfig!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<FieldName>(['id', 'union']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<FieldName>(['id']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
    });
  });

  describe('Router configuration tests', () => {
    test('that a field that forms part of a @requires field set cannot be used as an implicit key', () => {
      const { subgraphConfigBySubgraphName, warnings } = federateSubgraphsSuccess(
        [subgraphD, subgraphE],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      const d = subgraphConfigBySubgraphName.get(subgraphD.name);
      expect(d!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Query',
            {
              fieldNames: new Set<string>(['entity']),
              isRootNode: true,
              typeName: 'Query',
            },
          ],
          [
            'Entity',
            {
              fieldNames: new Set<string>(['id', 'name', 'object']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { id } }',
                },
              ],
              requires: [
                {
                  fieldName: 'name',
                  selectionSet: 'object { nestedObject { name } }',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['nestedObject']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            'NestedObject',
            {
              externalFieldNames: new Set<string>(['name']),
              fieldNames: new Set<string>(['id']),
              isRootNode: false,
              typeName: 'NestedObject',
            },
          ],
        ]),
      );
      expect(d).toBeDefined();
      const e = subgraphConfigBySubgraphName.get(subgraphE.name);
      expect(e).toBeDefined();
      expect(e!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<string>(['id', 'object', 'age']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { id } }',
                },
                {
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { name } }',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['nestedObject']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            'NestedObject',
            {
              fieldNames: new Set<string>(['id', 'name']),
              isRootNode: false,
              typeName: 'NestedObject',
            },
          ],
        ]),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that non-external v1 fields that form part of a @requires field set are treated as non-conditional but return a warning', () => {
      const { subgraphConfigBySubgraphName, warnings } = federateSubgraphsSuccess(
        [subgraphE, subgraphF],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toStrictEqual(
        nonExternalConditionalFieldWarning(
          'Entity.name',
          'subgraph-f',
          'NestedObject.name',
          'object { nestedObject { name } }',
          REQUIRES,
        ),
      );
      expect(warnings[0].subgraph.name).toBe('subgraph-f');
      const eConfig = subgraphConfigBySubgraphName.get(subgraphE.name);
      expect(eConfig).toBeDefined();
      expect(eConfig!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<string>(['id', 'object', 'age']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { id } }',
                },
                {
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { name } }',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['nestedObject']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            'NestedObject',
            {
              fieldNames: new Set<string>(['id', 'name']),
              isRootNode: false,
              typeName: 'NestedObject',
            },
          ],
        ]),
      );
      const f = subgraphConfigBySubgraphName.get(subgraphF.name);
      expect(f).toBeDefined();
      expect(f!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Query',
            {
              fieldNames: new Set<string>(['entity']),
              isRootNode: true,
              typeName: 'Query',
            },
          ],
          [
            'Entity',
            {
              fieldNames: new Set<string>(['id', 'name', 'object']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { id } }',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { name } }',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['nestedObject']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            'NestedObject',
            {
              fieldNames: new Set<string>(['id', 'name']),
              isRootNode: false,
              typeName: 'NestedObject',
            },
          ],
        ]),
      );
    });

    test('that non-external v1 fields that form part of a @provides field set are treated as non-conditional but return a warning', () => {
      const { subgraphConfigBySubgraphName, warnings } = federateSubgraphsSuccess(
        [subgraphE, subgraphG],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toStrictEqual(
        nonExternalConditionalFieldWarning(
          'Query.entity',
          'subgraph-g',
          'NestedObject.name',
          'object { nestedObject { name } }',
          PROVIDES,
        ),
      );
      expect(warnings[0].subgraph.name).toBe('subgraph-g');
      const e = subgraphConfigBySubgraphName.get(subgraphE.name);
      expect(e).toBeDefined();
      expect(e!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Entity',
            {
              fieldNames: new Set<string>(['id', 'object', 'age']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { id } }',
                },
                {
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { name } }',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['nestedObject']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            'NestedObject',
            {
              fieldNames: new Set<string>(['id', 'name']),
              isRootNode: false,
              typeName: 'NestedObject',
            },
          ],
        ]),
      );
      const g = subgraphConfigBySubgraphName.get(subgraphG.name);
      expect(g).toBeDefined();
      expect(g!.configurationDataByTypeName).toStrictEqual(
        new Map<TypeName, ConfigurationData>([
          [
            'Query',
            {
              fieldNames: new Set<string>(['entity']),
              isRootNode: true,
              typeName: 'Query',
            },
          ],
          [
            'Entity',
            {
              fieldNames: new Set<string>(['id', 'name', 'object']),
              isRootNode: true,
              keys: [
                {
                  fieldName: '',
                  selectionSet: 'id',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { id } }',
                },
                {
                  disableEntityResolver: true,
                  fieldName: '',
                  selectionSet: 'id object { nestedObject { name } }',
                },
              ],
              typeName: 'Entity',
            },
          ],
          [
            'Object',
            {
              fieldNames: new Set<string>(['nestedObject']),
              isRootNode: false,
              typeName: 'Object',
            },
          ],
          [
            'NestedObject',
            {
              fieldNames: new Set<string>(['id', 'name']),
              isRootNode: false,
              typeName: 'NestedObject',
            },
          ],
        ]),
      );
    });
  });
});

const subgraphA: Subgraph = {
  name: 'subgraph-a',
  url: '',
  definitions: parse(`
    extend type Entity @key(fields: "id") {
      id: ID! @external
      name: String! @requires(fields: "id")
    }
  `),
};

const subgraphD: Subgraph = {
  name: 'subgraph-d',
  url: '',
  definitions: parse(`
    type Query {
      entity: Entity!
    }
    
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "object { nestedObject { name } }")
      object: Object! @shareable
    }
    
    type Object {
      nestedObject: NestedObject! @shareable
    }
    
    type NestedObject @shareable {
      id: ID!
      name: String! @external
    }
  `),
};

const subgraphE: Subgraph = {
  name: 'subgraph-e',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id object { nestedObject { id } }") @key(fields: "id object { nestedObject { name } }") {
      id: ID!
      object: Object!
      age: Int!
    }
    
    type Object {
      nestedObject: NestedObject!
    }
    
    type NestedObject {
      id: ID!
      name: String!
    }
  `),
};

const subgraphF: Subgraph = {
  name: 'subgraph-f',
  url: '',
  definitions: parse(`
    schema {
      query: Queries  
    }
    
    type Queries {
      entity: Entity!
    }
    
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "object { nestedObject { name } }")
      object: Object!
    }
    
    type Object {
      nestedObject: NestedObject!
    }
    
    type NestedObject {
      id: ID!
      name: String!
    }
  `),
};

const subgraphG: Subgraph = {
  name: 'subgraph-g',
  url: '',
  definitions: parse(`
    schema {
      query: Queries  
    }
    
    type Queries {
      entity: Entity! @provides(fields: "object { nestedObject { name } }")
    }
    
    type Entity @key(fields: "id") {
      id: ID!
      name: String!
      object: Object!
    }
    
    type Object {
      nestedObject: NestedObject!
    }
    
    type NestedObject {
      id: ID!
      name: String!
    }
  `),
};

const subgraphH: Subgraph = {
  name: 'subgraph-h',
  url: '',
  definitions: parse(`
    type Query {
      entity: Entity!
    }

    type Entity @key(fields: "id") {
      id: ID!
      interface: InterfaceOne @external
      requirerOne: String!
      @requires(
        fields: "interface { ... on InterfaceTwo { ... on ObjectOne { isObjectOne } name ... on ObjectTwo { isObjectTwo } } age }"
      )
      requirerTwo: String!
      @requires(
        fields: "interface { ... on InterfaceOne { age } }"
      )
    }

    interface InterfaceOne {
      age: Int!
    }

    interface InterfaceTwo implements InterfaceOne {
      age: Int!
      name: String!
    }

    type ObjectOne implements InterfaceOne & InterfaceTwo @inaccessible {
      age: Int!
      name: String!
      isObjectOne: Boolean!
    }

    type ObjectTwo implements InterfaceOne & InterfaceTwo {
      age: Int!
      name: String!
      isObjectTwo: Boolean!
    }
  `),
};

const subgraphL: Subgraph = {
  name: 'subgraph-l',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: Interface!
    }

    interface Interface {
      name: String!
    }
    
    type Object implements Interface {
      name: String!
    }
  `),
};

const subgraphO: Subgraph = {
  name: 'subgraph-o',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: I!
      age: Int! @requires(fields: "... on I { name }")
    }

    interface I {
      name: String!
    }
    
    type Object implements I {
      name: String!
    }
  `),
};

const subgraphP: Subgraph = {
  name: 'subgraph-p',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: I! @external
      age: Int! @requires(fields: "name { ... on I { ... on I { name } } }")
    }

    interface I {
      name: String!
    }
    
    type Object implements I {
      name: String!
    }
  `),
};

const subgraphQ: Subgraph = {
  name: 'subgraph-q',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      interface: I!
      age: Int! @requires(fields: "interface { ... on Object { age } }")
    }

    interface I {
      name: String!
    }

    type Object {
      name: String!
      age: Int!
    }
    
    type Implementation implements I {
      name: String!
    }
  `),
};

const naaaa: Subgraph = {
  name: 'naaaa',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "__typename")
    }
  `),
};

const naaab: Subgraph = {
  name: 'naaab',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") @shareable {
      id: ID!
      name: String! @requires(fields: "__typename")
    }
  `),
};

const naaac: Subgraph = {
  name: 'naaac',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "__typename { __typename }")
    }
  `),
};

const naaad: Subgraph = {
  name: 'naaad',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "__typename") {
      id: ID!
    }
  `),
};

const naaae: Subgraph = {
  name: 'naaae',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "__typename { __typename } ") {
      id: ID!
    }
  `),
};

const naaaf: Subgraph = {
  name: 'naaaf',
  url: '',
  definitions: parse(`
    scalar DateTime
    
    type Rating {
      comments: [PostBody]
      stars: Float!
    }
    
    type PostBody {
      author: String!
      date: DateTime!
      content: String!
    }

    type Post {
      title: String!
      body: PostBody!
      rating: Rating
    }

    type Entity @key(fields: """
      posts {
        rating {
          stars,
          comments {
            content,
            author
          },
        },
        title,
        body {
          author,
          date,
          content,
        },
      },
      name,
      id,
    """) {
      id: String!
      name: String!
      posts: [Post]
    }
  `),
};

const naaag: Subgraph = {
  name: 'naaag',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id(undefinedArg: \\"hi\\")") {
      id: ID!
    }
  `),
};

const naaah: Subgraph = {
  name: 'naaah',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id(undefinedArg: \\"hi\\")") {
      id(undefinedArg: String!): ID!
    }
  `),
};

const naaai: Subgraph = {
  name: 'naaai',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id(undefinedArg: String!): ID!
    }
  `),
};

const naaaj: Subgraph = {
  name: 'naaaj',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "name") {
      id: ID!
    }
  `),
};

const naaak: Subgraph = {
  name: 'naaak',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: Union!
    }
    
    type ObjectOne {
      name: String!
    }
    
    type ObjectTwo {
      name: String!
    }
    
    union Union = ObjectOne | ObjectTwo
  `),
};

const naaal: Subgraph = {
  name: 'naaal',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "") {
      id: ID!
    }
  `),
};

const naaam: Subgraph = {
  name: 'naaam',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id { }") {
      id: Object!
    }
    
    type Object {
      name: String!
    }
  `),
};

const naaan: Subgraph = {
  name: 'naaan',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id { { name } }") {
      id: Object!
    }
    
    type Object {
      name: String!
    }
  `),
};

const naaao: Subgraph = {
  name: 'naaao',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id { something }") {
      id: ID!
    }
  `),
};

const naaap: Subgraph = {
  name: 'naaap',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: Object!
    }
    
    type Object {
      name: String!
    }
  `),
};

const naaaq: Subgraph = {
  name: 'naaaq',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id { object { object } }") {
      id: Object!
    }
    
    type Object {
      object: AnotherObject!
    }
    
    type AnotherObject {
      object: YetAnotherObject!
    }
    
    type YetAnotherObject {
      name: String!
    }
  `),
};

const naaar: Subgraph = {
  name: 'naaar',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id name age size id") {
      id: ID!
      name: String!
      age: Int!
      size: Float!
    }
  `),
};

const naaas: Subgraph = {
  name: 'naaas',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id { object { object { name } object { name } } }") {
      id: Object!
    }
    
    type Object {
      object: AnotherObject!
    }
    
    type AnotherObject {
      object: YetAnotherObject!
    }
    
    type YetAnotherObject {
      name: String!
    }
  `),
};

const naaat: Subgraph = {
  name: 'naaat',
  url: '',
  definitions: parse(`
    type Object {
      id: ID!
      name: Object! @requires(fields: "id")
    }
  `),
};

const naaau: Subgraph = {
  name: 'naaau',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @external
      age: Int! @requires(fields: "... on Entity { name }")
    }
  `),
};

const naaav: Subgraph = {
  name: 'naaav',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      interface: I! @external
      age: Int! @requires(fields: "interface { ... on Object { age } }")
    }
    
    interface I {
      name: String!
    }
    
    type Object implements I {
      name: String!
      age: Int!
    }
  `),
};

const naaaw: Subgraph = {
  name: 'naaaw',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      union: U! @external
      age: Int! @requires(fields: "union { ... on Object { age } }")
    }
    
    union U = Object
    
    type Object {
      name: String!
      age: Int!
    }
  `),
};

const naaax: Subgraph = {
  name: 'naaax',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      union: U @external
      name: String! @requires(fields: "union { name }")
    }
    
    union U = Object
    
    type Object {
      name: String!
    }
  `),
};

const naaay: Subgraph = {
  name: 'naaay',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      union: U! @external
      age: Int! @requires(fields: "union { ... on AnotherObject { age } }")
    }
    
    union U = Object
    
    type Object {
      name: String!
      age: Int!
    }
    
    type AnotherObject {
      name: String!
    }
  `),
};

const naaaz: Subgraph = {
  name: 'naaaz',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      object(arg: String): Object! @external
      age: Int! @requires(fields: "object { name }")
    }

    type Object {
      name: String!
    }
  `),
};

const nbaaa: Subgraph = {
  name: 'nbaaa',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      object(arg: String): Object! @external
      age: Int! @requires(fields: "object(arg: \\"string\\") { name }")
    }

    type Object {
      name: String!
    }
  `),
};

const saaaa: Subgraph = {
  name: 'saaaa',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "object { __typename }")
      object: Object! @external
    }

    type Object {
      name: String!
    }
    
    type Query {
      entities: [Entity!]!
    }
  `),
};

const saaab: Subgraph = {
  name: 'saaab',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "object { __typename }")
      object: Object!
    }

    type Object {
      name: String!
    }
    
    type Query {
      entities: [Entity!]!
    }
  `),
};

const saaac: Subgraph = {
  name: 'saaac',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "object { __typename name }")
      object: Object!
    }

    type Object {
      name: String!
    }
    
    type Query {
      entities: [Entity!]!
    }
  `),
};

const saaad: Subgraph = {
  name: 'saaad',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      name: String! @requires(fields: "object { __typename name }")
      object: Object!
    }

    type Object {
      name: String! @external
    }
    
    type Query {
      entities: [Entity!]!
    }
  `),
};

const saaae: Subgraph = {
  name: 'saaae',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "id") {
      id: ID!
      object: Object!
    }

    type Object {
      name: String!
    }
  `),
};

const sbaaa: Subgraph = {
  name: 'sbaaa',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "__typename") {
      id: ID!
    }

    type Query {
      entities: [Entity!]!
    }
  `),
};

const sbaab: Subgraph = {
  name: 'sbaab',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "__typename") {
      name: String!
    }
  `),
};

const sbaac: Subgraph = {
  name: 'sbaac',
  url: '',
  definitions: parse(`
    type Entity {
      id: ID!
    }
    
    type Query {
      entities: [Entity!]!
    }
  `),
};

const sbaad: Subgraph = {
  name: 'sbaad',
  url: '',
  definitions: parse(`
    type Entity @key(fields: "__typename") {
      name: String!
    }
  `),
};
