import { assert, describe, expect, test } from 'vitest';
import {
  blankCacheTagFormatErrorMessage,
  CACHE_TAG,
  type CacheTagConfiguration,
  type ContractTagOptions,
  type EntityCacheConfiguration,
  FIRST_ORDINAL,
  FORMAT,
  fromContextCacheTagReferenceErrorMessage,
  inaccessibleCacheTagReferenceErrorMessage,
  inconsistentCacheTagFormatsWarning,
  invalidArgumentValueErrorMessage,
  invalidCacheTagArgumentTypeErrorMessage,
  invalidCacheTagBraceErrorMessage,
  invalidCacheTagPlaceholderErrorMessage,
  invalidCacheTagReferenceErrorMessage,
  invalidDirectiveError,
  invalidDirectiveLocationErrorMessage,
  KEY,
  listCacheTagKeyFieldErrorMessage,
  NON_NULLABLE_STRING,
  nonResolvableEntityCacheTagErrorMessage,
  nonRootFieldCacheTagErrorMessage,
  normalizeSubgraph,
  numberToOrdinal,
  parse,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  type Subgraph,
  type SubgraphName,
  type TypeName,
  unavailableCacheTagReferencesError,
  undefinedCacheTagArgumentErrorMessage,
  undefinedCacheTagInputFieldErrorMessage,
  undefinedCacheTagKeyFieldErrorMessage,
  undefinedFieldInFieldSetErrorMessage,
  undefinedRequiredArgumentsErrorMessage,
  unsupportedCacheTagLocationWarning,
  unsupportedEntityCacheTagNamespaceErrorMessage,
  unsupportedFieldCacheTagNamespaceErrorMessage,
} from '../../../src';
import {
  createSubgraph,
  createSubgraphWithDefaultName,
  federateSubgraphsFailure,
  federateSubgraphsSuccess,
  federateSubgraphsWithContractsSuccess,
  normalizeString,
  normalizeSubgraphFailure,
  normalizeSubgraphSuccess,
  schemaToSortedNormalizedString,
} from '../../utils/utils';
import { CACHE_TAG_DIRECTIVE, SCHEMA_QUERY_DEFINITION } from '../utils/utils';

/* The following directive is tested here:
 *     directive @cacheTag(format: String!) repeatable on FIELD_DEFINITION | OBJECT
 */
