package variablesvalidation

import (
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/apollocompatibility"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/errorcodes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestVariablesValidationApolloCompatibility(t *testing.T) {
	t.Run("extension code is propagated with apollo compatibility flag", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: String!): String }`,
			operation: `query Foo($input: String!) { hello(filter: $input) }`,
			variables: `{"input":null}`,
		}
		err := runTestWithOptions(t, tc, VariablesValidatorOptions{
			ApolloCompatibilityFlags: apollocompatibility.Flags{
				ReplaceInvalidVarError: true,
			},
		})
		assert.Equal(t, &InvalidVariableError{
			ExtensionCode: errorcodes.BadUserInput,
			Message:       `Variable "$input" got invalid value null; Expected non-nullable type "String!" not to be null.`,
		}, err)
	})

	t.Run("apollo router compatibility overrides apollo gateway compatibility", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: String!): String }`,
			operation: `query Foo($input: String!) { hello(filter: $input) }`,
			variables: `{"input":null}`,
		}
		err := runTestWithOptions(t, tc, VariablesValidatorOptions{
			ApolloCompatibilityFlags: apollocompatibility.Flags{
				ReplaceInvalidVarError: true,
			},
			ApolloRouterCompatibilityFlags: apollocompatibility.ApolloRouterFlags{
				ReplaceInvalidVarError: true,
			},
		})
		assert.Equal(t, &InvalidVariableError{
			ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
			Message:       `invalid type for variable: 'input'`,
		}, err)
	})

	t.Run("extension code and reduced error is propagated with apollo router compatibility flag", func(t *testing.T) {
		// With the apollo router compatibility flag set, a variety of invalid variable errors should be changed
		// with a different extension and message

		// Shadow runTest to use the apollo router compatibility flag
		runTest := func(t *testing.T, tc testCase) error {
			return runTestWithOptions(t, tc, VariablesValidatorOptions{
				ApolloRouterCompatibilityFlags: apollocompatibility.ApolloRouterFlags{
					ReplaceInvalidVarError: true,
				},
			})
		}
		t.Run("variableRequired", func(t *testing.T) {
			tc := testCase{
				schema:    `type Query { hello(arg: String!): String }`,
				operation: `query Foo($bar: String!) { hello }`,
				variables: `{}`,
			}
			err := runTest(t, tc)
			assert.Equal(t, &InvalidVariableError{
				ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
				Message:       `invalid type for variable: 'bar'`,
			}, err)
		})

		t.Run("variableRequiredNotProvided", func(t *testing.T) {
			tc := testCase{
				schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
				operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
				variables: `{"bar":{}}`,
			}
			err := runTest(t, tc)
			assert.Equal(t, &InvalidVariableError{
				ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
				Message:       `invalid type for variable: 'bar'`,
			}, err)
		})

		t.Run("variableInvalidObjectType", func(t *testing.T) {
			tc := testCase{
				schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
				operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
				variables: `{"bar":true}`,
			}
			err := runTest(t, tc)
			assert.Equal(t, &InvalidVariableError{
				ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
				Message:       `invalid type for variable: 'bar'`,
			}, err)
		})

		t.Run("variableInvalidNestedType", func(t *testing.T) {
			tc := testCase{
				schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
				operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
				variables: `{"input":{"bar":123}}`,
			}
			err := runTest(t, tc)
			assert.Equal(t, &InvalidVariableError{
				ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
				Message:       `invalid type for variable: 'input'`,
			}, err)
		})

		t.Run("variableFieldNotDefined", func(t *testing.T) {
			tc := testCase{
				schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
				operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
				variables: `{"input":{"foo":{"bar":"hello","baz":"world"}}}`,
			}
			err := runTest(t, tc)
			assert.Equal(t, &InvalidVariableError{
				ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
				Message:       `invalid type for variable: 'input'`,
			}, err)
		})

		// Apollo Router actually doesn't validate this case, but if they did, they would probably
		// return this error
		t.Run("variableEnumValueDoesNotExist", func(t *testing.T) {
			tc := testCase{
				schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
				operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
				variables: `{"bar":"BAZ"}`,
			}
			err := runTest(t, tc)
			assert.Equal(t, &InvalidVariableError{
				ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
				Message:       `invalid type for variable: 'bar'`,
			}, err)
		})

		t.Run("variableInvalidNull", func(t *testing.T) {
			tc := testCase{
				schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
				operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
				variables: `{"bar":null}`,
			}
			err := runTest(t, tc)
			assert.Equal(t, &InvalidVariableError{
				ExtensionCode: errorcodes.ValidationInvalidTypeVariable,
				Message:       `invalid type for variable: 'bar'`,
			}, err)
		})
	})

	t.Run("apollo router compatibility ignore null variables", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: String!): String }`,
			operation: `query Foo($input: String!) { hello(filter: $input) }`,
			variables: `{"input":null}`,
		}
		err := runTestWithOptions(t, tc, VariablesValidatorOptions{
			ApolloRouterCompatibilityFlags: apollocompatibility.ApolloRouterFlags{
				SkipNullVariablesError: true,
			},
		})
		assert.Nil(t, err)
	})
}

func TestVariablesValidation(t *testing.T) {
	t.Run("required field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: String!): String }`,
			operation: `query Foo($bar: String!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required field argument not provided - with mapping", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: String!): String }`,
			operation: `query Foo($bar: String!) { hello }`,
			variables: `{}`,
			mapping:   map[string]string{"bar": "bazz"},
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bazz" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("a missing required input produces an error", func(t *testing.T) {
		tc := testCase{
			schema:    inputSchema,
			operation: `query Foo($input: SelfSatisfiedInput!) { satisfied }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" of required type "SelfSatisfiedInput!" was not provided.`, err.Error())
	})

	t.Run("provided required input fields with default values do not produce validation errors", func(t *testing.T) {
		tc := testCase{
			schema:    inputSchema,
			operation: `query Foo($input: SelfSatisfiedInput!) { satisfied(input: $input) }`,
			variables: `{ "input": { } }`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("unprovided required input fields without default values produce validation errors #1 - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    inputSchema,
			operation: `query Foo($input: SelfUnsatisfiedInput!) { unsatisfied(input: $input) }`,
			variables: `{ "input": { } }`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {}; Field "nested" of required type "NestedSelfSatisfiedInput!" was not provided.`, err.Error())
	})

	t.Run("unprovided required input fields without default values produce validation errors #1", func(t *testing.T) {
		tc := testCase{
			schema:    inputSchema,
			operation: `query Foo($input: SelfUnsatisfiedInput!) { unsatisfied(input: $input) }`,
			variables: `{ "input": { } }`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "nested" of required type "NestedSelfSatisfiedInput!" was not provided.`, err.Error())
	})

	t.Run("unprovided required input fields without default values produce validation errors #2 - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    inputSchema,
			operation: `query Foo($input: SelfUnsatisfiedInput!) { unsatisfied(input: $input) }`,
			variables: `{ "input": { "nested": { }, "value": "string" } }`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"nested":{},"value":"string"}; Field "secondNested" of required type "NestedSelfSatisfiedInput!" was not provided.`, err.Error())
	})

	t.Run("unprovided required input fields without default values produce validation errors #2", func(t *testing.T) {
		tc := testCase{
			schema:    inputSchema,
			operation: `query Foo($input: SelfUnsatisfiedInput!) { unsatisfied(input: $input) }`,
			variables: `{ "input": { "nested": { }, "value": "string" } }`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "secondNested" of required type "NestedSelfSatisfiedInput!" was not provided.`, err.Error())
	})

	t.Run("provided but empty nested required inputs with default values do not produce validation errors", func(t *testing.T) {
		tc := testCase{
			schema:    inputSchema,
			operation: `query Foo($input: SelfUnsatisfiedInput!) { unsatisfied(input: $input) }`,
			variables: `{ "input": { "nested": { }, "secondNested": { } } }`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("not required field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: String): String }`,
			operation: `query Foo($bar: String) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required field argument provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: String!): String }`,
			operation: `query Foo($bar: String!) { hello(arg: $bar) }`,
			variables: `{"bar": "world"}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("nested argument is value instead of list - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(input: Input): String } input Input { bar: [String]! }`,
			operation: `query Foo($input: Input) { hello(input: $input) }`,
			variables: `{"input":{"bar":"world"}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.NotNil(t, err)
		assert.Equal(t, `Variable "$input" got invalid value "world" at "input.bar"; Got input type "String", want: "[String]"`, err.Error())
	})

	t.Run("nested argument is value instead of list", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(input: Input): String } input Input { bar: [String]! }`,
			operation: `query Foo($input: Input) { hello(input: $input) }`,
			variables: `{"input":{"bar":"world"}}`,
		}
		err := runTest(t, tc)
		require.NotNil(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; Got input type "String", want: "[String]"`, err.Error())
	})

	t.Run("nested argument is value instead of list - with mapping", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(input: Input): String } input Input { bar: [String]! }`,
			operation: `query Foo($input: Input) { hello(input: $input) }`,
			variables: `{"honeypot":{"bar":"world"}}`,
			mapping:   map[string]string{"input": "honeypot"},
		}
		err := runTest(t, tc)
		require.NotNil(t, err)
		assert.Equal(t, `Variable "$honeypot" got invalid value at "honeypot.bar"; Got input type "String", want: "[String]"`, err.Error())
	})

	t.Run("nested enum argument is value instead of list - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(input: Input): String } input Input { bar: [MyNum]! } enum MyNum { ONE TWO }`,
			operation: `query Foo($input: Input) { hello(input: $input) }`,
			variables: `{"input":{"bar":"ONE"}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.NotNil(t, err)
		assert.Equal(t, `Variable "$input" got invalid value "ONE" at "input.bar"; Got input type "MyNum", want: "[MyNum]"`, err.Error())
	})

	t.Run("nested enum argument is value instead of list", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(input: Input): String } input Input { bar: [MyNum]! } enum MyNum { ONE TWO }`,
			operation: `query Foo($input: Input) { hello(input: $input) }`,
			variables: `{"input":{"bar":"ONE"}}`,
		}
		err := runTest(t, tc)
		require.NotNil(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; Got input type "MyNum", want: "[MyNum]"`, err.Error())
	})

	t.Run("required field argument of custom scalar type not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Baz!): String } scalar Baz`,
			operation: `query Foo($bar: Baz!) { hello(arg: $bar) }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		assert.NotNil(t, err)
		assert.Equal(t, `Variable "$bar" of required type "Baz!" was not provided.`, err.Error())
	})

	t.Run("required field argument of custom scalar type was null", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Baz!): String } scalar Baz`,
			operation: `query Foo($bar: Baz!) { hello(arg: $bar) }`,
			variables: `{"bar":null}`,
		}
		err := runTest(t, tc)
		assert.NotNil(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value null; Expected non-nullable type "Baz!" not to be null.`, err.Error())
	})

	t.Run("required nested field field argument of custom scalar not provided - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Foo!): String } input Foo { bar: Baz! } scalar Baz`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":{}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		assert.NotNil(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value {}; Field "bar" of required type "Baz!" was not provided.`, err.Error())
	})

	t.Run("required nested field field argument of custom scalar not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Foo!): String } input Foo { bar: Baz! } scalar Baz`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":{}}`,
		}
		err := runTest(t, tc)
		assert.NotNil(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Field "bar" of required type "Baz!" was not provided.`, err.Error())
	})

	t.Run("required nested field field argument of custom scalar not provided - with mapping", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Foo!): String } input Foo { bar: Baz! } scalar Baz`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"abc":{}}`,
			mapping:   map[string]string{"bar": "abc"},
		}
		err := runTest(t, tc)
		assert.NotNil(t, err)
		assert.Equal(t, `Variable "$abc" got invalid value; Field "bar" of required type "Baz!" was not provided.`, err.Error())
	})

	t.Run("required nested field field argument of custom scalar was null - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Foo!): String } input Foo { bar: Baz! } scalar Baz`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":{"bar":null}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		assert.NotNil(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value {"bar":null}; Field "bar" of required type "Baz!" was not provided.`, err.Error())
	})

	t.Run("required nested field field argument of custom scalar was null", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Foo!): String } input Foo { bar: Baz! } scalar Baz`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":{"bar":null}}`,
		}
		err := runTest(t, tc)
		assert.NotNil(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Field "bar" of required type "Baz!" was not provided.`, err.Error())
	})

	t.Run("required field argument provided with default value", func(t *testing.T) {
		tc := testCase{
			schema:            `type Query { hello(arg: String!): String }`,
			operation:         `query Foo($bar: String! = "world") { hello(arg: $bar) }`,
			variables:         `{}`,
			withNormalization: true,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required Int field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Int!): String }`,
			operation: `query Foo($bar: Int!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "Int!" was not provided.`, err.Error())
	})

	t.Run("required Float field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Float!): String }`,
			operation: `query Foo($bar: Float!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "Float!" was not provided.`, err.Error())
	})

	t.Run("required Boolean field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: Boolean!): String }`,
			operation: `query Foo($bar: Boolean!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "Boolean!" was not provided.`, err.Error())
	})

	t.Run("required ID field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: ID!): String }`,
			operation: `query Foo($bar: ID!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "ID!" was not provided.`, err.Error())
	})

	t.Run("required ID field argument provided with Int", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: ID!): String }`,
			operation: `query Foo($bar: ID!) { hello(arg: $bar) }`,
			variables: `{"bar":123}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required ID field argument provided with String", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: ID!): String }`,
			operation: `query Foo($bar: ID!) { hello(arg: $bar) }`,
			variables: `{"bar":"hello"}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required Enum field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "Foo!" was not provided.`, err.Error())
	})

	t.Run("required input object field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "Foo!" was not provided.`, err.Error())
	})

	t.Run("required string list field argument not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: [String]!): String }`,
			operation: `query Foo($bar: [String]!) { hello }`,
			variables: `{}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" of required type "[String]!" was not provided.`, err.Error())
	})

	t.Run("wrong Boolean value for input object field - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":true}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value true; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("wrong Boolean value for input object field", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":true}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("wrong Integer value for input object field - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":123}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value 123; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("wrong Integer value for input object field", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":123}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("correct Float value for Int variable (sent as Float with fractional 0)", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: Int!): Int! }`,
			operation: `query Count($count: Int!) { count(arg: $count) }`,
			variables: `{"count":1.0}`,
		}

		require.NoError(t, runTest(t, tc))
	})

	t.Run("wrong Float value for Int variable (sent as Float with fractional !=0)", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: Int!): Int! }`,
			operation: `query Count($count: Int!) { count(arg: $count) }`,
			variables: `{"count":1.1}`,
		}

		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$count" got invalid value; Int cannot represent non-integer value`, err.Error())
	})

	t.Run("correct Float value for Int variable (sent as exponential)", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: Int!): Int! }`,
			operation: `query Count($count: Int!) { count(arg: $count) }`,
			variables: `{"count":1e3}`,
		}

		require.NoError(t, runTest(t, tc))
	})

	t.Run("positive edge value for Int32", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: Int!): Int! }`,
			operation: `query Count($count: Int!) { count(arg: $count) }`,
			variables: `{"count":2147483647}`,
		}

		require.NoError(t, runTest(t, tc))
	})

	t.Run("negative edge value for Int32", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: Int!): Int! }`,
			operation: `query Count($count: Int!) { count(arg: $count) }`,
			variables: `{"count":-2147483648}`,
		}

		require.NoError(t, runTest(t, tc))
	})

	t.Run("wrong Int value for Int variable (overflows int32 positively)", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: Int!): Int! } `,
			operation: `query Count($count: Int!) { count(arg: $count) }`,
			variables: `{"count":2147483648}`,
		}

		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$count" got invalid value; Int cannot represent non 32-bit signed integer value`, err.Error())
	})

	t.Run("wrong Int value for Int variable (overflows int32 negatively)", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: Int!): Int! }`,
			operation: `query Count($count: Int!) { count(arg: $count) }`,
			variables: `{"count":-2147483649}`,
		}

		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$count" got invalid value; Int cannot represent non 32-bit signed integer value`, err.Error())
	})

	t.Run("Int values with AllowInt64Values", func(t *testing.T) {
		int64Options := VariablesValidatorOptions{DisableExposingVariablesContent: true, AllowInt64Values: true}

		for _, tc := range []struct {
			name, variables string
		}{
			{name: "overflows int32 positively", variables: `{"count":2147483648}`},
			{name: "overflows int32 negatively", variables: `{"count":-2147483649}`},
			{name: "min int64", variables: `{"count":-9223372036854775808}`},
			{name: "large int64 in exponential notation", variables: `{"count":9e18}`},
		} {
			t.Run("accepts "+tc.name, func(t *testing.T) {
				require.NoError(t, runTestWithOptions(t, testCase{
					schema:    `type Query{ count(arg: Int!): Int! }`,
					operation: `query Count($count: Int!) { count(arg: $count) }`,
					variables: tc.variables,
				}, int64Options))
			})
		}

		for _, tc := range []struct {
			name, variables, expectedErr string
		}{
			{
				name:        "overflows int64 positively",
				variables:   `{"count":9223372036854775808}`,
				expectedErr: `Variable "$count" got invalid value; Int cannot represent non 64-bit signed integer value`,
			},
			{
				name:        "overflows int64 negatively",
				variables:   `{"count":-1e19}`,
				expectedErr: `Variable "$count" got invalid value; Int cannot represent non 64-bit signed integer value`,
			},
			{
				name:        "non-integer value",
				variables:   `{"count":2147483648.5}`,
				expectedErr: `Variable "$count" got invalid value; Int cannot represent non-integer value`,
			},
		} {
			t.Run("rejects "+tc.name, func(t *testing.T) {
				err := runTestWithOptions(t, testCase{
					schema:    `type Query{ count(arg: Int!): Int! }`,
					operation: `query Count($count: Int!) { count(arg: $count) }`,
					variables: tc.variables,
				}, int64Options)
				require.Error(t, err)
				assert.Equal(t, tc.expectedErr, err.Error())
			})
		}

		t.Run("rejects int64 overflow nested in input object with variable content", func(t *testing.T) {
			err := runTestWithOptions(t, testCase{
				schema:    `type Query{ count(in: Input!): Int! } input Input { count: [Int!]! }`,
				operation: `query Count($in: Input!) { count(in: $in) }`,
				variables: `{"in":{"count":[1,9223372036854775808]}}`,
			}, VariablesValidatorOptions{AllowInt64Values: true})
			require.Error(t, err)
			assert.Equal(t, `Variable "$in" got invalid value 9223372036854775808 at "in.count.[1]"; Int cannot represent non 64-bit signed integer value: 9223372036854775808`, err.Error())
		})
	})

	t.Run("wrong Int value passed as list", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(arg: [Int!]!): Int! }`,
			operation: `query Count($count: [Int!]!) { count(arg: $count) }`,
			variables: `{"count":[1.5]}`,
		}

		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$count" got invalid value at "count.[0]"; Int cannot represent non-integer value`, err.Error())
	})

	t.Run("wrong Int value passed as object", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query{ count(in: Input!): Int! } input Input { count: Int! }`,
			operation: `query Count($in: Input!) { count(in: $in) }`,
			variables: `{"in":{"count":1.2}}`,
		}

		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$in" got invalid value at "in.count"; Int cannot represent non-integer value`, err.Error())
	})

	t.Run("required field on present input object not provided - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":{}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value {}; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required field on present input object not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":{}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required field on present input object provided with correct type", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":{"bar":"hello"}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required field on present input object provided with wrong type - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":123}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value 123 at "input.bar"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required field on present input object provided with wrong type", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":123}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required field on present input object not provided - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {}; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required field on present input object not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required string field on input object provided with null - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":null}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"bar":null}; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required string field on input object provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":null}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required string field on input object provided with Int - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":123}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value 123 at "input.bar"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required string field on input object provided with Int", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":123}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required string field on input object provided with Float - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":123.456}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value 123.456 at "input.bar"; String cannot represent a non string value: 123.456`, err.Error())
	})

	t.Run("required string field on input object provided with Float", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":123.456}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required string field on input object provided with Boolean - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":true}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value true at "input.bar"; String cannot represent a non string value: true`, err.Error())
	})

	t.Run("required string field on input object provided with Boolean", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"bar":true}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required string field on nested input object not provided - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{}}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"foo":{}}; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required string field on nested input object not provided", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{}}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required string field on nested input object provided with null - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":null}}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"foo":{"bar":null}}; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required string field on nested input object provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":null}}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "bar" of required type "String!" was not provided.`, err.Error())
	})

	t.Run("required string field on nested input object provided with Int - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":123}}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value 123 at "input.foo.bar"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required string field on nested input object provided with Int", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":123}}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.foo.bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required string field on nested input object array provided with Int - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: [Foo!]! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":[{"bar":123}]}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value 123 at "input.foo.[0].bar"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required string field on nested input object array provided with Int", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: [Foo!]! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":[{"bar":123}]}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.foo.[0].bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required string field on nested input object array index 1 provided with Int - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: [Foo!]! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":[{"bar":"hello"},{"bar":123}]}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value 123 at "input.foo.[1].bar"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required string field on nested input object array index 1 provided with Int", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: [Foo!]! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":[{"bar":"hello"},{"bar":123}]}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.foo.[1].bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("non existing field on nested input object - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":"hello","baz":"world"}}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"foo":{"bar":"hello","baz":"world"}} at "input.foo"; Field "baz" is not defined by type "Foo".`, err.Error())
	})

	t.Run("non existing field on nested input object", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":"hello","baz":"world"}}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.foo"; Field "baz" is not defined by type "Foo".`, err.Error())
	})

	t.Run("required enum argument provided with correct value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":"BAR"}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required enum argument provided with wrong value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":"BAZ"}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value "BAZ"; Value "BAZ" does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("required enum argument provided with wrong value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":"BAZ"}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Value does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("required enum argument provided with Int value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":123}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value 123; Enum "Foo" cannot represent non-string value: 123.`, err.Error())
	})

	t.Run("required enum argument provided with Int value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":123}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Enum "Foo" cannot represent non-string value.`, err.Error())
	})

	t.Run("required enum argument provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":null}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value null; Expected non-nullable type "Foo!" not to be null.`, err.Error())
	})

	t.Run("required nested enum argument provided with null - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":null}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"foo":null}; Field "foo" of required type "Foo!" was not provided.`, err.Error())
	})

	t.Run("required nested enum argument provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":null}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "foo" of required type "Foo!" was not provided.`, err.Error())
	})

	t.Run("required nested enum argument provided with correct value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":"BAR"}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required nested enum argument provided with wrong value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":"BAZ"}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"foo":"BAZ"} at "input.foo"; Value "BAZ" does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("required nested enum argument provided with wrong value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":"BAZ"}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.foo"; Value does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("optional enum argument provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($bar: Foo) { hello(arg: $bar) }`,
			variables: `{"bar":null}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("optional nested enum argument provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo } type Query { hello(arg: Bar): String }`,
			operation: `query Foo($input: Bar) { hello(arg: $input) }`,
			variables: `{"input":{"foo":null}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("optional nested enum argument provided with incorrect value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo } type Query { hello(arg: Bar): String }`,
			operation: `query Foo($input: Bar) { hello(arg: $input) }`,
			variables: `{"input":{"foo":"BAZ"}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"foo":"BAZ"} at "input.foo"; Value "BAZ" does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("optional nested enum argument provided with incorrect value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } input Bar { foo: Foo } type Query { hello(arg: Bar): String }`,
			operation: `query Foo($input: Bar) { hello(arg: $input) }`,
			variables: `{"input":{"foo":"BAZ"}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.foo"; Value does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("optional enum argument provided with correct value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($bar: Foo) { hello(arg: $bar) }`,
			variables: `{"bar":"BAR"}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("optional enum argument provided with wrong value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($bar: Foo) { hello(arg: $bar) }`,
			variables: `{"bar":"BAZ"}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value "BAZ"; Value "BAZ" does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("optional enum argument provided with wrong value", func(t *testing.T) {
		tc := testCase{
			schema:    `enum Foo { BAR } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($bar: Foo) { hello(arg: $bar) }`,
			variables: `{"bar":"BAZ"}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Value does not exist in "Foo" enum.`, err.Error())
	})

	t.Run("required string list field argument provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: [String]!): String }`,
			operation: `query Foo($bar: [String]!) { hello(arg: $bar) }`,
			variables: `{"bar":null}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value null; Expected non-nullable type "[String]!" not to be null.`, err.Error())
	})

	t.Run("required string list field argument provided with non list Int value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:            `type Query { hello(arg: [String]!): String }`,
			operation:         `query Foo($bar: [String]!) { hello(arg: $bar) }`,
			variables:         `{"bar":123}`,
			withNormalization: true,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value 123 at "bar.[0]"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required string list field argument provided with non list Int value", func(t *testing.T) {
		tc := testCase{
			schema:            `type Query { hello(arg: [String]!): String }`,
			operation:         `query Foo($bar: [String]!) { hello(arg: $bar) }`,
			variables:         `{"bar":123}`,
			withNormalization: true,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value at "bar.[0]"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required string argument on input object list provided with correct value", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: [Foo!]!): String }`,
			operation: `query Foo($bar: [Foo!]!) { hello(arg: $bar) }`,
			variables: `{"bar":[{"bar":"hello"}]}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("required string argument on input object list provided with wrong value", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: [Foo!]!): String }`,
			operation: `query Foo($bar: [Foo!]!) { hello(arg: $bar) }`,
			variables: `{"bar":[{"bar":123}]}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value at "bar.[0].bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("required string argument on input object list provided with wrong value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: [Foo!]!): String }`,
			operation: `query Foo($bar: [Foo!]!) { hello(arg: $bar) }`,
			variables: `{"bar":[{"bar":123}]}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value 123 at "bar.[0].bar"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required string argument provided with string list", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(arg: String!): String }`,
			operation: `query Foo($bar: String!) { hello(arg: $bar) }`,
			variables: `{"bar":["hello"]}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; String cannot represent a non string value`, err.Error())
	})

	t.Run("required input object list field argument provided with non list Int value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: [Foo!]!): String }`,
			operation: `query Foo($bar: [Foo!]!) { hello(arg: $bar) }`,
			variables: `{"bar":123}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value 123; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("required input object list field argument provided with non list Int value", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: [Foo!]!): String }`,
			operation: `query Foo($bar: [Foo!]!) { hello(arg: $bar) }`,
			variables: `{"bar":123}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("required input object field argument provided with list input object value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":[{"bar":"hello"}]}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value [{"bar":"hello"}]; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("required input object field argument provided with list input object value", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($bar: Foo!) { hello(arg: $bar) }`,
			variables: `{"bar":[{"bar":"hello"}]}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value; Expected type "Foo" to be an object.`, err.Error())
	})

	t.Run("required enum list argument provided with non list Int value - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:            `enum Foo { BAR } type Query { hello(arg: [Foo]!): String }`,
			operation:         `query Foo($bar: [Foo]!) { hello(arg: $bar) }`,
			variables:         `{"bar":123}`,
			withNormalization: true,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value 123 at "bar.[0]"; Enum "Foo" cannot represent non-string value: 123.`, err.Error())
	})

	t.Run("required enum list argument provided with non list Int value", func(t *testing.T) {
		tc := testCase{
			schema:            `enum Foo { BAR } type Query { hello(arg: [Foo]!): String }`,
			operation:         `query Foo($bar: [Foo]!) { hello(arg: $bar) }`,
			variables:         `{"bar":123}`,
			withNormalization: true,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value at "bar.[0]"; Enum "Foo" cannot represent non-string value.`, err.Error())
	})

	t.Run("required string list field argument provided with Int - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:            `type Query { hello(arg: [String]!): String }`,
			operation:         `query Foo($bar: [String]!) { hello(arg: $bar) }`,
			variables:         `{"bar":123}`,
			withNormalization: true,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value 123 at "bar.[0]"; String cannot represent a non string value: 123`, err.Error())
	})

	t.Run("required string list field argument provided with Int", func(t *testing.T) {
		tc := testCase{
			schema:            `type Query { hello(arg: [String]!): String }`,
			operation:         `query Foo($bar: [String]!) { hello(arg: $bar) }`,
			variables:         `{"bar":123}`,
			withNormalization: true,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$bar" got invalid value at "bar.[0]"; String cannot represent a non string value`, err.Error())
	})

	t.Run("optional nested list argument provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bars : [String] bat: Int! } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bars":null,"bat":1}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("optional nested list argument provided with empty list", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bars : [String] bat: Int! } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bars":[],"bat":1}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("optional nested list argument provided with empty list and missing Int - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bars : [String] bat: Int! } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bars":[]}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value {"bars":[]}; Field "bat" of required type "Int!" was not provided.`, err.Error())
	})

	t.Run("optional nested list argument provided with empty list and missing Int", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bars : [String] bat: Int! } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bars":[]}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value; Field "bat" of required type "Int!" was not provided.`, err.Error())
	})

	t.Run("optional nested field is null followed by required nested field of wrong type - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo bat: Int! } type Query { hello(arg: Bar): String }`,
			operation: `query Foo($input: Bar) { hello(arg: $input) }`,
			variables: `{"input":{"foo":null,"bat":"hello"}}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value "hello" at "input.bat"; Int cannot represent non-integer value: "hello"`, err.Error())
	})

	t.Run("optional nested field is null followed by required nested field of wrong type", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo bat: Int! } type Query { hello(arg: Bar): String }`,
			operation: `query Foo($input: Bar) { hello(arg: $input) }`,
			variables: `{"input":{"foo":null,"bat":"hello"}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bat"; Int cannot represent non-integer value`, err.Error())
	})

	t.Run("input field is a double nested list", func(t *testing.T) {
		tc := testCase{
			schema:    `input Filter { option: String! } input FilterWrapper { filters: [[Filter!]!] } type Query { hello(filter: FilterWrapper): String }`,
			operation: `query Foo($input: FilterWrapper) { hello(filter: $input) }`,
			variables: `{"input":{"filters":[[{"option": "a"}]]}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("variable of double nested list type", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: [[String]]): String }`,
			operation: `query Foo($input: [[String]]) { hello(filter: $input) }`,
			variables: `{"input":[["value"]]}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("triple nested value into variable of double nested list type - with variable content", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: [[String]]): String }`,
			operation: `query Foo($input: [[String]]) { hello(filter: $input) }`,
			variables: `{"input":[[["value"]]]}`,
		}
		err := runTestWithVariablesContentEnabled(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value ["value"] at "input.[0].[0]"; String cannot represent a non string value: ["value"]`, err.Error())
	})

	t.Run("triple nested value into variable of double nested list type", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: [[String]]): String }`,
			operation: `query Foo($input: [[String]]) { hello(filter: $input) }`,
			variables: `{"input":[[["value"]]]}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.[0].[0]"; String cannot represent a non string value`, err.Error())
	})

	t.Run("null into non required list value", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: [String]): String }`,
			operation: `query Foo($input: [String]) { hello(filter: $input) }`,
			variables: `{"input":[null]}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("value and null into non required list value", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: [String]): String }`,
			operation: `query Foo($input: [String]) { hello(filter: $input) }`,
			variables: `{"input":["ok", null]}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("null into non required value", func(t *testing.T) {
		tc := testCase{
			schema:    `type Query { hello(filter: String): String }`,
			operation: `query Foo($input: String) { hello(filter: $input) }`,
			variables: `{"input":null}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("optional Int input object field provided with 1", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: Int } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":1}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("optional Float input object field provided with 1.1", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: Float } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":1.1}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("optional Float input object field provided with true", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: Float } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":true}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; Float cannot represent non numeric value`, err.Error())
	})
	t.Run("optional Boolean input object field provided with true", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: Boolean } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":true}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("optional Boolean input object field provided with false", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: Boolean } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":false}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("optional Boolean input object field provided with 1", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: Boolean } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":1}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; Boolean cannot represent a non boolean value`, err.Error())
	})
	t.Run("optional ID input object field provided with 1", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: ID } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":1}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("optional ID input object field provided with string 123", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: ID } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":"123"}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("optional ID input object field provided with string hello", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: ID } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":"hello"}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("optional ID input object field provided with true", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: ID } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":true}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.bar"; ID cannot represent a non-string and non-integer value`, err.Error())
	})
	t.Run("optional ID input object field provided with null", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: ID } type Query { hello(arg: Foo): String }`,
			operation: `query Foo($input: Foo) { hello(arg: $input) }`,
			variables: `{"input":{"bar":null}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})
	t.Run("nested input object on nested input object provided with incorrect value 1", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: String! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":1}}}`,
		}
		err := runTest(t, tc)
		require.Error(t, err)
		assert.Equal(t, `Variable "$input" got invalid value at "input.foo.bar"; String cannot represent a non string value`, err.Error())
	})

	t.Run("nested input object provided with null for Upload", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { file: Upload! } type Query { hello(arg: Foo!): String }`,
			operation: `query Foo($input: Foo!) { hello(arg: $input) }`,
			variables: `{"input":{"file":null}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("nested input object on nested input object provided with null for Upload", func(t *testing.T) {
		tc := testCase{
			schema:    `input Foo { bar: Upload! } input Bar { foo: Foo! } type Query { hello(arg: Bar!): String }`,
			operation: `query Foo($input: Bar!) { hello(arg: $input) }`,
			variables: `{"input":{"foo":{"bar":null}}}`,
		}
		err := runTest(t, tc)
		require.NoError(t, err)
	})

	t.Run("oneOf input objects", func(t *testing.T) {
		catDogSchema := `
			input PetInput @oneOf {
				cat: String, dog: String
			}
			type Query {
				pet(input: PetInput!): String
			}`
		t.Run("valid cases", func(t *testing.T) {
			t.Run("exactly one field provided", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"cat": "Fluffy"}}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})
			t.Run("exactly one field provided - different field", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"dog": "Rex"}}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})
			t.Run("exactly one field provided - via nested var", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($s: String) { pet(input: {cat: $s} ) }`,
					variables: `{"s": "Rex"}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})
			t.Run("exactly one field with complex type", func(t *testing.T) {
				tc := testCase{
					schema:    `input CatInput { name: String! } input PetInput @oneOf { cat: CatInput, dog: String } type Query { pet(input: PetInput!): String }`,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"cat": {"name": "Fluffy"}}}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})
		})

		t.Run("invalid cases", func(t *testing.T) {
			t.Run("no fields provided", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {}}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `OneOf input object "PetInput" must have exactly one field provided, but 0 fields were provided`)
			})
			t.Run("multiple fields provided", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"cat": "Fluffy", "dog": "Rex"}}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `OneOf input object "PetInput" must have exactly one field provided, but 2 fields were provided`)
			})
			t.Run("multiple fields with one null", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"cat": "Fluffy", "dog": null}}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value; OneOf input object "PetInput" must have exactly one field provided, but 2 fields were provided`)
			})
			t.Run("one field provided but null", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"dog": null}}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value; OneOf input object "PetInput" field "dog" value must be non-null`)
			})

			t.Run("all fields null", func(t *testing.T) {
				tc := testCase{
					schema:    catDogSchema,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"cat": null, "dog": null}}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value; OneOf input object "PetInput" must have exactly one field provided, but 2 fields were provided`)
			})
		})

		t.Run("nested oneOf input objects", func(t *testing.T) {
			t.Run("valid nested oneOf", func(t *testing.T) {
				tc := testCase{
					schema: `
						input PetInput @oneOf { cat: String, dog: String }
						input SearchInput @oneOf { byName: String, byPet: PetInput }
						type Query { search(input: SearchInput!): String }
					`,
					operation: `query($input: SearchInput!) { search(input: $input) }`,
					variables: `{"input": {"byPet": {"cat": "Fluffy"}}}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})

			t.Run("invalid nested oneOf - inner violation", func(t *testing.T) {
				tc := testCase{
					schema: `
						input PetInput @oneOf { cat: String, dog: String }
						input SearchInput @oneOf { byName: String, byPet: PetInput }
						type Query { search(input: SearchInput!): String }
					`,
					operation: `query($input: SearchInput!) { search(input: $input) }`,
					variables: `{"input": {"byPet": {"cat": "Fluffy", "dog": "Rex"}}}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value at "input.byPet"; OneOf input object "PetInput" must have exactly one field provided, but 2 fields were provided`)
			})

			t.Run("invalid nested oneOf - outer violation", func(t *testing.T) {
				tc := testCase{
					schema: `
						input PetInput @oneOf { cat: String, dog: String }
						input SearchInput @oneOf { byName: String, byPet: PetInput }
						type Query { search(input: SearchInput!): String }
					`,
					operation: `query($input: SearchInput!) { search(input: $input) }`,
					variables: `{"input": {"byName": "Fluffy", "byPet": {"cat": "Fluffy"}}}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value; OneOf input object "SearchInput" must have exactly one field provided, but 2 fields were provided`)
			})
		})

		t.Run("oneOf with lists", func(t *testing.T) {
			t.Run("valid list of oneOf", func(t *testing.T) {
				tc := testCase{
					schema: `
						input PetInput @oneOf { cat: String, dog: String }
						type Query { pets(input: [PetInput!]!): String }`,
					operation: `query($input: [PetInput!]!) { pets(input: $input) }`,
					variables: `{"input": [{"cat": "Fluffy"}, {"dog": "Rex"}]}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})
			t.Run("invalid list of oneOf - one element violates", func(t *testing.T) {
				tc := testCase{
					schema: `
						input PetInput @oneOf { cat: String, dog: String }
						type Query { pets(input: [PetInput!]!): String }`,
					operation: `query($input: [PetInput!]!) { pets(input: $input) }`,
					variables: `{"input": [{"cat": "Fluffy"}, {"cat": "Whiskers", "dog": "Rex"}]}`,
				}
				err := runTest(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value at "input.[1]"; OneOf input object "PetInput" must have exactly one field provided, but 2 fields were provided`)
			})
			t.Run("oneOf field is list", func(t *testing.T) {
				tc := testCase{
					schema: `
						input SearchInput @oneOf { names: [String!], ids: [ID!] }
						type Query { search(input: SearchInput!): String }`,
					operation: `query($input: SearchInput!) { search(input: $input) }`,
					variables: `{"input": {"names": ["Fluffy", "Rex"]}}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})
			t.Run("oneOf field is an empty list", func(t *testing.T) {
				tc := testCase{
					schema: `
						input SearchInput @oneOf { names: [String!], ids: [ID!] }
						type Query { search(input: SearchInput!): String }`,
					operation: `query($input: SearchInput!) { search(input: $input) }`,
					variables: `{"input": {"names": []}}`,
				}
				err := runTest(t, tc)
				require.NoError(t, err)
			})
		})

		t.Run("oneOf with variables content enabled", func(t *testing.T) {
			t.Run("multiple fields error with content", func(t *testing.T) {
				tc := testCase{
					schema:    `input PetInput @oneOf { cat: String, dog: String } type Query { pet(input: PetInput!): String }`,
					operation: `query($input: PetInput!) { pet(input: $input) }`,
					variables: `{"input": {"cat": "Fluffy", "dog": "Rex"}}`,
				}
				err := runTestWithVariablesContentEnabled(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value {"cat":"Fluffy","dog":"Rex"}; OneOf input object "PetInput" must have exactly one field provided, but 2 fields were provided`)
			})
			t.Run("nested oneOf error shows the value", func(t *testing.T) {
				tc := testCase{
					schema: `
                input PetInput @oneOf { cat: String, dog: String }
                input SearchInput { pets: [PetInput!] }
                type Query { search(input: SearchInput!): String }
            `,
					operation: `query($input: SearchInput!) { search(input: $input) }`,
					variables: `{"input": {"pets": [{"cat": "Fluffy"}, {"cat": null}]}}`,
				}
				err := runTestWithVariablesContentEnabled(t, tc)
				require.Error(t, err)
				assert.Contains(t, err.Error(), `Variable "$input" got invalid value {"cat":null} at "input.pets.[1]"; OneOf input object "PetInput" field "cat" value must be non-null`)
			})
		})
	})
}

