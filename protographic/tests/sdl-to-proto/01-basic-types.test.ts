import { describe, expect, it, test } from 'vitest';
import { compileGraphQLToProto } from '../../src/index.js';
import { expectValidProto } from '../util.js';

describe('SDL to Proto - Basic Types', () => {
  test('should convert scalar types correctly', () => {
    const sdl = `
      type Query {
        stringField: String
        intField: Int
        floatField: Float
        booleanField: Boolean
        idField: ID
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Check that all required components are present
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryBooleanField(QueryBooleanFieldRequest) returns (QueryBooleanFieldResponse) {}
        rpc QueryFloatField(QueryFloatFieldRequest) returns (QueryFloatFieldResponse) {}
        rpc QueryIdField(QueryIdFieldRequest) returns (QueryIdFieldResponse) {}
        rpc QueryIntField(QueryIntFieldRequest) returns (QueryIntFieldResponse) {}
        rpc QueryStringField(QueryStringFieldRequest) returns (QueryStringFieldResponse) {}
      }

      // Request message for stringField operation.
      message QueryStringFieldRequest {
      }
      // Response message for stringField operation.
      message QueryStringFieldResponse {
        optional string string_field = 1;
      }
      // Request message for intField operation.
      message QueryIntFieldRequest {
      }
      // Response message for intField operation.
      message QueryIntFieldResponse {
        optional int32 int_field = 1;
      }
      // Request message for floatField operation.
      message QueryFloatFieldRequest {
      }
      // Response message for floatField operation.
      message QueryFloatFieldResponse {
        optional double float_field = 1;
      }
      // Request message for booleanField operation.
      message QueryBooleanFieldRequest {
      }
      // Response message for booleanField operation.
      message QueryBooleanFieldResponse {
        optional bool boolean_field = 1;
      }
      // Request message for idField operation.
      message QueryIdFieldRequest {
      }
      // Response message for idField operation.
      message QueryIdFieldResponse {
        optional string id_field = 1;
      }"
    `);
  });

  test('should convert non-null types correctly', () => {
    const sdl = `
      type Query {
        requiredString: String!
        requiredInt: Int!
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Check that all required components are present
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryRequiredInt(QueryRequiredIntRequest) returns (QueryRequiredIntResponse) {}
        rpc QueryRequiredString(QueryRequiredStringRequest) returns (QueryRequiredStringResponse) {}
      }

      // Request message for requiredString operation.
      message QueryRequiredStringRequest {
      }
      // Response message for requiredString operation.
      message QueryRequiredStringResponse {
        string required_string = 1;
      }
      // Request message for requiredInt operation.
      message QueryRequiredIntRequest {
      }
      // Response message for requiredInt operation.
      message QueryRequiredIntResponse {
        int32 required_int = 1;
      }"
    `);
  });

  test('should convert list types correctly', () => {
    const sdl = `
      type Query {
        stringList: [String]
        intList: [Int]!
        requiredStrings: [String!]!
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Check that all required components are present
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryIntList(QueryIntListRequest) returns (QueryIntListResponse) {}
        rpc QueryRequiredStrings(QueryRequiredStringsRequest) returns (QueryRequiredStringsResponse) {}
        rpc QueryStringList(QueryStringListRequest) returns (QueryStringListResponse) {}
      }

      // Wrapper message for a list of String.
      message ListOfString {
        message List {
          repeated string items = 1;
        }
        List list = 1;
      }
      // Request message for stringList operation.
      message QueryStringListRequest {
      }
      // Response message for stringList operation.
      message QueryStringListResponse {
        ListOfString string_list = 1;
      }
      // Request message for intList operation.
      message QueryIntListRequest {
      }
      // Response message for intList operation.
      message QueryIntListResponse {
        repeated int32 int_list = 1;
      }
      // Request message for requiredStrings operation.
      message QueryRequiredStringsRequest {
      }
      // Response message for requiredStrings operation.
      message QueryRequiredStringsResponse {
        repeated string required_strings = 1;
      }"
    `);
  });

  test('should convert simple object types correctly', () => {
    const sdl = `
      type User {
        id: ID!
        name: String!
        age: Int
      }
      
      type Query {
        user: User
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Check that all required components are present
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryUser(QueryUserRequest) returns (QueryUserResponse) {}
      }

      // Request message for user operation.
      message QueryUserRequest {
      }
      // Response message for user operation.
      message QueryUserResponse {
        User user = 1;
      }

      message User {
        string id = 1;
        string name = 2;
        optional int32 age = 3;
      }"
    `);
  });

  test('should convert query with arguments correctly', () => {
    const sdl = `
      type User {
        id: ID!
        name: String!
      }
      type Query {
        user(id: ID!): User
        filteredUsers(limit: Int!, offset: Int, nameFilter: String): [User]
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Check that all required components are present
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryFilteredUsers(QueryFilteredUsersRequest) returns (QueryFilteredUsersResponse) {}
        rpc QueryUser(QueryUserRequest) returns (QueryUserResponse) {}
      }

      // Wrapper message for a list of User.
      message ListOfUser {
        message List {
          repeated User items = 1;
        }
        List list = 1;
      }
      // Request message for user operation.
      message QueryUserRequest {
        string id = 1;
      }
      // Response message for user operation.
      message QueryUserResponse {
        User user = 1;
      }
      // Request message for filteredUsers operation.
      message QueryFilteredUsersRequest {
        int32 limit = 1;
        optional int32 offset = 2;
        optional string name_filter = 3;
      }
      // Response message for filteredUsers operation.
      message QueryFilteredUsersResponse {
        ListOfUser filtered_users = 1;
      }

      message User {
        string id = 1;
        string name = 2;
      }"
    `);
  });

  test('should respect custom go_package option', () => {
    const sdl = `
      type Query {
        hello: String
      }
    `;

    const customGoPackage = 'github.com/example/mypackage;mypackage';
    const { proto: protoText } = compileGraphQLToProto(sdl, {
      serviceName: 'CustomService',
      packageName: 'custom.v1',
      protoOptions: [
        {
          name: 'go_package',
          constant: `"github.com/example/mypackage;mypackage"`,
        },
      ],
    });

    // Validate Proto definition
    expectValidProto(protoText);

    // Check that the custom go_package is used
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package custom.v1;

      option go_package = "github.com/example/mypackage;mypackage";

      // Service definition for CustomService
      service CustomService {
        rpc QueryHello(QueryHelloRequest) returns (QueryHelloResponse) {}
      }

      // Request message for hello operation.
      message QueryHelloRequest {
      }
      // Response message for hello operation.
      message QueryHelloResponse {
        optional string hello = 1;
      }"
    `);
  });

  test('should not create messages for root operation types', () => {
    const sdl = `
      type Query {
        field1: String
      }
      
      type Mutation {
        field2(input: String): Int
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Snapshot the output to ensure stability
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc MutationField2(MutationField2Request) returns (MutationField2Response) {}
        rpc QueryField1(QueryField1Request) returns (QueryField1Response) {}
      }

      // Request message for field1 operation.
      message QueryField1Request {
      }
      // Response message for field1 operation.
      message QueryField1Response {
        optional string field_1 = 1;
      }
      // Request message for field2 operation.
      message MutationField2Request {
        optional string input = 1;
      }
      // Response message for field2 operation.
      message MutationField2Response {
        optional int32 field_2 = 1;
      }"
    `);
  });

  test('should handle list arguments correctly', () => {
    const sdl = `
      enum CategoryKind {
        BOOK
        ELECTRONICS
        FURNITURE
        OTHER
      }
      
      type Category {
        id: ID!
        name: String!
        kind: CategoryKind!
      }
      
      type Query {
        categoriesByKinds(kinds: [CategoryKind!]!): [Category!]!
        filterItems(ids: [ID!]!, tags: [String]!): [String!]!
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Check that list arguments have the 'repeated' keyword
    expect(protoText).toContain('repeated CategoryKind kinds = ');
    expect(protoText).toContain('repeated string ids = ');
    expect(protoText).toContain('repeated string tags = ');

    // Full snapshot to ensure overall structure is correct
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryCategoriesByKinds(QueryCategoriesByKindsRequest) returns (QueryCategoriesByKindsResponse) {}
        rpc QueryFilterItems(QueryFilterItemsRequest) returns (QueryFilterItemsResponse) {}
      }

      // Request message for categoriesByKinds operation.
      message QueryCategoriesByKindsRequest {
        repeated CategoryKind kinds = 1;
      }
      // Response message for categoriesByKinds operation.
      message QueryCategoriesByKindsResponse {
        repeated Category categories_by_kinds = 1;
      }
      // Request message for filterItems operation.
      message QueryFilterItemsRequest {
        repeated string ids = 1;
        repeated string tags = 2;
      }
      // Response message for filterItems operation.
      message QueryFilterItemsResponse {
        repeated string filter_items = 1;
      }

      message Category {
        string id = 1;
        string name = 2;
        CategoryKind kind = 3;
      }

      enum CategoryKind {
        CATEGORY_KIND_UNSPECIFIED = 0;
        CATEGORY_KIND_BOOK = 1;
        CATEGORY_KIND_ELECTRONICS = 2;
        CATEGORY_KIND_FURNITURE = 3;
        CATEGORY_KIND_OTHER = 4;
      }"
    `);
  });

  test('should handle nested list types correctly', () => {
    const sdl = `
      type Matrix {
        values: [[Int!]!]!
        labels: [String!]!
      }
      
      type Query {
        getMatrix: Matrix
        processMatrix(matrix: [[Float!]!]!): [[Int!]!]!
        transformData(points: [[Point!]]): [String]
      }
      
      type Point {
        x: Float!
        y: Float!
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    // Validate Proto definition
    expectValidProto(protoText);

    // Full snapshot to ensure overall structure is correct
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryGetMatrix(QueryGetMatrixRequest) returns (QueryGetMatrixResponse) {}
        rpc QueryProcessMatrix(QueryProcessMatrixRequest) returns (QueryProcessMatrixResponse) {}
        rpc QueryTransformData(QueryTransformDataRequest) returns (QueryTransformDataResponse) {}
      }

      // Wrapper message for a list of Float.
      message ListOfFloat {
        message List {
          repeated double items = 1;
        }
        List list = 1;
      }
      // Wrapper message for a list of Int.
      message ListOfInt {
        message List {
          repeated int32 items = 1;
        }
        List list = 1;
      }
      // Wrapper message for a list of Float.
      message ListOfListOfFloat {
        message List {
          repeated ListOfFloat items = 1;
        }
        List list = 1;
      }
      // Wrapper message for a list of Int.
      message ListOfListOfInt {
        message List {
          repeated ListOfInt items = 1;
        }
        List list = 1;
      }
      // Wrapper message for a list of Point.
      message ListOfListOfPoint {
        message List {
          repeated ListOfPoint items = 1;
        }
        List list = 1;
      }
      // Wrapper message for a list of Point.
      message ListOfPoint {
        message List {
          repeated Point items = 1;
        }
        List list = 1;
      }
      // Wrapper message for a list of String.
      message ListOfString {
        message List {
          repeated string items = 1;
        }
        List list = 1;
      }
      // Request message for getMatrix operation.
      message QueryGetMatrixRequest {
      }
      // Response message for getMatrix operation.
      message QueryGetMatrixResponse {
        Matrix get_matrix = 1;
      }
      // Request message for processMatrix operation.
      message QueryProcessMatrixRequest {
        ListOfListOfFloat matrix = 1;
      }
      // Response message for processMatrix operation.
      message QueryProcessMatrixResponse {
        ListOfListOfInt process_matrix = 1;
      }
      // Request message for transformData operation.
      message QueryTransformDataRequest {
        ListOfListOfPoint points = 1;
      }
      // Response message for transformData operation.
      message QueryTransformDataResponse {
        ListOfString transform_data = 1;
      }

      message Matrix {
        ListOfListOfInt values = 1;
        repeated string labels = 2;
      }

      message Point {
        double x = 1;
        double y = 2;
      }"
    `);
  });

  test('should convert nullable scalar types to proto3 optional', () => {
    const sdl = `
      type Query {
        nullableString: String
        nullableInt: Int
        nullableFloat: Float
        nullableBoolean: Boolean
        nullableId: ID
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl);

    expectValidProto(protoText);
    expect(protoText).not.toContain('google/protobuf/wrappers.proto');
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryNullableBoolean(QueryNullableBooleanRequest) returns (QueryNullableBooleanResponse) {}
        rpc QueryNullableFloat(QueryNullableFloatRequest) returns (QueryNullableFloatResponse) {}
        rpc QueryNullableId(QueryNullableIdRequest) returns (QueryNullableIdResponse) {}
        rpc QueryNullableInt(QueryNullableIntRequest) returns (QueryNullableIntResponse) {}
        rpc QueryNullableString(QueryNullableStringRequest) returns (QueryNullableStringResponse) {}
      }

      // Request message for nullableString operation.
      message QueryNullableStringRequest {
      }
      // Response message for nullableString operation.
      message QueryNullableStringResponse {
        optional string nullable_string = 1;
      }
      // Request message for nullableInt operation.
      message QueryNullableIntRequest {
      }
      // Response message for nullableInt operation.
      message QueryNullableIntResponse {
        optional int32 nullable_int = 1;
      }
      // Request message for nullableFloat operation.
      message QueryNullableFloatRequest {
      }
      // Response message for nullableFloat operation.
      message QueryNullableFloatResponse {
        optional double nullable_float = 1;
      }
      // Request message for nullableBoolean operation.
      message QueryNullableBooleanRequest {
      }
      // Response message for nullableBoolean operation.
      message QueryNullableBooleanResponse {
        optional bool nullable_boolean = 1;
      }
      // Request message for nullableId operation.
      message QueryNullableIdRequest {
      }
      // Response message for nullableId operation.
      message QueryNullableIdResponse {
        optional string nullable_id = 1;
      }"
    `);
  });

  test('should convert nullable scalar types to wrapper types when useWrapperTypes is true', () => {
    const sdl = `
      type Query {
        nullableString: String
        nullableInt: Int
        nullableFloat: Float
        nullableBoolean: Boolean
        nullableId: ID
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl, { useWrapperTypes: true });

    // Validate Proto definition
    expectValidProto(protoText);

    // Full snapshot to ensure overall structure is correct
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      import "google/protobuf/wrappers.proto";

      // Service definition for DefaultService
      service DefaultService {
        rpc QueryNullableBoolean(QueryNullableBooleanRequest) returns (QueryNullableBooleanResponse) {}
        rpc QueryNullableFloat(QueryNullableFloatRequest) returns (QueryNullableFloatResponse) {}
        rpc QueryNullableId(QueryNullableIdRequest) returns (QueryNullableIdResponse) {}
        rpc QueryNullableInt(QueryNullableIntRequest) returns (QueryNullableIntResponse) {}
        rpc QueryNullableString(QueryNullableStringRequest) returns (QueryNullableStringResponse) {}
      }

      // Request message for nullableString operation.
      message QueryNullableStringRequest {
      }
      // Response message for nullableString operation.
      message QueryNullableStringResponse {
        google.protobuf.StringValue nullable_string = 1;
      }
      // Request message for nullableInt operation.
      message QueryNullableIntRequest {
      }
      // Response message for nullableInt operation.
      message QueryNullableIntResponse {
        google.protobuf.Int32Value nullable_int = 1;
      }
      // Request message for nullableFloat operation.
      message QueryNullableFloatRequest {
      }
      // Response message for nullableFloat operation.
      message QueryNullableFloatResponse {
        google.protobuf.DoubleValue nullable_float = 1;
      }
      // Request message for nullableBoolean operation.
      message QueryNullableBooleanRequest {
      }
      // Response message for nullableBoolean operation.
      message QueryNullableBooleanResponse {
        google.protobuf.BoolValue nullable_boolean = 1;
      }
      // Request message for nullableId operation.
      message QueryNullableIdRequest {
      }
      // Response message for nullableId operation.
      message QueryNullableIdResponse {
        google.protobuf.StringValue nullable_id = 1;
      }"
    `);
  });

  test('should use wrapper types in nested and recursive scenarios', () => {
    const sdl = `
      type User {
        id: ID!
        name: String!
        email: String
        profile: UserProfile
        friends: [User]
      }

      type UserProfile {
        bio: String
        age: Int
        isVerified: Boolean
        socialLinks: SocialLinks
      }

      type SocialLinks {
        twitter: String
        linkedin: String
        website: String
      }

      type TreeNode {
        id: ID!
        value: String
        weight: Float
        isLeaf: Boolean!
        children: [TreeNode]
        parent: TreeNode
      }

      type Query {
        user(id: ID!): User
        tree(id: ID!): TreeNode
      }

      input UserInput {
        name: String!
        email: String
        profile: UserProfileInput
      }

      input UserProfileInput {
        bio: String
        age: Int
        isVerified: Boolean
      }

      type Mutation {
        createUser(input: UserInput!): User
        updateTreeNode(id: ID!, value: String, weight: Float): TreeNode
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl, { useWrapperTypes: true });

    // Validate Proto definition
    expectValidProto(protoText);

    // Full snapshot to ensure wrapper types are used correctly in nested and recursive scenarios
    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      import "google/protobuf/wrappers.proto";

      // Service definition for DefaultService
      service DefaultService {
        rpc MutationCreateUser(MutationCreateUserRequest) returns (MutationCreateUserResponse) {}
        rpc MutationUpdateTreeNode(MutationUpdateTreeNodeRequest) returns (MutationUpdateTreeNodeResponse) {}
        rpc QueryTree(QueryTreeRequest) returns (QueryTreeResponse) {}
        rpc QueryUser(QueryUserRequest) returns (QueryUserResponse) {}
      }

      // Wrapper message for a list of TreeNode.
      message ListOfTreeNode {
        message List {
          repeated TreeNode items = 1;
        }
        List list = 1;
      }
      // Wrapper message for a list of User.
      message ListOfUser {
        message List {
          repeated User items = 1;
        }
        List list = 1;
      }
      // Request message for user operation.
      message QueryUserRequest {
        string id = 1;
      }
      // Response message for user operation.
      message QueryUserResponse {
        User user = 1;
      }
      // Request message for tree operation.
      message QueryTreeRequest {
        string id = 1;
      }
      // Response message for tree operation.
      message QueryTreeResponse {
        TreeNode tree = 1;
      }
      // Request message for createUser operation.
      message MutationCreateUserRequest {
        UserInput input = 1;
      }
      // Response message for createUser operation.
      message MutationCreateUserResponse {
        User create_user = 1;
      }
      // Request message for updateTreeNode operation.
      message MutationUpdateTreeNodeRequest {
        string id = 1;
        google.protobuf.StringValue value = 2;
        google.protobuf.DoubleValue weight = 3;
      }
      // Response message for updateTreeNode operation.
      message MutationUpdateTreeNodeResponse {
        TreeNode update_tree_node = 1;
      }

      message User {
        string id = 1;
        string name = 2;
        google.protobuf.StringValue email = 3;
        UserProfile profile = 4;
        ListOfUser friends = 5;
      }

      message TreeNode {
        string id = 1;
        google.protobuf.StringValue value = 2;
        google.protobuf.DoubleValue weight = 3;
        bool is_leaf = 4;
        ListOfTreeNode children = 5;
        TreeNode parent = 6;
      }

      message UserInput {
        string name = 1;
        google.protobuf.StringValue email = 2;
        UserProfileInput profile = 3;
      }

      message UserProfile {
        google.protobuf.StringValue bio = 1;
        google.protobuf.Int32Value age = 2;
        google.protobuf.BoolValue is_verified = 3;
        SocialLinks social_links = 4;
      }

      message SocialLinks {
        google.protobuf.StringValue twitter = 1;
        google.protobuf.StringValue linkedin = 2;
        google.protobuf.StringValue website = 3;
      }

      message UserProfileInput {
        google.protobuf.StringValue bio = 1;
        google.protobuf.Int32Value age = 2;
        google.protobuf.BoolValue is_verified = 3;
      }"
    `);
  });
});

describe('SDL custom scalar mappings', () => {
  const schema = `
    scalar BigInt
    scalar DateTime
    scalar Other
    type Query {
      count(min: BigInt!): BigInt
      counts: [BigInt!]!
      times: [[DateTime!]!]
      other: Other
    }
  `;
  const customScalarMappings = { BigInt: 'int64', DateTime: 'google.protobuf.Timestamp' };

  test('Mapped scalars retain nullability in arguments, responses and nested lists', () => {
    const { proto } = compileGraphQLToProto(schema, { customScalarMappings });
    expect(proto).toContain('int64 min = 1;');
    expect(proto).toContain('optional int64 count = 1;');
    expect(proto).toContain('repeated int64 counts = 1;');
    expect(proto).toContain('repeated google.protobuf.Timestamp items = 1;');
    expect(proto).toContain('import "google/protobuf/timestamp.proto";');
    expect(proto).toContain('optional string other = 1;');
  });

  test('Legacy wrappers follow the mapped primitive and leave well-known messages unwrapped', () => {
    const { proto } = compileGraphQLToProto(schema, { customScalarMappings, useWrapperTypes: true });
    expect(proto).toContain('google.protobuf.Int64Value count = 1;');
    expect(proto).toContain('repeated google.protobuf.Timestamp items = 1;');
    expect(proto).toContain('google.protobuf.StringValue other = 1;');
  });

  test('An unsupported scalar target identifies the scalar and the target', () => {
    expect(() => compileGraphQLToProto(schema, { customScalarMappings: { BigInt: 'invalid' } })).toThrow(
      'Unsupported protobuf type "invalid" for scalar "BigInt"',
    );
  });
});

test('Decimal fields and list elements share one Google Common Protos import in legacy wrapper mode', () => {
  const { proto } = compileGraphQLToProto(
    `
      scalar Decimal
      input PriceFilter { minimum: Decimal }
      type Query { prices(filter: PriceFilter, maximum: Decimal!): [Decimal!]! }
    `,
    { customScalarMappings: { Decimal: 'google.type.Decimal' }, useWrapperTypes: true },
  );
  expect(proto.match(/import "google\/type\/decimal.proto";/g)).toHaveLength(1);
  expect(proto).toContain('google.type.Decimal minimum = 1;');
  expect(proto).toContain('google.type.Decimal maximum =');
  expect(proto).toContain('repeated google.type.Decimal prices = 1;');
  expect(proto).not.toContain('wrappers.proto');
});
