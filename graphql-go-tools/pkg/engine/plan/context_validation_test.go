package plan

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

// contextValidationSchema is the subgraph schema used by all context validation tests.
// User and Team set the context, Transaction.amount reads it.
const contextValidationSchema = `
	# This schema has no @key, @context or @fromContext directives on purpose.
	# The engine reads them from the federation metadata, not from the schema,
	# so the tests add them there. The comments below show what they add.

	scalar ID
	scalar String
	scalar Int

	enum Currency {
		EUR
		USD
	}

	input Options {
		isoCode: String
	}

	interface Account {
		isoCode: String!
	}

	# Tests add: @context(name: "userContext")
	type User implements Account {
		isoCode: String!
		nickname: String
		age: Int!
		currency: Currency!
		tags: [String!]!
		address: Address!
		optionalAddress: Address
		addresses: [Address!]!
		localizedIsoCode(locale: String!): String!
		localizedAddress(locale: String!): Address!
		isoCodeWithDefaults(locale: String! = "en", upper: String): String!
	}

	# Some tests add: @context(name: "userContext")
	type Team {
		isoCode: String!
	}

	type Address {
		isoCode: String!
	}

	# Tests add: @key(fields: "id")
	type Transaction {
		id: ID!
		# Tests add @fromContext to one of these arguments,
		# for example: isoCode: String @fromContext(field: "$userContext { isoCode }")
		amount(
			isoCode: String
			requiredIsoCode: String!
			currency: Currency
			isoCodes: [String]
			options: Options
		): Int!
	}

	# Tests add: @key(fields: "id", resolvable: false)
	type Refund {
		id: ID!
		amount(isoCode: String): Int!
	}

	# Has no key, so its fields can't have context arguments.
	type Wallet {
		amount(isoCode: String): Int!
	}
`

// validateContext creates a data source named "transactions" with the given context
// configuration and returns the error of its creation.
// Transaction has a resolvable key, Refund an unresolvable one and Wallet has none.
func validateContext(t *testing.T, providers []ContextProvider, arguments []ContextArgument) error {
	t.Helper()

	schema, report := astparser.ParseGraphqlDocumentString(contextValidationSchema)
	require.False(t, report.HasErrors(), report.Error())

	metadata := &DataSourceMetadata{
		FederationMetaData: FederationMetaData{
			Keys: FederationFieldConfigurations{
				{TypeName: "Transaction", SelectionSet: "id"},
				{TypeName: "Refund", SelectionSet: "id", DisableEntityResolver: true},
			},
			ContextProviders: providers,
			ContextArguments: arguments,
		},
	}

	factory := &FakeFactory[any]{upstreamSchema: &schema}
	_, err := NewDataSourceConfigurationWithName[any]("1", "transactions", factory, metadata, nil)
	return err
}

// userProvider sets "userContext" on User.
func userProvider() ContextProvider {
	return ContextProvider{
		ContextName: "userContext",
		Provider:    ConcreteContextProvider{TypeName: "User"},
	}
}

// teamProvider sets "userContext" on Team.
func teamProvider() ContextProvider {
	return ContextProvider{
		ContextName: "userContext",
		Provider:    ConcreteContextProvider{TypeName: "Team"},
	}
}

// amountArgument fills an argument of Transaction.amount from "userContext".
func amountArgument(argumentName, selection string) ContextArgument {
	return ContextArgument{
		ContextName:      "userContext",
		TypeName:         "Transaction",
		FieldName:        "amount",
		ArgumentName:     argumentName,
		ContextSelection: selection,
	}
}

func TestContextValidation_ValidConfiguration(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		argument  string
		selection string
	}{
		{
			name:      "single field",
			argument:  "isoCode",
			selection: "{ isoCode }",
		},
		{
			name:      "selection with line breaks",
			argument:  "isoCode",
			selection: "{\n  isoCode\n}",
		},
		{
			name:      "nested field",
			argument:  "isoCode",
			selection: "{ address { isoCode } }",
		},
		{
			name:      "enum",
			argument:  "currency",
			selection: "{ currency }",
		},
		{
			name:      "nullable value for a nullable argument",
			argument:  "isoCode",
			selection: "{ nickname }",
		},
		{
			name:      "non-null value for a non-null argument",
			argument:  "requiredIsoCode",
			selection: "{ address { isoCode } }",
		},
		{
			name:      "field with only optional arguments",
			argument:  "isoCode",
			selection: "{ isoCodeWithDefaults }",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateContext(t,
				[]ContextProvider{userProvider()},
				[]ContextArgument{amountArgument(tc.argument, tc.selection)},
			)
			require.NoError(t, err)
		})
	}

	t.Run("several types set the context", func(t *testing.T) {
		t.Parallel()

		err := validateContext(t,
			[]ContextProvider{userProvider(), teamProvider()},
			[]ContextArgument{amountArgument("isoCode", "{ isoCode }")},
		)
		require.NoError(t, err)
	})
}