type testCase struct {
	schema, operation, variables string
	withNormalization            bool
	mapping                      map[string]string
}

func runTest(t *testing.T, tc testCase) error {
	return runTestWithOptions(t, tc, VariablesValidatorOptions{DisableExposingVariablesContent: true})
}

func runTestWithVariablesContentEnabled(t *testing.T, tc testCase) error {
	return runTestWithOptions(t, tc, VariablesValidatorOptions{DisableExposingVariablesContent: false})
}

func runTestWithOptions(t *testing.T, tc testCase, options VariablesValidatorOptions) error {
	t.Helper()
	def := unsafeparser.ParseGraphqlDocumentString(tc.schema)
	op := unsafeparser.ParseGraphqlDocumentString(tc.operation)
	op.Input.Variables = []byte(tc.variables)
	err := asttransform.MergeDefinitionWithBaseSchema(&def)
	if err != nil {
		t.Fatal(err)
	}
	if tc.withNormalization {
		report := &operationreport.Report{}
		norm := astnormalization.NewNormalizer(true, true)
		norm.NormalizeOperation(&op, &def, report)
		if report.HasErrors() {
			t.Fatal(report.Error())
		}
	}
	validator := NewVariablesValidator(options)

	return validator.ValidateWithRemap(&op, &def, op.Input.Variables, tc.mapping)
}