describe('@cacheTag tests', () => {
  describe('format validation tests', () => {
    test('that a malformed placeholder is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(searchKey: String!): [Product!]! @cacheTag(format: "{args.searchKey}-{$args}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      // Neither a missing "$" sigil nor a missing argument name forms a placeholder.
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidCacheTagPlaceholderErrorMessage('args.searchKey'),
          invalidCacheTagPlaceholderErrorMessage('$args'),
        ]),
      );
    });
  });

  describe('field definition tests', () => {
    test('that the directive is retained in the normalized schema without a warning', () => {
      const { schema, warnings } = normalizeSubgraphSuccess(
        createSubgraph(
          'a',
          `
          type Query {
            a: ID @cacheTag(format: "test")
          }
        `,
        ),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CACHE_TAG_DIRECTIVE}

          type Query {
            a: ID @cacheTag(format: "test")
          }
        `),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that a static format on a root Query field produces a CacheTagConfiguration', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            type Query {
              products(searchKey: String!): [Product!]! @cacheTag(format: "products")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
        // The configuration is attached to the parent type and identifies the field it tags.
      ).toStrictEqual([
        { fieldName: 'products', format: 'products', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that the directive is repeatable upon a field definition', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            type Query {
              products: [Product!]! @cacheTag(format: "products") @cacheTag(format: "catalogue")
              product(id: ID!): Product @cacheTag(format: "product")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
      ).toStrictEqual([
        { fieldName: 'products', format: 'products', typeName: 'Query' },
        { fieldName: 'products', format: 'catalogue', typeName: 'Query' },
        { fieldName: 'product', format: 'product', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that an identical format repeated upon a field is configured once', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            type Query {
              products: [Product!]!
                @cacheTag(format: "products")
                @cacheTag(format: "catalogue")
                @cacheTag(format: "products")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
      ).toStrictEqual([
        { fieldName: 'products', format: 'products', typeName: 'Query' },
        { fieldName: 'products', format: 'catalogue', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that formats differing only in the whitespace within a placeholder are configured once', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            type Query {
              products(id: ID!): [Product!]!
                @cacheTag(format: "products-{$args.id}")
                @cacheTag(format: "products-{ $args . id }")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
      ).toStrictEqual([
        { fieldName: 'products', format: 'products-{$args.id}', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that a renamed Query root type is recognised', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            schema { query: Queries }
            type Queries {
              products: [Product!]! @cacheTag(format: "products")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          // Root types are renamed to their default names, by which the ConfigurationData is keyed.
          'Query',
        ),
      ).toStrictEqual([
        { fieldName: 'products', format: 'products', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that the directive upon a Mutation root field is ignored with a warning', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        createSubgraph(
          'a',
          `
          type Query { product(id: ID!): Product }
          type Mutation { addProduct: Product @cacheTag(format: "products") @cacheTag(format: "catalogue") }
          type Product @key(fields: "id") { id: ID! }
        `,
        ),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      // A repeated directive upon the same field is reported once.
      expect(warnings).toStrictEqual([
        unsupportedCacheTagLocationWarning({ coords: 'Mutation.addProduct', subgraphName: 'a' }),
      ]);
      expect(configurationDataByTypeName.get('Mutation')?.entityCaching).toBeUndefined();
    });

    // This directive is ignored here for now, so its format is not validated.
    test('that a malformed format upon a Mutation root field is ignored with a warning', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        createSubgraph(
          'a',
          `
          type Query { product(id: ID!): Product }
          type Mutation { addProduct(id: ID!): Product @cacheTag(format: "products-{$key.id") }
          type Product @key(fields: "id") { id: ID! }
        `,
        ),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([
        unsupportedCacheTagLocationWarning({ coords: 'Mutation.addProduct', subgraphName: 'a' }),
      ]);
      expect(configurationDataByTypeName.get('Mutation')?.entityCaching).toBeUndefined();
    });

    test('that the directive upon a Subscription root field is ignored with a warning', () => {
      const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
        createSubgraph(
          'a',
          `
          type Query { product(id: ID!): Product }
          type Subscription { productUpdated: Product @cacheTag(format: "products") }
          type Product @key(fields: "id") { id: ID! }
        `,
        ),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([
        unsupportedCacheTagLocationWarning({ coords: 'Subscription.productUpdated', subgraphName: 'a' }),
      ]);
      expect(configurationDataByTypeName.get('Subscription')?.entityCaching).toBeUndefined();
    });

    test('that the directive upon a field of a non-root Object is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product(id: ID!): Product }
          type Product @key(fields: "id") {
            id: ID!
            reviews: [String!]! @cacheTag(format: "reviews")
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Product.reviews', FIRST_ORDINAL, [nonRootFieldCacheTagErrorMessage()]),
      );
    });

    test('that a repeated directive upon an invalid field is reported once', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product(id: ID!): Product }
          type Product @key(fields: "id") {
            id: ID!
            reviews: [String!]! @cacheTag(format: "reviews") @cacheTag(format: "ratings")
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Product.reviews', FIRST_ORDINAL, [nonRootFieldCacheTagErrorMessage()]),
      );
    });

    test('that the directive upon an Interface field is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { node: Node }
          interface Node { id: ID! @cacheTag(format: "node") }
          type Product implements Node { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Node.id', FIRST_ORDINAL, [nonRootFieldCacheTagErrorMessage()]),
      );
    });

    test('that an "$args" placeholder referencing an argument is valid', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            enum Region { EU US }
            type Query {
              products(searchKey: String!, region: Region): [Product!]!
                @cacheTag(format: "products-{$args.searchKey}-{ $args.region }")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
      ).toStrictEqual([
        // An Enum argument is a valid reference, and the whitespace within a placeholder is removed.
        { fieldName: 'products', format: 'products-{$args.searchKey}-{$args.region}', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that an "$args" placeholder referencing a custom Scalar argument is valid', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            scalar DateTime
            type Query {
              products(after: DateTime): [Product!]! @cacheTag(format: "products-{$args.after}")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
      ).toStrictEqual([
        { fieldName: 'products', format: 'products-{$args.after}', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that an "$args" placeholder referencing an Input Object field is valid', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            input Filter { category: String! nested: NestedFilter }
            input NestedFilter { depth: Int! }
            type Query {
              products(filter: Filter!): [Product!]!
                @cacheTag(format: "products-{$args.filter.category}-{$args.filter.nested.depth}")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
      ).toStrictEqual([
        {
          fieldName: 'products',
          format: 'products-{$args.filter.category}-{$args.filter.nested.depth}',
          typeName: 'Query',
        },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that an "$args" placeholder with whitespace around its periods is valid', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            input Filter { category: String! }
            type Query {
              products(searchKey: String!, filter: Filter!): [Product!]!
                @cacheTag(format: "products-{$args . searchKey}-{$args.filter\\n.\\tcategory}")
            }
            type Product @key(fields: "id") {
              id: ID!
            }
          `),
          'Query',
        ),
      ).toStrictEqual([
        {
          fieldName: 'products',
          format: 'products-{$args.searchKey}-{$args.filter.category}',
          typeName: 'Query',
        },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that an "$args" placeholder referencing a non-leaf argument is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          input Filter { category: String! }
          type Query {
            products(filter: Filter!): [Product!]! @cacheTag(format: "products-{$args.filter}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      // The argument itself is an Input Object, so it cannot be interpolated into a tag.
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidCacheTagArgumentTypeErrorMessage({ reference: 'filter', typeString: 'Filter!' }),
        ]),
      );
    });

    test('that an "$args" placeholder referencing a list argument is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(ids: [ID!]!): [Product!]! @cacheTag(format: "products-{$args.ids}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidCacheTagArgumentTypeErrorMessage({ reference: 'ids', typeString: '[ID!]!' }),
        ]),
      );
    });

    test('that an "$args" path that traverses a nested list is rejected at that list', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          input Filter { tags: [Tag!] }
          input Tag { name: String! }
          type Query {
            products(filter: Filter!): [Product!]! @cacheTag(format: "products-{$args.filter.tags.name}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidCacheTagReferenceErrorMessage({
            isList: true,
            namedTypeNodeType: 'Input Object',
            reference: 'filter.tags.name',
            typeReference: '[Tag!]',
            untraversableReference: 'filter.tags',
          }),
        ]),
      ]);
    });

    test('that an "$args" path that traverses a Scalar is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "products-{$args.id.value}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidCacheTagReferenceErrorMessage({
            isList: false,
            namedTypeNodeType: 'Scalar',
            reference: 'id.value',
            typeReference: 'ID!',
            untraversableReference: 'id',
          }),
        ]),
      );
    });

    test('that an "$args" path that traverses an Enum is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          enum Region { EU US }
          type Query {
            products(region: Region): [Product!]! @cacheTag(format: "products-{$args.region.code}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidCacheTagReferenceErrorMessage({
            isList: false,
            namedTypeNodeType: 'Enum',
            reference: 'region.code',
            typeReference: 'Region',
            untraversableReference: 'region',
          }),
        ]),
      ]);
    });

    // Without the directive, an undefined type makes normalization throw rather than return an error.
    test('that an "$args" path that traverses an argument of an undefined type adds no error', () => {
      const normalize = (directives: string) => () =>
        normalizeSubgraph({
          document: parse(`type Query { products(filter: Undefined): [ID] ${directives} }`),
          subgraphName: 'a',
          version: ROUTER_COMPATIBILITY_VERSION_ONE,
        });
      expect(normalize('')).toThrow('Unknown type: "Undefined".');
      expect(normalize('@cacheTag(format: "products-{$args.filter.category}")')).toThrow('Unknown type: "Undefined".');
    });

    test('that an "$args" path referencing an undefined Input Object field is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          input Filter { category: String! }
          type Query {
            products(filter: Filter!): [Product!]! @cacheTag(format: "products-{$args.filter.brand}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          undefinedCacheTagInputFieldErrorMessage({
            fieldName: 'brand',
            inputObjectName: 'Filter',
            reference: 'filter.brand',
          }),
        ]),
      );
    });

    test('that an "$args" path whose first segment is undefined is reported as an undefined argument', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "products-{$args.missing.value}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          undefinedCacheTagArgumentErrorMessage('missing.value'),
        ]),
      ]);
    });

    test('that a repeated unsupported namespace is reported once', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "{$key.a}-{$key.b}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          unsupportedFieldCacheTagNamespaceErrorMessage('key'),
        ]),
      ]);
    });

    test('that a repeated undefined reference is reported once', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "{$args.x}-{ $args.x }")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [undefinedCacheTagArgumentErrorMessage('x')]),
      ]);
    });

    test('that a repeated malformed placeholder is reported once', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "{args.x}-{args.x}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidCacheTagPlaceholderErrorMessage('args.x'),
        ]),
      ]);
    });

    test('that distinct invalid references are each reported', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "{$args.x}-{$args.y}-{$key.a}-{$request.b}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          undefinedCacheTagArgumentErrorMessage('x'),
          undefinedCacheTagArgumentErrorMessage('y'),
          unsupportedFieldCacheTagNamespaceErrorMessage('key'),
          unsupportedFieldCacheTagNamespaceErrorMessage('request'),
        ]),
      ]);
    });

    test('that a namespace other than "$args" is rejected upon a field', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "products-{$request.id}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          unsupportedFieldCacheTagNamespaceErrorMessage('request'),
        ]),
      );
    });

    /* A key is a property of an entity rather than of the response a field-level tag identifies, so "$key"
     * is rejected upon a Query root field even where the returned entity does declare that key field.
     */
    test('that a "$key" placeholder is rejected upon a field that returns an entity', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            product(id: ID!): Product @cacheTag(format: "product-{$key.id}")
          }
          type Product @key(fields: "id") {
            id: ID!
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.product', FIRST_ORDINAL, [
          unsupportedFieldCacheTagNamespaceErrorMessage('key'),
        ]),
      );
    });

    test('that a malformed format upon a field definition is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products: [Product!]! @cacheTag(format: "")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [blankCacheTagFormatErrorMessage()]),
      );
    });

    test('that a format of only whitespace is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products: [Product!]!
              @cacheTag(format: "   ")
              @cacheTag(format: "\\t\\n")
              @cacheTag(format: "\\u00a0\\u2028\\ufeff")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      // The Unicode whitespace that a placeholder tolerates is whitespace here too.
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [blankCacheTagFormatErrorMessage()]),
        invalidDirectiveError(CACHE_TAG, 'Query.products', numberToOrdinal(2), [blankCacheTagFormatErrorMessage()]),
        invalidDirectiveError(CACHE_TAG, 'Query.products', numberToOrdinal(3), [blankCacheTagFormatErrorMessage()]),
      ]);
    });

    test('that a format with whitespace around other text is valid', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraphWithDefaultName(`
            type Query {
              products: [Product!]! @cacheTag(format: " products ")
            }
            type Product @key(fields: "id") { id: ID! }
          `),
          'Query',
        ),
      ).toStrictEqual([
        { fieldName: 'products', format: ' products ', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    // Generic directive validation reports a missing or non-String format, so no second error is added.
    test('that a missing format is reported once', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products: [Product!]! @cacheTag
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          undefinedRequiredArgumentsErrorMessage(CACHE_TAG, [FORMAT], []),
        ]),
      );
    });

    test('that a non-String format is reported once', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products: [Product!]! @cacheTag(format: 1)
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('1', `@${CACHE_TAG}`, FORMAT, NON_NULLABLE_STRING),
        ]),
      );
    });

    test('that a null format is reported once', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products: [Product!]! @cacheTag(format: null)
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('null', `@${CACHE_TAG}`, FORMAT, NON_NULLABLE_STRING),
        ]),
      );
    });

    test('that an invalid instance following a valid one is reported by its own ordinal', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query {
            products(id: ID!): [Product!]! @cacheTag(format: "products") @cacheTag(format: "products-{$args.ids}")
          }
          type Product @key(fields: "id") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Query.products', '2nd', [undefinedCacheTagArgumentErrorMessage('ids')]),
      );
    });
  });

  describe('federation tests', () => {
    test('that each subgraph retains its own CacheTagConfigurations for a shared Query field', () => {
      const { subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
        [
          createSubgraph(
            'a',
            `
            type Query {
              products(id: ID!): [Product!]! @shareable @cacheTag(format: "products-{$args.id}")
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
          createSubgraph(
            'b',
            `
            type Query {
              products(id: ID!): [Product!]! @shareable @cacheTag(format: "catalogue")
            }
            type Product @key(fields: "id") { id: ID! name: String }
          `,
          ),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      const configA = subgraphConfigBySubgraphName.get('a')?.configurationDataByTypeName.get('Query');
      assert.isOk(configA?.entityCaching);
      expect(configA.entityCaching.cacheTagConfigurations).toStrictEqual([
        { fieldName: 'products', format: 'products-{$args.id}', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
      const configB = subgraphConfigBySubgraphName.get('b')?.configurationDataByTypeName.get('Query');
      assert.isOk(configB?.entityCaching);
      expect(configB.entityCaching.cacheTagConfigurations).toStrictEqual([
        { fieldName: 'products', format: 'catalogue', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that every CacheTagConfiguration of each overridden Query field is removed from the overridden subgraph', () => {
      const { subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
        [
          createSubgraph(
            'a',
            `
            type Query {
              product(id: ID!): Product @cacheTag(format: "product-{$args.id}")
              products(id: ID!): [Product!]! @cacheTag(format: "catalogue") @cacheTag(format: "products-{$args.id}")
              topProducts: [Product!]! @cacheTag(format: "top")
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
          createSubgraph(
            'b',
            `
            type Query {
              products(id: ID!): [Product!]! @override(from: "a") @cacheTag(format: "products")
              topProducts: [Product!]! @override(from: "a")
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      const configA = subgraphConfigBySubgraphName.get('a')?.configurationDataByTypeName.get('Query');
      assert.isOk(configA?.entityCaching);
      expect(configA.entityCaching.cacheTagConfigurations).toStrictEqual([
        { fieldName: 'product', format: 'product-{$args.id}', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
      const configB = subgraphConfigBySubgraphName.get('b')?.configurationDataByTypeName.get('Query');
      assert.isOk(configB?.entityCaching);
      expect(configB.entityCaching.cacheTagConfigurations).toStrictEqual([
        { fieldName: 'products', format: 'products', typeName: 'Query' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that differing formats upon a shared Query field produce a warning', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph('a', '@shareable @cacheTag(format: "products") @cacheTag(format: "catalogue")'),
          createProductsSubgraph('b', '@shareable @cacheTag(format: "products")'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([
        inconsistentCacheTagFormatsWarning({
          coords: 'Query.products',
          formatsBySubgraphName: new Map<SubgraphName, Set<string>>([
            ['a', new Set(['products', 'catalogue'])],
            ['b', new Set(['products'])],
          ]),
        }),
      ]);
    });

    test('that an inaccessible shared Query field produces no warning', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createSubgraph(
            'a',
            `
            type Query {
              products(id: ID!): [Product!]! @shareable @inaccessible @cacheTag(format: "products")
              product(id: ID!): Product
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
          createProductsSubgraph('b', '@shareable @inaccessible @cacheTag(format: "catalogue")'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([]);
    });

    test('that a shared Query field tagged in only one subgraph produces a warning', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph('a', '@shareable @cacheTag(format: "products")'),
          createProductsSubgraph('b', '@shareable'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([
        inconsistentCacheTagFormatsWarning({
          coords: 'Query.products',
          formatsBySubgraphName: new Map<SubgraphName, Set<string>>([
            ['a', new Set(['products'])],
            ['b', new Set()],
          ]),
        }),
      ]);
    });

    test('that identical formats upon a shared Query field in any order produce no warning', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph('a', '@shareable @cacheTag(format: "products") @cacheTag(format: "catalogue")'),
          createProductsSubgraph('b', '@shareable @cacheTag(format: "catalogue") @cacheTag(format: "products")'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([]);
    });

    test('that formats with the same placeholders in a different order upon a shared Query field produce a warning', () => {
      const argumentDefinitions = 'searchKey: String!, region: String!';
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph(
            'a',
            '@shareable @cacheTag(format: "products-{$args.searchKey}-{$args.region}")',
            argumentDefinitions,
          ),
          createProductsSubgraph(
            'b',
            '@shareable @cacheTag(format: "products-{$args.region}-{$args.searchKey}")',
            argumentDefinitions,
          ),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([
        inconsistentCacheTagFormatsWarning({
          coords: 'Query.products',
          formatsBySubgraphName: new Map<SubgraphName, Set<string>>([
            ['a', new Set(['products-{$args.searchKey}-{$args.region}'])],
            ['b', new Set(['products-{$args.region}-{$args.searchKey}'])],
          ]),
        }),
      ]);
    });

    test('that formats differing only in the whitespace within a placeholder upon a shared Query field produce no warning', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph('a', '@shareable @cacheTag(format: "products-{$args.id}")'),
          createProductsSubgraph('b', '@shareable @cacheTag(format: "products-{ $args . id }")'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([]);
    });

    // Only the overriding subgraph resolves the field, so the formats of the overridden subgraph are ignored.
    test('that the formats of a subgraph whose Query field is overridden produce no warning', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createSubgraph(
            'a',
            `
            type Query {
              product(id: ID!): Product
              products(id: ID!): [Product!]! @cacheTag(format: "catalogue")
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
          createProductsSubgraph('b', '@override(from: "a") @cacheTag(format: "products")'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([]);
    });

    // A Federation v1 subgraph may declare a Query field "@external", in which case it does not resolve that field.
    test('that a subgraph whose Query field is external produces no warning', () => {
      const v1Subgraph = (directives: string) =>
        createSubgraph(
          'b',
          `
          extend type Query { products(id: ID!): [Product!]! ${directives} other: ID }
          type Product @key(fields: "id") { id: ID! }
        `,
        );
      const { warnings: resolvingWarnings } = federateSubgraphsSuccess(
        [createProductsSubgraph('a', '@shareable @cacheTag(format: "products")'), v1Subgraph('')],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(resolvingWarnings).toContainEqual(
        inconsistentCacheTagFormatsWarning({
          coords: 'Query.products',
          formatsBySubgraphName: new Map<SubgraphName, Set<string>>([
            ['a', new Set(['products'])],
            ['b', new Set()],
          ]),
        }),
      );
      const { warnings: expectedWarnings } = federateSubgraphsSuccess(
        [createProductsSubgraph('a', '@shareable'), v1Subgraph('@external')],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      const { warnings } = federateSubgraphsSuccess(
        [createProductsSubgraph('a', '@shareable @cacheTag(format: "products")'), v1Subgraph('@external')],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual(expectedWarnings);
    });
  });

  // A reference must be a value that a client request passes to the subgraph.
  describe('unavailable reference tests', () => {
    test('that a reference to an inaccessible argument is rejected once', () => {
      const { errors } = federateSubgraphsFailure(
        [
          createProductsSubgraph(
            'a',
            '@cacheTag(format: "products-{$args.region}") @cacheTag(format: "{$args.region}-all")',
            'id: ID!, region: String @inaccessible',
          ),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        unavailableCacheTagReferencesError('Query.products', [
          inaccessibleCacheTagReferenceErrorMessage({
            coords: 'Query.products(region: ...)',
            reference: 'region',
            subgraphName: 'a',
          }),
        ]),
      ]);
    });

    test('that a reference to an inaccessible Input Object field is rejected', () => {
      const { errors } = federateSubgraphsFailure(
        [
          createProductsSubgraph(
            'a',
            '@cacheTag(format: "products-{$args.filter.category}")',
            'filter: Filter',
            'input Filter { category: String @inaccessible brand: String }',
          ),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        unavailableCacheTagReferencesError('Query.products', [
          inaccessibleCacheTagReferenceErrorMessage({
            coords: 'Filter.category',
            reference: 'filter.category',
            subgraphName: 'a',
          }),
        ]),
      ]);
    });

    test('that a reference to a @fromContext argument is rejected', () => {
      const { errors } = federateSubgraphsFailure(
        [
          createSubgraph(
            'a',
            `
            type Query @context(name: "q") {
              products(id: ID!, ctx: String @fromContext(field: "$q { x }")): [Product!]!
                @cacheTag(format: "products-{$args.ctx}")
              x: String
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        unavailableCacheTagReferencesError('Query.products', [
          fromContextCacheTagReferenceErrorMessage({
            coords: 'Query.products(ctx: ...)',
            reference: 'ctx',
            subgraphName: 'a',
          }),
        ]),
      ]);
    });

    test('that a reference to a @fromContext argument is rejected if another subgraph declares it non-null with a default', () => {
      const { errors } = federateSubgraphsFailure(
        [
          createSubgraph(
            'a',
            `
            type Query @context(name: "q") {
              products(id: ID!, ctx: String @fromContext(field: "$q { x }")): [Product!]!
                @shareable @cacheTag(format: "products-{$args.ctx}")
              x: String
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
          createProductsSubgraph('b', '@shareable', 'id: ID!, ctx: String! = "x"'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        unavailableCacheTagReferencesError('Query.products', [
          fromContextCacheTagReferenceErrorMessage({
            coords: 'Query.products(ctx: ...)',
            reference: 'ctx',
            subgraphName: 'a',
          }),
        ]),
      ]);
    });

    test('that a reference to an argument defined by every subgraph that defines the field is valid', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph(
            'a',
            '@shareable @cacheTag(format: "products-{$args.region}")',
            'id: ID!, region: String',
          ),
          createProductsSubgraph(
            'b',
            '@shareable @cacheTag(format: "products-{$args.region}")',
            'id: ID!, region: String',
          ),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([]);
    });

    test('that a reference to an argument omitted by a subgraph that defines the field is valid', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph(
            'a',
            '@shareable @cacheTag(format: "products-{$args.region}")',
            'id: ID!, region: String',
          ),
          createProductsSubgraph('b', '@shareable @cacheTag(format: "products-{$args.id}")'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([
        inconsistentCacheTagFormatsWarning({
          coords: 'Query.products',
          formatsBySubgraphName: new Map<SubgraphName, Set<string>>([
            ['a', new Set(['products-{$args.region}'])],
            ['b', new Set(['products-{$args.id}'])],
          ]),
        }),
      ]);
    });

    test('that a reference to an Input Object field omitted by a subgraph that defines the Input Object is valid', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createProductsSubgraph(
            'a',
            '@shareable @cacheTag(format: "products-{$args.filter.brand}")',
            'filter: Filter',
            'input Filter { category: String brand: String }',
          ),
          createProductsSubgraph('b', '@shareable', 'filter: Filter', 'input Filter { category: String }'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([
        inconsistentCacheTagFormatsWarning({
          coords: 'Query.products',
          formatsBySubgraphName: new Map<SubgraphName, Set<string>>([
            ['a', new Set(['products-{$args.filter.brand}'])],
            ['b', new Set()],
          ]),
        }),
      ]);
    });

    // Only the overriding subgraph resolves the field, so the formats of the overridden subgraph are not assessed.
    test('that a reference within the formats of a subgraph whose Query field is overridden is not assessed', () => {
      const { warnings } = federateSubgraphsSuccess(
        [
          createSubgraph(
            'a',
            `
            type Query {
              product(id: ID!): Product
              products(id: ID!, region: String): [Product!]! @cacheTag(format: "products-{$args.region}")
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
          createProductsSubgraph('b', '@override(from: "a")'),
        ],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(warnings).toStrictEqual([]);
    });

    test('that a contract that excludes a referenced argument is rejected', () => {
      const { federationResultByContractName } = federateSubgraphsWithContractsSuccess(
        [
          createProductsSubgraph(
            'a',
            '@cacheTag(format: "products-{$args.region}")',
            'id: ID!, region: String @tag(name: "internal")',
          ),
        ],
        new Map<string, ContractTagOptions>([
          [
            'excludesRegion',
            { tagNamesToExclude: new Set<string>(['internal']), tagNamesToInclude: new Set<string>() },
          ],
          ['retainsRegion', { tagNamesToExclude: new Set<string>(['other']), tagNamesToInclude: new Set<string>() }],
        ]),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      const retainsRegionResult = federationResultByContractName.get('retainsRegion');
      const excludesRegionResult = federationResultByContractName.get('excludesRegion');

      assert.isOk(retainsRegionResult);
      assert.isFalse(excludesRegionResult?.success);

      expect(retainsRegionResult.success).toBe(true);
      expect(excludesRegionResult.errors).toStrictEqual([
        unavailableCacheTagReferencesError('Query.products', [
          inaccessibleCacheTagReferenceErrorMessage({
            coords: 'Query.products(region: ...)',
            reference: 'region',
            subgraphName: 'a',
          }),
        ]),
      ]);
    });

    test('that a contract that excludes a referenced required argument is rejected', () => {
      const { federationResultByContractName } = federateSubgraphsWithContractsSuccess(
        [
          createProductsSubgraph(
            'a',
            '@cacheTag(format: "products-{$args.region}")',
            'id: ID!, region: String! @tag(name: "internal")',
          ),
        ],
        new Map<string, ContractTagOptions>([
          [
            'excludesRegion',
            { tagNamesToExclude: new Set<string>(['internal']), tagNamesToInclude: new Set<string>() },
          ],
          ['retainsRegion', { tagNamesToExclude: new Set<string>(['other']), tagNamesToInclude: new Set<string>() }],
        ]),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      const retainsRegionResult = federationResultByContractName.get('retainsRegion');
      const excludesRegionResult = federationResultByContractName.get('excludesRegion');

      assert.isOk(retainsRegionResult);
      assert.isFalse(excludesRegionResult?.success);

      expect(retainsRegionResult.success).toBe(true);
      expect(excludesRegionResult.errors).toStrictEqual([
        unavailableCacheTagReferencesError('Query.products', [
          inaccessibleCacheTagReferenceErrorMessage({
            coords: 'Query.products(region: ...)',
            reference: 'region',
            subgraphName: 'a',
          }),
        ]),
      ]);
    });

    test('that a contract that excludes a referenced Input Object field is rejected', () => {
      const { federationResultByContractName } = federateSubgraphsWithContractsSuccess(
        [
          createProductsSubgraph(
            'a',
            '@cacheTag(format: "products-{$args.filter.category}")',
            'filter: Filter',
            'input Filter { category: String @tag(name: "internal") brand: String }',
          ),
        ],
        new Map<string, ContractTagOptions>([
          [
            'excludesCategory',
            { tagNamesToExclude: new Set<string>(['internal']), tagNamesToInclude: new Set<string>() },
          ],
          ['retainsCategory', { tagNamesToExclude: new Set<string>(['other']), tagNamesToInclude: new Set<string>() }],
        ]),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      const retainsCategoryResult = federationResultByContractName.get('retainsCategory');
      const excludesCategoryResult = federationResultByContractName.get('excludesCategory');

      assert.isOk(retainsCategoryResult);
      assert.isFalse(excludesCategoryResult?.success);

      expect(retainsCategoryResult.success).toBe(true);
      expect(excludesCategoryResult.errors).toStrictEqual([
        unavailableCacheTagReferencesError('Query.products', [
          inaccessibleCacheTagReferenceErrorMessage({
            coords: 'Filter.category',
            reference: 'filter.category',
            subgraphName: 'a',
          }),
        ]),
      ]);
    });

    /* A conflicting definition, or a required input value that a client cannot provide, is reported by its own error,
     * so the directive must not change the errors that the same schema produces without it.
     */
    test('that a referenced Input Object that conflicts with an Enum produces only the merge error', () => {
      expectErrorsUnchangedByCacheTag(
        (cacheTag) => [
          createSubgraph('b', 'enum Filter { A } type Query { other(f: Filter): ID }'),
          createProductsSubgraph('a', cacheTag, 'filter: Filter', 'input Filter { category: String }'),
        ],
        '@cacheTag(format: "{$args.filter.category}")',
      );
    });

    test('that a referenced argument whose type conflicts between subgraphs produces only the merge error', () => {
      expectErrorsUnchangedByCacheTag(
        (cacheTag) => [
          createProductsSubgraph('b', '@shareable', 'filter: String'),
          createProductsSubgraph('a', `@shareable ${cacheTag}`, 'filter: Filter', 'input Filter { category: String }'),
        ],
        '@cacheTag(format: "{$args.filter.category}")',
      );
    });

    test('that a referenced argument whose Input Object type conflicts between subgraphs produces only the merge error', () => {
      expectErrorsUnchangedByCacheTag(
        (cacheTag) => [
          createProductsSubgraph('b', '@shareable', 'filter: OtherFilter', 'input OtherFilter { brand: String }'),
          createProductsSubgraph('a', `@shareable ${cacheTag}`, 'filter: Filter', 'input Filter { category: String }'),
        ],
        '@cacheTag(format: "{$args.filter.category}")',
      );
    });

    test('that a referenced required Input Object field omitted by a subgraph produces only its own error', () => {
      expectErrorsUnchangedByCacheTag(
        (cacheTag) => [
          createProductsSubgraph(
            'a',
            `@shareable ${cacheTag}`,
            'filter: Filter',
            'input Filter { category: String brand: String! }',
          ),
          createProductsSubgraph('b', '@shareable', 'filter: Filter', 'input Filter { category: String }'),
        ],
        '@cacheTag(format: "{$args.filter.brand}")',
      );
    });

    test('that a referenced required @fromContext argument produces only its own error', () => {
      expectErrorsUnchangedByCacheTag(
        (cacheTag) => [
          createSubgraph(
            'a',
            `
            type Query @context(name: "q") {
              products(id: ID!, ctx: String! @fromContext(field: "$q { x }")): [Product!]! ${cacheTag}
              x: String
            }
            type Product @key(fields: "id") { id: ID! }
          `,
          ),
        ],
        '@cacheTag(format: "{$args.ctx}")',
      );
    });

    test('that a referenced required inaccessible argument produces only its own error', () => {
      expectErrorsUnchangedByCacheTag(
        (cacheTag) => [createProductsSubgraph('a', cacheTag, 'id: ID!, region: String! @inaccessible')],
        '@cacheTag(format: "{$args.region}")',
      );
    });

    test('that a referenced inaccessible argument that another subgraph requires produces only its own error', () => {
      expectErrorsUnchangedByCacheTag(
        (cacheTag) => [
          createProductsSubgraph('a', `@shareable ${cacheTag}`, 'id: ID!, region: String @inaccessible'),
          createProductsSubgraph('b', '@shareable', 'id: ID!, region: String!'),
        ],
        '@cacheTag(format: "products-{$args.region}")',
      );
    });
  });

  describe('entity tests', () => {
    test('that a CacheTagConfiguration is produced for each distinct format', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraph(
            'a',
            `
            type Query { product(id: ID!): Product }
            type Product 
                @key(fields: "id")
                @cacheTag(format: "product-{ $key.id }") 
                @cacheTag(format: "product-{$key.id}") 
                @cacheTag(format: "products") {
              id: ID!
            }
          `,
          ),
          'Product',
        ),
      ).toStrictEqual([
        { format: 'product-{$key.id}', typeName: 'Product' },
        { format: 'products', typeName: 'Product' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that a reference can traverse an Object that the key selects', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraph(
            'a',
            `
            type Query { product: Product }
            type Organization { id: ID! }
            type Product 
                @key(fields: "organization { id } sku") 
                @cacheTag(format: "{$key.organization.id}-{$key.sku}") {
              organization: Organization!
              sku: String!
            }
          `,
          ),
          'Product',
        ),
      ).toStrictEqual([
        { format: '{$key.organization.id}-{$key.sku}', typeName: 'Product' },
      ] satisfies Array<CacheTagConfiguration>);
    });

    test('that a reference that no key selects is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product: Product }
          type Product
              @key(fields: "upc")
              @key(fields: "name")
              @cacheTag(format: "{$key.price}") {
            upc: ID!
            name: String!
            price: Int!
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Product', FIRST_ORDINAL, [
          undefinedCacheTagKeyFieldErrorMessage({ fieldSets: ['upc', 'name'], reference: 'price' }),
        ]),
      ]);
    });

    /* The router can fetch Product from this subgraph through either key,
     * and "$key" takes its values from the key used.
     * A fetch through "upc" has no "name", so "{$key.name}" would have no value.
     */
    test('that a reference that only some keys select is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product: Product }
          type Product
              @key(fields: "upc")
              @key(fields: "name")
              @cacheTag(format: "{$key.name}") {
            upc: ID!
            name: String!
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Product', FIRST_ORDINAL, [
          undefinedCacheTagKeyFieldErrorMessage({ fieldSets: ['upc'], reference: 'name' }),
        ]),
      ]);
    });

    test('that a reference that every key selects is accepted', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraph(
            'a',
            `
            type Query { product: Product }
            type Product
                @key(fields: "upc name")
                @key(fields: "name")
                @cacheTag(format: "{$key.name}") {
              upc: ID!
              name: String!
            }
          `,
          ),
          'Product',
        ),
      ).toStrictEqual([{ format: '{$key.name}', typeName: 'Product' }] satisfies Array<CacheTagConfiguration>);
    });

    /* A subgraph declares an unresolvable key to send the entity to the subgraphs that resolve it by that key.
     * The router never fetches the entity from this subgraph through that key, so a reference need not be in it.
     */
    test('that a reference need not be selected by an unresolvable key', () => {
      expect(
        getCacheTagConfigurations(
          createSubgraph(
            'products',
            `
            type Query { product: Product }
            type Product
                @key(fields: "id")
                @key(fields: "sku", resolvable: false)
                @cacheTag(format: "product-{$key.id}") {
              id: ID!
              sku: String!
            }
          `,
          ),
          'Product',
        ),
      ).toStrictEqual([{ format: 'product-{$key.id}', typeName: 'Product' }] satisfies Array<CacheTagConfiguration>);
    });

    test('that a reference that includes a list is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product: Product }
          type Item { id: ID! }
          type Organization { codes: [String!]! }
          type Product
              @key(fields: "tags items { id } organization { codes }")
              @cacheTag(format: "{$key.tags}-{$key.items.id}-{$key.organization.codes}") {
            tags: [String!]!
            items: [Item!]!
            organization: Organization!
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Product', FIRST_ORDINAL, [
          listCacheTagKeyFieldErrorMessage({
            listReference: 'tags',
            reference: 'tags',
            typeReference: '[String!]!',
          }),
          listCacheTagKeyFieldErrorMessage({
            listReference: 'items',
            reference: 'items.id',
            typeReference: '[Item!]!',
          }),
          listCacheTagKeyFieldErrorMessage({
            listReference: 'organization.codes',
            reference: 'organization.codes',
            typeReference: '[String!]!',
          }),
        ]),
      ]);
    });

    test('that only the "$key" namespace is supported upon an entity', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product: Product }
          type Product
              @key(fields: "id")
              @cacheTag(format: "{$args.id}") {
            id: ID!
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Product', FIRST_ORDINAL, [
          unsupportedEntityCacheTagNamespaceErrorMessage('args'),
        ]),
      ]);
    });

    test('that the directive upon an Object without a resolvable key is rejected', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product: Product review: Review }
          type Product @cacheTag(format: "products") { id: ID! }
          type Review
              @key(fields: "id", resolvable: false)
              @cacheTag(format: "reviews") {
            id: ID!
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(CACHE_TAG, 'Product', FIRST_ORDINAL, [nonResolvableEntityCacheTagErrorMessage()]),
        invalidDirectiveError(CACHE_TAG, 'Review', FIRST_ORDINAL, [nonResolvableEntityCacheTagErrorMessage()]),
      ]);
    });

    test('that an invalid key is reported without an error for the directive', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { product: Product }
          type Product
              @key(fields: "upc")
              @cacheTag(format: "{$key.upc}") {
            id: ID!
          }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toStrictEqual([
        invalidDirectiveError(KEY, 'Product', FIRST_ORDINAL, [
          undefinedFieldInFieldSetErrorMessage('upc', 'Product', 'upc'),
        ]),
      ]);
    });

    describe('federation tests', () => {
      // Each subgraph caches its own part of an entity, so its formats apply only to that part.
      test('that each subgraph retains its own CacheTagConfigurations without a warning', () => {
        const { subgraphConfigBySubgraphName, warnings } = federateSubgraphsSuccess(
          [
            createSubgraph(
              'a',
              `
              type Query { product(id: ID!): Product }
              type Product
                  @key(fields: "id")
                  @cacheTag(format: "product-{$key.id}") {
                id: ID!
                name: String!
              }
            `,
            ),
            createSubgraph(
              'b',
              `
              type Product
                  @key(fields: "id")
                  @cacheTag(format: "reviews-{$key.id}") {
                id: ID!
                reviews: [String!]!
              }
            `,
            ),
            createSubgraph(
              'c',
              `
              type Product @key(fields: "id") { id: ID! price: Int! }
            `,
            ),
          ],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(warnings).toStrictEqual([]);
        const configA = subgraphConfigBySubgraphName.get('a')?.configurationDataByTypeName.get('Product');
        assert.isOk(configA?.entityCaching);
        expect(configA.entityCaching.cacheTagConfigurations).toStrictEqual([
          { format: 'product-{$key.id}', typeName: 'Product' },
        ] satisfies Array<CacheTagConfiguration>);
        const configB = subgraphConfigBySubgraphName.get('b')?.configurationDataByTypeName.get('Product');
        assert.isOk(configB?.entityCaching);
        expect(configB.entityCaching.cacheTagConfigurations).toStrictEqual([
          { format: 'reviews-{$key.id}', typeName: 'Product' },
        ] satisfies Array<CacheTagConfiguration>);
        const configC = subgraphConfigBySubgraphName.get('c')?.configurationDataByTypeName.get('Product');
        assert.isOk(configC);
        expect(configC.entityCaching).toBeUndefined();
      });

      test('that an overridden entity field leaves the CacheTagConfiguration of the entity intact', () => {
        const { subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
          [
            createSubgraph(
              'a',
              `
              type Query { product(id: ID!): Product }
              type Product
                  @key(fields: "id")
                  @cacheTag(format: "product-{$key.id}") {
                id: ID!
                name: String!
                price: Int!
              }
            `,
            ),
            createSubgraph(
              'b',
              `
              type Product @key(fields: "id") { id: ID! name: String! @override(from: "a") }
            `,
            ),
          ],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        const configurationData = subgraphConfigBySubgraphName.get('a')?.configurationDataByTypeName.get('Product');
        assert.isOk(configurationData?.entityCaching);
        expect(configurationData.fieldNames).toStrictEqual(new Set(['id', 'price']));
        expect(configurationData.entityCaching.cacheTagConfigurations).toStrictEqual([
          { format: 'product-{$key.id}', typeName: 'Product' },
        ] satisfies Array<CacheTagConfiguration>);
      });
    });
  });

  describe('location tests', () => {
    test('that the directive is rejected on an Interface', () => {
      const { errors } = normalizeSubgraphFailure(
        createSubgraphWithDefaultName(`
          type Query { node: Node }
          interface Node @cacheTag(format: "node") { id: ID! }
        `),
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toStrictEqual(
        invalidDirectiveError(CACHE_TAG, 'Node', FIRST_ORDINAL, [
          invalidDirectiveLocationErrorMessage(CACHE_TAG, 'INTERFACE'),
        ]),
      );
    });
  });
});