func TestContextValidation_InvalidProvider(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		provider ContextProviderType
		wantErr  string
	}{
		{
			name:     "type is not in the schema",
			provider: ConcreteContextProvider{TypeName: "Unknown"},
			wantErr:  `type "Unknown" is not defined in the upstream schema`,
		},
		{
			name:     "concrete provider is an interface",
			provider: ConcreteContextProvider{TypeName: "Account"},
			wantErr:  `type "Account" is not an object type`,
		},
		{
			name:     "abstract provider",
			provider: AbstractContextProvider{TypeName: "Account", ConcreteTypeNames: []string{"User"}},
			wantErr:  `abstract providers are not supported`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateContext(t,
				[]ContextProvider{{ContextName: "userContext", Provider: tc.provider}},
				nil,
			)
			require.EqualError(t, err, `data source "transactions": context provider "userContext": `+tc.wantErr)
		})
	}
}

func TestContextValidation_InvalidArgument(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		context  string
		typeName string
		field    string
		argument string
		wantErr  string
	}{
		{
			name:     "type is not in the schema",
			context:  "userContext",
			typeName: "Unknown",
			field:    "amount",
			argument: "isoCode",
			wantErr:  `context argument Unknown.amount(isoCode:): type "Unknown" is not defined in the upstream schema`,
		},
		{
			name:     "field is not in the schema",
			context:  "userContext",
			typeName: "Transaction",
			field:    "unknown",
			argument: "isoCode",
			wantErr:  `context argument Transaction.unknown(isoCode:): field "unknown" is not defined on type "Transaction"`,
		},
		{
			name:     "argument is not in the schema",
			context:  "userContext",
			typeName: "Transaction",
			field:    "amount",
			argument: "unknown",
			wantErr:  `context argument Transaction.amount(unknown:): argument is not defined in the upstream schema`,
		},
		{
			name:     "type has no key",
			context:  "userContext",
			typeName: "Wallet",
			field:    "amount",
			argument: "isoCode",
			wantErr:  `context argument Wallet.amount(isoCode:): type "Wallet" has no resolvable key`,
		},
		{
			name:     "type has only an unresolvable key",
			context:  "userContext",
			typeName: "Refund",
			field:    "amount",
			argument: "isoCode",
			wantErr:  `context argument Refund.amount(isoCode:): type "Refund" has no resolvable key`,
		},
		{
			name:     "no type sets the context",
			context:  "otherContext",
			typeName: "Transaction",
			field:    "amount",
			argument: "isoCode",
			wantErr:  `context argument Transaction.amount(isoCode:): context "otherContext" is not set by any type`,
		},
		{
			name:     "list argument",
			context:  "userContext",
			typeName: "Transaction",
			field:    "amount",
			argument: "isoCodes",
			wantErr:  `context argument Transaction.amount(isoCodes:): only scalar and enum arguments are supported`,
		},
		{
			name:     "input object argument",
			context:  "userContext",
			typeName: "Transaction",
			field:    "amount",
			argument: "options",
			wantErr:  `context argument Transaction.amount(options:): only scalar and enum arguments are supported`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateContext(t,
				[]ContextProvider{userProvider()},
				[]ContextArgument{{
					ContextName:      tc.context,
					TypeName:         tc.typeName,
					FieldName:        tc.field,
					ArgumentName:     tc.argument,
					ContextSelection: "{ isoCode }",
				}},
			)
			require.EqualError(t, err, `data source "transactions": `+tc.wantErr)
		})
	}

	t.Run("no providers are configured", func(t *testing.T) {
		t.Parallel()

		err := validateContext(t,
			nil,
			[]ContextArgument{amountArgument("isoCode", "{ isoCode }")},
		)
		require.EqualError(t, err, `data source "transactions": context arguments are configured, but there are no context providers`)
	})

	t.Run("argument is configured twice", func(t *testing.T) {
		t.Parallel()

		err := validateContext(t,
			[]ContextProvider{userProvider()},
			[]ContextArgument{
				amountArgument("isoCode", "{ isoCode }"),
				amountArgument("isoCode", "{ nickname }"),
			},
		)
		require.EqualError(t, err, `data source "transactions": context argument Transaction.amount(isoCode:): is configured more than once`)
	})
}