var inputSchema = `
	type Query {
		satisfied(input: SelfSatisfiedInput!): Boolean
		unsatisfied(input: SelfUnsatisfiedInput!): Boolean
	}

	input NestedSelfSatisfiedInput {
		a: String
		b: Int! = 1
	}

	input SelfSatisfiedInput {
		nested: NestedSelfSatisfiedInput
		value: String
	}

	input SelfUnsatisfiedInput {
		nested: NestedSelfSatisfiedInput!
		secondNested: NestedSelfSatisfiedInput!
		value: String
	}
`

func TestValidateNormalizedWithRemap(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentString(`
		type Query { team(id: ID!, filter: Filter): String }
		input Filter { sizes: [Int!]! }
	`)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(`
		query Team($a: ID!, $b: Filter!) { team(id: $a, filter: $b) }
	`)
	var report operationreport.Report
	require.Equal(t, astvalidation.Valid, astvalidation.DefaultOperationValidator().Validate(&op, &def, &report), report.Error())

	remap := map[string]string{"a": "id", "b": "filter"}
	validator := NewVariablesValidator(VariablesValidatorOptions{})
	walk := NewVariablesValidator(VariablesValidatorOptions{})
	require.EqualError(t, validator.ValidateNormalizedWithRemap(&op, &def, []byte(`{}x`), remap), `unexpected tail: "x"`)
	for _, tc := range []struct {
		variables string
		message   string
	}{
		{`{}`, `Variable "$filter" of required type "Filter!" was not provided.`},
		{`{"id":null,"filter":{"sizes":[]}}`, `Variable "$id" got invalid value null; Expected non-nullable type "ID!" not to be null.`},
		{`{"id":1,"filter":{"sizes":[1,false]}}`, `Variable "$filter" got invalid value false at "filter.sizes.[1]"; Int cannot represent non-integer value: false`},
		{`{"id":"x","filter":{"sizes":[2]}}`, ""},
	} {
		variables := []byte(tc.variables)
		got := validator.ValidateNormalizedWithRemap(&op, &def, variables, remap)
		if tc.message == "" {
			require.NoError(t, got)
		} else {
			require.Equal(t, &InvalidVariableError{Message: tc.message}, got)
		}
		require.Equal(t, walk.ValidateWithRemap(&op, &def, variables, remap), got)
	}
	require.Nil(t, validator.walker.Report)
	require.NoError(t, validator.Validate(&op, &def, []byte(`{"a":1,"b":{"sizes":[]}}`)))
}