// Returns a subgraph that defines the Query field "products" with the given directives, arguments, and definitions.
function createProductsSubgraph(
  name: SubgraphName,
  directives: string,
  argumentDefinitions = 'id: ID!',
  definitions = '',
): Subgraph {
  return createSubgraph(
    name,
    `
    type Query {
      products(${argumentDefinitions}): [Product!]! ${directives}
    }
    type Product @key(fields: "id") { id: ID! }
    ${definitions}
  `,
  );
}

// Asserts that adding the directive to the subgraphs does not change the errors that federation produces.
function expectErrorsUnchangedByCacheTag(createSubgraphs: (cacheTag: string) => Array<Subgraph>, cacheTag: string) {
  const { errors: expectedErrors } = federateSubgraphsFailure(createSubgraphs(''), ROUTER_COMPATIBILITY_VERSION_ONE);
  const { errors } = federateSubgraphsFailure(createSubgraphs(cacheTag), ROUTER_COMPATIBILITY_VERSION_ONE);
  expect(errors).toStrictEqual(expectedErrors);
}

// Returns the CacheTagConfigurations for a type. Entity-caching config is nested under `.entityCaching`.
function getCacheTagConfigurations(subgraph: Subgraph, typeName: TypeName): Array<CacheTagConfiguration> | undefined {
  const { configurationDataByTypeName, warnings } = normalizeSubgraphSuccess(
    subgraph,
    ROUTER_COMPATIBILITY_VERSION_ONE,
  );
  // A supported usage must not produce a warning.
  expect(warnings).toHaveLength(0);
  const configurationData = configurationDataByTypeName.get(typeName);
  assert.isOk(configurationData);
  return configurationData.entityCaching?.cacheTagConfigurations;
}
