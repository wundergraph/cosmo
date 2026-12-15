import { describe, expect, it } from 'vitest';
import { compileGraphQLToProto } from '../../src/index.js';
import { expectValidProto, getFieldNumbersFromMessage, getReservedNumbers, loadProtoFromText } from '../util.js';

describe('SDL to Proto Options', () => {
  const simpleSDL = `
    type Query {
      hello: String
    }
  `;

  it('should generate proto with go_package option', () => {
    const sdl = `
      type Query {
        stringField: String
        intField: Int
        floatField: Float
        booleanField: Boolean
        idField: ID
      }
    `;

    const { proto: protoText } = compileGraphQLToProto(sdl, {
      protoOptions: [
        {
          name: 'go_package',
          constant: `"github.com/wundergraph/cosmo/protographic"`,
        },
      ],
    });

    expectValidProto(protoText);

    expect(protoText).toMatchInlineSnapshot(`
      "syntax = "proto3";
      package service.v1;

      option go_package = "github.com/wundergraph/cosmo/protographic";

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

  it('should generate proto with java_package option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'java_package', constant: '"com.example.myservice"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option java_package = "com.example.myservice";');
  });

  it('should generate proto with java_outer_classname option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'java_outer_classname', constant: '"MyServiceProto"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option java_outer_classname = "MyServiceProto";');
  });

  it('should generate proto with java_multiple_files option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'java_multiple_files', constant: 'true' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option java_multiple_files = true;');
  });

  it('should generate proto with all Java options', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [
        { name: 'java_package', constant: '"com.example.myservice"' },
        { name: 'java_outer_classname', constant: '"MyServiceProto"' },
        { name: 'java_multiple_files', constant: 'true' },
      ],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option java_package = "com.example.myservice";');
    expect(protoText).toContain('option java_outer_classname = "MyServiceProto";');
    expect(protoText).toContain('option java_multiple_files = true;');
  });

  it('should generate proto with csharp_namespace option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'csharp_namespace', constant: '"Example.MyService"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option csharp_namespace = "Example.MyService";');
  });

  it('should generate proto with ruby_package option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'ruby_package', constant: '"MyService::Proto"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option ruby_package = "MyService::Proto";');
  });

  it('should generate proto with php_namespace option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'php_namespace', constant: '"Example\\MyService"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option php_namespace = "Example\\MyService";');
  });

  it('should generate proto with php_metadata_namespace option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'php_metadata_namespace', constant: '"Example\\MyService\\Metadata"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option php_metadata_namespace = "Example\\MyService\\Metadata";');
  });

  it('should generate proto with objc_class_prefix option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'objc_class_prefix', constant: '"MS"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option objc_class_prefix = "MS";');
  });

  it('should generate proto with swift_prefix option', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [{ name: 'swift_prefix', constant: '"MyService"' }],
    });

    expectValidProto(protoText);
    expect(protoText).toContain('option swift_prefix = "MyService";');
  });

  it('should generate proto with multiple language options', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [
        { name: 'go_package', constant: '"github.com/example/myservice"' },
        { name: 'java_package', constant: '"com.example.myservice"' },
        { name: 'java_outer_classname', constant: '"MyServiceProto"' },
        { name: 'java_multiple_files', constant: 'true' },
        { name: 'csharp_namespace', constant: '"Example.MyService"' },
        { name: 'ruby_package', constant: '"MyService::Proto"' },
        { name: 'php_namespace', constant: '"Example\\MyService"' },
        { name: 'swift_prefix', constant: '"MS"' },
      ],
    });

    expectValidProto(protoText);

    // Verify all options are present
    expect(protoText).toContain('option go_package = "github.com/example/myservice";');
    expect(protoText).toContain('option java_package = "com.example.myservice";');
    expect(protoText).toContain('option java_outer_classname = "MyServiceProto";');
    expect(protoText).toContain('option java_multiple_files = true;');
    expect(protoText).toContain('option csharp_namespace = "Example.MyService";');
    expect(protoText).toContain('option ruby_package = "MyService::Proto";');
    expect(protoText).toContain('option php_namespace = "Example\\MyService";');
    expect(protoText).toContain('option swift_prefix = "MS";');
  });

  it('should generate proto with options in sorted order', () => {
    const { proto: protoText } = compileGraphQLToProto(simpleSDL, {
      protoOptions: [
        { name: 'swift_prefix', constant: '"MS"' },
        { name: 'go_package', constant: '"github.com/example/myservice"' },
        { name: 'java_package', constant: '"com.example.myservice"' },
      ],
    });

    expectValidProto(protoText);

    // Extract the options section
    const lines = protoText.split('\n');
    const optionLines = lines.filter((line) => line.trim().startsWith('option '));

    // Verify options are sorted alphabetically
    expect(optionLines.length).toBeGreaterThan(0);
    const sortedOptions = [...optionLines].sort();
    expect(optionLines).toEqual(sortedOptions);
  });
});

describe('Input field masks', () => {
  const schema = `
    type Query { ping: String user(id: ID!): User }
    type Mutation { update(patch: Patch!): User }
    input Patch { displayName: String children: [Patch!]! }
    type User @key(fields: "id") {
      id: ID!
      name: String! @external
      greeting(prefix: String): String! @requires(fields: "name")
      posts(limit: Int): [String!]!
    }
  `;

  it.each([
    { scalarType: 'optional scalars', useWrapperTypes: false },
    { scalarType: 'wrapper types', useWrapperTypes: true },
  ])('Only input objects and argument messages gain masks when using $scalarType', ({ useWrapperTypes }) => {
    const original = compileGraphQLToProto(schema, { useWrapperTypes });
    expect(original.proto).not.toContain('field_mask');
    const { proto, lockData } = compileGraphQLToProto(schema, {
      useWrapperTypes,
      inputFieldMask: true,
      lockData: structuredClone(original.lockData!),
    });
    expectValidProto(proto);
    expect(proto).toContain('import "google/protobuf/field_mask.proto";');
    const root = loadProtoFromText(proto);
    const maskNumbers = {
      QueryUserRequest: 2,
      MutationUpdateRequest: 2,
      Patch: 3,
      ResolveUserPostsArgs: 2,
      RequireUserGreetingByIdArgs: 2,
    };
    for (const [name, id] of Object.entries(maskNumbers)) {
      const message = root.lookupType(name);
      expect(message.fields.input_field_mask).toMatchObject({ type: 'google.protobuf.FieldMask', id });
      expect(lockData!.messages[name].fields.input_field_mask).toBe(id);
    }
    expect(proto.match(/google.protobuf.FieldMask input_field_mask/g)).toHaveLength(Object.keys(maskNumbers).length);
    expect(root.lookupType('Patch').fields.display_name.id).toBe(1);
    expect(root.lookupType('Patch').fields.children.id).toBe(2);
    expect(lockData).toMatchObject(original.lockData!);
  });

  it('Adding input fields and appending resolver arguments preserves mask numbers', () => {
    const initial = compileGraphQLToProto(schema, { inputFieldMask: true });
    const updated = schema
      .replace('update(patch:', 'update(id: ID!, patch:')
      .replace('displayName: String', 'lastName: String displayName: String')
      .replace('posts(limit: Int)', 'posts(limit: Int, offset: Int)')
      .replace('greeting(prefix: String)', 'greeting(prefix: String, suffix: String)');
    const { proto, lockData } = compileGraphQLToProto(updated, {
      inputFieldMask: true,
      lockData: structuredClone(initial.lockData!),
    });
    expectValidProto(proto);
    const root = loadProtoFromText(proto);
    expect(getFieldNumbersFromMessage(root, 'MutationUpdateRequest')).toEqual({ patch: 1, input_field_mask: 2, id: 3 });
    expect(getFieldNumbersFromMessage(root, 'Patch')).toEqual({
      display_name: 1,
      children: 2,
      input_field_mask: 3,
      last_name: 4,
    });
    expect(getFieldNumbersFromMessage(root, 'ResolveUserPostsArgs')).toEqual({
      limit: 1,
      input_field_mask: 2,
      offset: 3,
    });
    expect(getFieldNumbersFromMessage(root, 'RequireUserGreetingByIdArgs')).toEqual({
      prefix: 1,
      input_field_mask: 2,
      suffix: 3,
    });
    for (const name of ['MutationUpdateRequest', 'Patch', 'ResolveUserPostsArgs', 'RequireUserGreetingByIdArgs']) {
      const numbers = root.lookupType(name).fieldsArray.map((field) => field.id);
      expect(numbers).toEqual([...numbers].sort((a, b) => a - b));
    }
    expect(lockData).toMatchObject(initial.lockData!);
  });

  it('Resolver arguments skip the locked mask number even when masks are disabled', () => {
    const initial = compileGraphQLToProto(schema, { inputFieldMask: true });
    const updated = schema
      .replace('posts(limit: Int)', 'posts(offset: Int, limit: Int)')
      .replace('greeting(prefix: String)', 'greeting(suffix: String, prefix: String)');
    const { proto, lockData } = compileGraphQLToProto(updated, { lockData: initial.lockData! });
    expectValidProto(proto);
    const root = loadProtoFromText(proto);
    expect(getFieldNumbersFromMessage(root, 'ResolveUserPostsArgs')).toEqual({ offset: 1, limit: 3 });
    expect(getFieldNumbersFromMessage(root, 'RequireUserGreetingByIdArgs')).toEqual({ suffix: 1, prefix: 3 });
    for (const name of ['ResolveUserPostsArgs', 'RequireUserGreetingByIdArgs']) {
      expect(getReservedNumbers(root, name)).toEqual([2]);
      expect(lockData!.messages[name].fields).toEqual({ input_field_mask: 2 });
    }
  });

  it('A removed field number stays reserved when masks are enabled and a removed mask number stays reserved', () => {
    const original = compileGraphQLToProto('type Query { user(id: ID!, name: String): String }');
    const schema = 'type Query { user(id: ID!): String }';
    const masked = compileGraphQLToProto(schema, { inputFieldMask: true, lockData: original.lockData! });
    expect(masked.lockData!.messages.QueryUserRequest).toEqual({
      fields: { id: 1, input_field_mask: 3 },
      reservedNumbers: [2],
    });
    const disabled = compileGraphQLToProto(schema, { lockData: masked.lockData! });
    expect(disabled.proto).not.toContain('field_mask');
    expect(disabled.lockData!.messages.QueryUserRequest).toEqual({ fields: { id: 1 }, reservedNumbers: [2, 3] });
  });

  it('A new input field named displayName skips the reserved mask number after masks are disabled', () => {
    const schema = 'type Query { product(product: ProductInput!): String } input ProductInput { id: ID! }';
    const masked = compileGraphQLToProto(schema, { inputFieldMask: true });
    const disabled = compileGraphQLToProto(schema, { lockData: masked.lockData! });
    const { proto, lockData } = compileGraphQLToProto(schema.replace('id: ID!', 'id: ID! displayName: String'), {
      lockData: disabled.lockData!,
    });
    expect(lockData!.messages.ProductInput).toEqual({ fields: { id: 1, displayName: 3 }, reservedNumbers: [2] });
    expect(getFieldNumbersFromMessage(loadProtoFromText(proto), 'ProductInput')).toEqual({ id: 1, display_name: 3 });
  });

  it('A schema with no inputs needs no field mask import', () => {
    const schema = 'type Query { ping: String }';
    expect(compileGraphQLToProto(schema, { inputFieldMask: true })).toEqual(compileGraphQLToProto(schema));
  });

  it('An argument named inputFieldMask is allowed only when masks are disabled', () => {
    const schema = 'type Query { user(inputFieldMask: String): String }';
    expectValidProto(compileGraphQLToProto(schema).proto);
    expect(() => compileGraphQLToProto(schema, { inputFieldMask: true })).toThrow(
      'QueryUserRequest already has a field named input_field_mask',
    );
  });
});