func normalizeAndMapVariables(t testing.TB, op, def *ast.Document, name string) map[string]string {
	t.Helper()
	var report operationreport.Report
	astnormalization.NormalizeNamedOperation(op, def, []byte(name), &report)
	require.False(t, report.HasErrors(), report.Error())
	require.Equal(t, astvalidation.Valid, astvalidation.DefaultOperationValidator().Validate(op, def, &report), report.Error())
	remap := astnormalization.NewVariablesMapper().NormalizeOperation(op, def, &report)
	require.False(t, report.HasErrors(), report.Error())
	return remap
}

func TestValidateNormalizedWithRemapInPlace(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { team(id: ID!): Team }
		type Team { id: ID! members(first: Int!): [String!]! }
	`)
	op := unsafeparser.ParseGraphqlDocumentString(`
		query Other($other: ID!) { team(id: $other) { ...Identity } }
		fragment Identity on Team { id }
		query Team($id: ID!, $first: Int!) { team(id: $id) { ...Details } }
		fragment Details on Team { ...Identity members(first: $first) }
	`)
	remap := normalizeAndMapVariables(t, &op, &def, "Team")
	require.Equal(t, map[string]string{"a": "id", "b": "first"}, remap)
	require.Len(t, op.RootNodes, 4)
	require.Equal(t, ast.NodeKindUnknown, op.RootNodes[0].Kind)
	require.Equal(t, ast.NodeKindUnknown, op.RootNodes[1].Kind)
	require.Equal(t, ast.Node{Kind: ast.NodeKindOperationDefinition, Ref: 1}, op.RootNodes[2])
	require.Equal(t, ast.NodeKindUnknown, op.RootNodes[3].Kind)

	validator := NewVariablesValidator(VariablesValidatorOptions{})
	require.NoError(t, validator.ValidateNormalizedWithRemap(&op, &def, []byte(`{"id":"42","first":10}`), remap))
	err := validator.ValidateNormalizedWithRemap(&op, &def, []byte(`{"id":"42"}`), remap)
	require.Equal(t, &InvalidVariableError{Message: `Variable "$first" of required type "Int!" was not provided.`}, err)
	require.Nil(t, validator.walker.Report)
}

func TestValidateNormalizedWithRemapNoVariables(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentString(`type Query { version: String }`)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(`query Version($a: ID!) { version }`)
	// A disabled variable list can still have references in the document.
	op.OperationDefinitions[0].HasVariableDefinitions = false
	validator := NewVariablesValidator(VariablesValidatorOptions{})
	malformed := []byte(`{}x`)
	require.EqualError(t, validator.ValidateNormalizedWithRemap(&op, &def, malformed, nil), `unexpected tail: "x"`)
	require.NoError(t, validator.ValidateNormalizedWithRemap(&op, &def, []byte("{}"), nil))
	require.Nil(t, validator.walker.Report)
	require.EqualError(t, validator.ValidateWithRemap(&op, &def, malformed, nil), `unexpected tail: "x"`)
	require.Nil(t, validator.walker.Report)
}

func TestValidateNormalizedWithRemapFallback(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentString(`type Query { team(id: ID!): String }`)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(`
		query One($a: ID!) { team(id: $a) }
		query Two($b: ID!) { team(id: $b) }
	`)
	validator := NewVariablesValidator(VariablesValidatorOptions{})
	remap := map[string]string{"a": "first", "b": "second"}
	err := validator.ValidateNormalizedWithRemap(&op, &def, []byte(`{"first":1}`), remap)
	require.Equal(t, &InvalidVariableError{Message: `Variable "$second" of required type "ID!" was not provided.`}, err)
	require.NotNil(t, validator.walker.Report)
	require.NoError(t, validator.ValidateNormalizedWithRemap(&op, &def, []byte(`{"first":1,"second":2}`), remap))

	empty := []byte("{}")
	mixed := unsafeparser.ParseGraphqlDocumentString(`query Team($a: ID!) { team(id: $a) } fragment Details on Missing { id }`)
	fragment := unsafeparser.ParseGraphqlDocumentString(`fragment Details on Missing { id }`)
	walk := NewVariablesValidator(VariablesValidatorOptions{})
	want := walk.ValidateWithRemap(&fragment, &def, empty, nil)
	require.Error(t, want)
	require.Equal(t, want, validator.ValidateNormalizedWithRemap(&fragment, &def, empty, nil))
	require.Equal(t, want, validator.ValidateNormalizedWithRemap(&mixed, &def, empty, remap))

	require.Equal(t, &operationreport.Report{InternalErrors: []error{astvisitor.ErrDocumentMustNotBeNil}},
		validator.ValidateNormalizedWithRemap(nil, &def, empty, nil))
	op.RootNodes[0].Kind = ast.NodeKindUnknown
	require.Equal(t, &operationreport.Report{InternalErrors: []error{astvisitor.ErrDefinitionMustNotBeNil}},
		validator.ValidateNormalizedWithRemap(&op, nil, empty, nil))
	op.RootNodes[1].Kind = ast.NodeKindUnknown
	validator = NewVariablesValidator(VariablesValidatorOptions{})
	require.NoError(t, validator.ValidateNormalizedWithRemap(&op, &def, empty, nil))
	require.NotNil(t, validator.walker.Report)
	require.NoError(t, validator.ValidateNormalizedWithRemap(&ast.Document{}, &def, empty, nil))
}

func TestValidateWithRemapWalksUnvalidatedSelections(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentString(`type Query { version: String }`)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(`query { ... on Missing { version } }`)
	validator := NewVariablesValidator(VariablesValidatorOptions{})
	err := validator.ValidateWithRemap(&op, &def, []byte("{}"), nil)
	var report *operationreport.Report
	require.ErrorAs(t, err, &report)
	require.Len(t, report.ExternalErrors, 1)
	require.Equal(t, operationreport.ErrTypeUndefined([]byte("Missing")).Message, report.ExternalErrors[0].Message)
	require.Equal(t, err, validator.Validate(&op, &def, []byte("{}")))
}

func BenchmarkValidateNormalizedWithRemap(b *testing.B) {
	b.Run("Small", func(b *testing.B) {
		def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
			type Query { team(id: ID!): Team }
			type Team { id: ID! name: String members(first: Int!): [Member!]! }
			type Member { id: ID! name: String email: String }
		`)
		op := unsafeparser.ParseGraphqlDocumentString(`
			query Team($id: ID!, $first: Int!) {
				team(id: $id) { id name members(first: $first) { id name email } }
			}
		`)
		remap := normalizeAndMapVariables(b, &op, &def, "Team")
		benchmarkVariableValidation(b, &op, &def, []byte(`{"id":"42","first":10}`), remap)
	})

	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { store(id: ID!): Store }
		type Store { id: ID! name: String slug: String products(first: Int!, filter: Filter!): Feed }
		input Filter { brands: [ID!]! price: PriceRange! inStock: Boolean }
		input PriceRange { min: Int! max: Int! }
		type Feed {
			featured: [Product!]! newArrivals: [Product!]! popular: [Product!]!
			deals: [Product!]! recommended: [Product!]!
		}
		type Product {
			id: ID! sku: String name(locale: String!): String description: String inStock: Boolean rating: Float
			brand: Brand price(currency: String!): Price image: Image seller: Seller
		}
		type Brand { id: ID! name: String }
		type Price { amount: Int currency: String discounted: Boolean original: Int }
		type Image { url: String alt: String width: Int height: Int }
		type Seller { id: ID! name: String rating: Float logo: Image }
	`)
	op := unsafeparser.ParseGraphqlDocumentString(`
		query StoreName($id: ID!) { store(id: $id) { name } }
		query Catalog($store: ID!, $first: Int!, $filter: Filter!, $locale: String!, $currency: String!) {
			store(id: $store) {
				id name slug
				products(first: $first, filter: $filter) {
					featured { ...ProductCard }
					newArrivals { ...ProductCard }
					popular { ...ProductCard }
					deals { ...ProductCard }
					recommended { ...ProductCard }
				}
			}
		}
		fragment ProductCard on Product {
			id sku name(locale: $locale) description inStock rating
			brand { id name }
			price(currency: $currency) { amount currency discounted original }
			image { ...ImageFields }
			seller { id name rating logo { ...ImageFields } }
		}
		fragment ImageFields on Image { url alt width height }
	`)
	variables := []byte(`{
		"store":"42","first":20,"locale":"en","currency":"USD",
		"filter":{"brands":["12","34"],"price":{"min":10,"max":100},"inStock":true}
	}`)
	remap := normalizeAndMapVariables(b, &op, &def, "Catalog")
	require.Len(b, remap, 5)
	require.Len(b, op.RootNodes, 4)
	printed, err := astprinter.PrintString(&op)
	require.NoError(b, err)
	reparsed := unsafeparser.ParseGraphqlDocumentString(printed)
	require.Len(b, reparsed.RootNodes, 1)
	require.Len(b, reparsed.Selections, 150)
	var report operationreport.Report
	require.Equal(b, astvalidation.Valid, astvalidation.DefaultOperationValidator().Validate(&reparsed, &def, &report), report.Error())

	b.Run("Catalog/Reparsed", func(b *testing.B) {
		benchmarkVariableValidation(b, &reparsed, &def, variables, remap)
	})
	b.Run("Catalog/InPlace", func(b *testing.B) {
		benchmarkVariableValidation(b, &op, &def, variables, remap)
	})
}

func benchmarkVariableValidation(b *testing.B, op, def *ast.Document, variables []byte, remap map[string]string) {
	warm := func(b *testing.B) *VariablesValidator {
		validator := NewVariablesValidator(VariablesValidatorOptions{})
		require.NoError(b, validator.ValidateNormalizedWithRemap(op, def, variables, remap))
		return validator
	}

	b.Run("Serial", func(b *testing.B) {
		validator := warm(b)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := validator.ValidateNormalizedWithRemap(op, def, variables, remap); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Parallel", func(b *testing.B) {
		validators := make([]*VariablesValidator, runtime.GOMAXPROCS(0))
		for i := range validators {
			validators[i] = warm(b)
		}
		var next atomic.Uint32
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			validator := validators[next.Add(1)-1]
			for pb.Next() {
				if err := validator.ValidateNormalizedWithRemap(op, def, variables, remap); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}