func TestContextValidation_InvalidSelection(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		argument  string
		selection string
		wantErr   string
	}{
		// The selection is not a single selection set.
		{
			name:      "no braces",
			argument:  "isoCode",
			selection: "isoCode",
			wantErr:   `must be a selection set in braces`,
		},
		{
			name:      "syntax error",
			argument:  "isoCode",
			selection: "{ isoCode",
			wantErr:   `could not be parsed`,
		},
		{
			name:      "several selection sets",
			argument:  "isoCode",
			selection: "{ isoCode } { nickname }",
			wantErr:   `must be a single selection set`,
		},

		// The selection does not lead to exactly one plain field.
		{
			name:      "several fields",
			argument:  "isoCode",
			selection: "{ isoCode nickname }",
			wantErr:   `must select exactly one value`,
		},
		{
			name:      "type condition",
			argument:  "isoCode",
			selection: "{ ... on User { isoCode } }",
			wantErr:   `type conditions and fragments are not supported`,
		},
		{
			name:      "alias",
			argument:  "isoCode",
			selection: "{ code: isoCode }",
			wantErr:   `field "isoCode" must not have an alias, arguments or directives`,
		},
		{
			name:      "field argument",
			argument:  "isoCode",
			selection: "{ isoCode(upper: true) }",
			wantErr:   `field "isoCode" must not have an alias, arguments or directives`,
		},
		{
			name:      "directive",
			argument:  "isoCode",
			selection: "{ isoCode @skip(if: true) }",
			wantErr:   `field "isoCode" must not have an alias, arguments or directives`,
		},

		// The selected field does not exist.
		{
			name:      "unknown field",
			argument:  "isoCode",
			selection: "{ unknown }",
			wantErr:   `field "unknown" is not defined on type "User"`,
		},
		{
			name:      "unknown nested field",
			argument:  "isoCode",
			selection: "{ address { unknown } }",
			wantErr:   `field "unknown" is not defined on type "Address"`,
		},

		// The selected field can't be requested without arguments.
		{
			name:      "field with a required argument",
			argument:  "isoCode",
			selection: "{ localizedIsoCode }",
			wantErr:   `field "localizedIsoCode" has required arguments, which is not supported`,
		},
		{
			name:      "parent field with a required argument",
			argument:  "isoCode",
			selection: "{ localizedAddress { isoCode } }",
			wantErr:   `field "localizedAddress" has required arguments, which is not supported`,
		},

		// The selected value does not fit the argument.
		{
			name:      "list of scalars",
			argument:  "isoCode",
			selection: "{ tags }",
			wantErr:   `field "tags" returns a list, which is not supported`,
		},
		{
			name:      "field inside a list",
			argument:  "isoCode",
			selection: "{ addresses { isoCode } }",
			wantErr:   `field "addresses" returns a list, which is not supported`,
		},
		{
			name:      "object",
			argument:  "isoCode",
			selection: "{ address }",
			wantErr:   `field "address" must be a scalar or enum`,
		},
		{
			name:      "different type",
			argument:  "isoCode",
			selection: "{ age }",
			wantErr:   `field "age" of type "Int" does not match the argument type "String"`,
		},
		{
			name:      "nullable value for a non-null argument",
			argument:  "requiredIsoCode",
			selection: "{ nickname }",
			wantErr:   `value can be null, but the argument is non-null`,
		},
		{
			name:      "nullable parent for a non-null argument",
			argument:  "requiredIsoCode",
			selection: "{ optionalAddress { isoCode } }",
			wantErr:   `value can be null, but the argument is non-null`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateContext(t,
				[]ContextProvider{userProvider()},
				[]ContextArgument{amountArgument(tc.argument, tc.selection)},
			)
			require.ErrorContains(t, err, `data source "transactions": context argument Transaction.amount(`+tc.argument+`:): selection "`+tc.selection+`"`)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	t.Run("field is missing on one of the types that set the context", func(t *testing.T) {
		t.Parallel()

		err := validateContext(t,
			[]ContextProvider{userProvider(), teamProvider()},
			[]ContextArgument{amountArgument("isoCode", "{ nickname }")},
		)
		require.EqualError(t, err, `data source "transactions": context argument Transaction.amount(isoCode:): selection "{ nickname }" on provider "Team": field "nickname" is not defined on type "Team"`)
	})
}

func TestContextValidation_NoUpstreamSchema(t *testing.T) {
	t.Parallel()

	metadata := &DataSourceMetadata{
		FederationMetaData: FederationMetaData{
			ContextProviders: []ContextProvider{userProvider()},
		},
	}

	factory := &FakeFactory[any]{upstreamSchema: nil}
	_, err := NewDataSourceConfigurationWithName[any]("1", "transactions", factory, metadata, nil)
	require.EqualError(t, err, `data source "transactions": context configuration requires an upstream schema`)
}
