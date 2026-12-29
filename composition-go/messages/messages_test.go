package messages

import (
	"slices"
	"testing"
)

// Every expected text below was written by reading the Rattle source, not by running the Go code.

type textCase struct {
	name string
	got  string
	want string
}

func checkTexts(t *testing.T, cases []textCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.got != c.want {
				t.Errorf("got:\n%q\nwant:\n%q", c.got, c.want)
			}
		})
	}
}

func checkLists(t *testing.T, name string, got, want []string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		if !slices.Equal(got, want) {
			t.Errorf("got:\n%q\nwant:\n%q", got, want)
		}
	})
}

const versionOne = `The subgraph "a" is currently a "version one" subgraph, but if it were updated to "version two" in its current state, composition would be unsuccessful due to the following warning that would instead propagate as an error:
`

func TestWarnings(t *testing.T) {
	checkTexts(t, []textCase{
		{
			"An override of a missing subgraph on two fields names both fields",
			InvalidOverrideTargetSubgraphNameWarning("products", "Product", []string{"name", "price"}),
			`The Object type "Product" defines the directive "@override(from: "products")" on the following fields: "name", "price".
The required "from" argument of type "String!" should be provided with an existing subgraph name.
However, a subgraph by the name of "products" does not exist.
If this subgraph has been recently deleted, remember to clean up unused "@override" directives that reference this subgraph.`,
		},
		{
			"An override of a missing subgraph on one field uses the singular word field",
			InvalidOverrideTargetSubgraphNameWarning("products", "Product", []string{"name"}),
			`The Object type "Product" defines the directive "@override(from: "products")" on the following field: "name".
The required "from" argument of type "String!" should be provided with an existing subgraph name.
However, a subgraph by the name of "products" does not exist.
If this subgraph has been recently deleted, remember to clean up unused "@override" directives that reference this subgraph.`,
		},
		{
			"The version one propagation message names the subgraph and ends with a newline",
			VersionOneWarningPropagationMessage("a"),
			versionOne,
		},
		{
			"One external interface field is reported after the version one message",
			ExternalInterfaceFieldsWarning("a", "I", []string{"x"}),
			versionOne + `The Interface "I" is invalid because the following field definition is declared "@external":
 "x"
Interface fields should not be declared "@external". This is because Interface fields do not resolve directly, but the "@external" directive relates to whether a Field instance can be resolved by the subgraph in which it is defined.`,
		},
		{
			"An invalid external field warning starts its own sentence with a space",
			InvalidExternalFieldWarning("T.f", "a"),
			versionOne + ` The Object Field "T.f" is invalidly declared "@external". An Object field should only be declared "@external" if it is part of a "@key", "@provides", or "@requires" field set, or the field is necessary to satisfy an Interface implementation. In the case that none of these conditions is true, the "@external" directive should be removed.`,
		},
		{
			"The composed oneOf warning keeps the stray period after federated",
			ComposedOneOfDirectiveWarning(),
			`A "@composeDirective" directive defines the "name" argument value "@oneOf". The "@oneOf" directive is now considered built-in and will be automatically included in the federated. schema. Consider removing the inclusion of "@oneOf" within any "@composeDirective" directives.`,
		},
		{
			"The repeated composed directive warning keeps the double space before as repeatable",
			InvalidRepeatedComposedDirectiveWarning("T.f", "tag", `@tag(name: "x")`),
			`The definition for the composed directive "@tag" is not defined  as repeatable. However, the directive "@tag" is declared on "T.f" multiple times with incompatible arguments. The federated graph will only propagate "@tag(name: "x")". Consider updating the directive definition for "tag" to be repeatable.`,
		},
		{
			"Inconsistent cache tag formats list each subgraph and say no formats for an empty list",
			InconsistentCacheTagFormatsWarning("Query.a", []Pair[string, []string]{{"s1", []string{"p:{$args.id}", "q"}}, {"s2", nil}}),
			`The Query root field "Query.a" is resolved by multiple subgraphs that define different "@cacheTag" formats upon it:
 Subgraph "s1": "p:{$args.id}", "q"
 Subgraph "s2": no formats
A response carries only the tags of the subgraph that resolves the field, so the tags depend on the query plan.`,
		},
		{
			"The consumer inactive threshold warning is a newline and the additional message",
			ConsumerInactiveThresholdInvalidValueWarning("x"),
			"\nx",
		},
		{
			"A cache tag outside a Query root field is ignored",
			UnsupportedCacheTagLocationWarning("T.f"),
			`The "@cacheTag" directive defined on coordinates "T.f" will be ignored. "@cacheTag" is currently supported only upon a Query root field.`,
		},
		{
			"An override label argument points to feature flags",
			OverrideDirectiveLabelArgumentWarning("T.f"),
			`The "@override" directive defined on field coordinates "T.f" provides a value to the "label" argument. The "label" argument is currently unsupported and will be ignored. However, please note the same functionality can be achieved through Feature Flags: https://wundergraph.com/learn/feature-flags-foundations`,
		},
	})
}

const natsForm = `The "streamConfiguration" argument must be a valid input object with the following form:
  input edfs__NatsStreamConfiguration {
    consumerInactiveThreshold: Int! = 30
    consumerName: String!
    streamName: String!
  }`

func TestErrors(t *testing.T) {
	checkTexts(t, []textCase{
		{
			"The minimum subgraph requirement constant",
			MinimumSubgraphRequirementError,
			"At least one subgraph is required for federation.",
		},
		{
			"A named type defined as two kinds",
			MultipleNamedTypeDefinitionError("T", "Object", "Enum"),
			`The named type "T" is defined as both types "Object" and "Enum".
However, there must be only one type named "T".`,
		},
		{
			"Incompatible merged types of an argument say field argument",
			IncompatibleMergedTypesError("Int", "T.f", "String", true),
			`Incompatible types when merging two instances of field argument "T.f":
 Expected type "String" but received "Int".`,
		},
		{
			"Incompatible merged types of a field say field",
			IncompatibleMergedTypesError("Int", "T.f", "String", false),
			`Incompatible types when merging two instances of field "T.f":
 Expected type "String" but received "Int".`,
		},
		{
			"Incompatible default values in two subgraphs keep the stray quotation mark before However",
			IncompatibleInputValueDefaultValuesError("argument", "T.f(a: ...)", []string{"a", "b"}, "1", "2"),
			`Expected the argument defined on path "T.f(a: ...)" to define the default value "1".
"However, the default value "2" is defined in the following subgraphs:
 "a", "b"
If an instance defines a default value, that default value must be consistently defined across all subgraphs.`,
		},
		{
			"Enum values by subgraph give one indented line per subgraph",
			EnumValuesBySubgraphMessage([]Pair[string, []string]{{"a", []string{"X", "Y"}}, {"b", []string{"Z"}}}),
			"  Subgraph \"a\": \"X\", \"Y\"\n  Subgraph \"b\": \"Z\"\n",
		},
		{
			"Invalid subgraph names list the duplicates and then each invalid name message",
			InvalidSubgraphNamesError([]string{"a"}, []string{"bad one", "bad two"}),
			`Subgraphs to be federated must each have a unique, non-empty name.
 The following subgraph names are not unique:
  "a"
 bad one
 bad two`,
		},
		{
			"Invalid subgraph names without duplicates or messages are the first sentence only",
			InvalidSubgraphNamesError(nil, nil),
			"Subgraphs to be federated must each have a unique, non-empty name.",
		},
		{
			"A scalar extension without a base keeps the missing closing quotation mark",
			NoBaseScalarDefinitionError("S"),
			`The Scalar extension "S" is invalid because no base Scalar definition of "S is defined in the subgraph.`,
		},
		{
			"An invalid directive with two reasons joins them with newlines",
			InvalidDirectiveError("key", "T", "first", []string{"e1", "e2"}),
			"The first instance of the directive \"@key\" declared on coordinates \"T\" is invalid for the following reasons:\ne1\ne2",
		},
		{
			"An invalid custom directive with one reason puts a dash before it",
			InvalidCustomDirectiveError("T.f", "d", []string{"x"}, "1st"),
			"The 1st post-federation instance of the directive \"@d\" declared on coordinates \"T.f\" is invalid for the following reason:\n - x",
		},
		{
			"An invalid custom directive with two reasons puts no dash before the first",
			InvalidCustomDirectiveError("T.f", "d", []string{"x", "y"}, "1st"),
			"The 1st post-federation instance of the directive \"@d\" declared on coordinates \"T.f\" is invalid for the following reasons:\nx\n - y",
		},
		{
			"Two undefined required arguments are counted",
			UndefinedRequiredArgumentsError([]string{"a", "b"}),
			` The following 2 required arguments are not defined: "a", "b"`,
		},
		{
			"A directive instance without any arguments",
			UndefinedRequiredArgumentsErrorMessage("d", []string{"a"}, nil),
			" The definition for \"@d\" defines the following 1 required argument: \"a\".\n However, no arguments are defined on this instance.",
		},
		{
			"A directive instance missing one of two required arguments",
			UndefinedRequiredArgumentsErrorMessage("d", []string{"a", "b"}, []string{"b"}),
			" The definition for \"@d\" defines the following 2 required arguments: \"a\", \"b\".\n However, the following required argument is not defined on this instance: \"b\".",
		},
		{
			"A subgraph validation error with one reason",
			SubgraphValidationError("s", []string{"e1"}),
			"The subgraph \"s\" could not be federated for the following reason:\ne1",
		},
		{
			"A syntax error without a reason",
			SubgraphInvalidSyntaxError(""),
			"The subgraph has syntax errors and could not be parsed.",
		},
		{
			"A syntax error with a reason",
			SubgraphInvalidSyntaxError("bad"),
			"The subgraph has syntax errors and could not be parsed.\n The reason provided was: bad",
		},
		{
			"A router schema without a query root type field",
			NoQueryRootTypeError(true),
			`The router schema does not define at least one accessible query root type field after federation was completed, which is necessary for a federated graph to be valid.
 For example:
  type Query {
    dummy: String
  }`,
		},
		{
			"A composite field without a selection set names the last field coordinates of the path",
			InvalidSelectionSetErrorMessage("a { b }", []string{"T.a", "U.b"}, "V", "Object"),
			` The following field set is invalid:
  "a { b }"
 This is because of the selection set corresponding to the field coordinates "U.b" that returns "V", which is type "Object".
 Composite types such as "Object" types must define a selection set with at least one field selection.`,
		},
		{
			"An inline fragment on a concrete enclosing type",
			InvalidInlineFragmentTypeErrorMessage("... on X { a }", nil, "X", "T"),
			` The following field set is invalid:
  "... on X { a }"
 This is because an inline fragment with the type condition "X" is defined on the selection set corresponding to the enclosing type name "T".
 However, "T" is not an abstract (Interface or Union) type and is therefore incompatible.`,
		},
		{
			"Too many OR scopes on two coordinates",
			OrScopesLimitError(16, []string{"T.a", "T.b"}),
			`The maximum number of OR scopes that can be defined by @requiresScopes on a single field is 16. However, the following coordinates attempt to define more:
 "T.a", "T.b"
If you require more, please contact support.`,
		},
		{
			"One mutation field of an Event Driven graph with an invalid response type",
			InvalidEventDrivenMutationResponseTypeErrorMessage([]Pair[string, string]{{"Mutation.a", "String"}}),
			` Mutation type fields defined in an Event Driven graph must return the non-nullable type "edfs__PublishResult!", which has the following definition:
  type edfs__PublishResult {
   success: Boolean!
  }
 However, the following mutation field path is invalid:
  The mutation field path "Mutation.a" returns "String".
`,
		},
		{
			"A NATS stream configuration with a missing, two invalid required and one unknown field",
			InvalidNatsStreamInputFieldsErrorMessage([]string{"consumerName"}, nil, []string{"streamName", "x"}, []string{"y"}),
			natsForm + `
 However, the provided input was invalid for the following reasons:
  The following required field was not defined: "consumerName".
  The following required fields were not type "String!" with a minimum length of 1: "streamName", "x".
  The following field is not part of a valid "edfs__NatsStreamConfiguration" input definition: "y".`,
		},
		{
			"The NATS stream input constant is the form the fields message starts with",
			InvalidNatsStreamInputErrorMessage,
			natsForm,
		},
		{
			"Two condition list items that are not objects",
			SubscriptionFilterArrayConditionInvalidItemTypeErrorMessage("cond.AND", []string{"0", "2"}),
			` An AND or OR input field defined on a "openfed__SubscriptionFilterCondition" should define a list of 1–5 nested conditions.
 However, the following indices defined on input path "cond.AND" are not type "object": 0, 2`,
		},
		{
			"A semantic non-null level out of bounds when there are three valid indices",
			SemanticNonNullLevelsIndexOutOfBoundsErrorMessage(2, "[[Int]]", "3"),
			`Index "3" is out of bounds for type [[Int]]; valid indices are 0-2 inclusive.`,
		},
		{
			"A semantic non-null level out of bounds when only index zero is valid",
			SemanticNonNullLevelsIndexOutOfBoundsErrorMessage(0, "Int", "1"),
			`Index "1" is out of bounds for type Int; the only valid index is 0.`,
		},
		{
			"An invalid link import sub-value at index three",
			InvalidSubValueLinkDirectiveImportError(3),
			` A "@link" directive defines invalid sub-value at index 3: values should be either strings or input object values of the form { name: "<importedElement>", as: "<alias>" }.`,
		},
		{
			"A negative cache TTL of minus five",
			NegativeCacheTTLNotNonNegativeIntegerErrorMessage(-5),
			`The argument "negativeCacheTTL" must be provided zero or a positive integer; received "-5".`,
		},
		{
			"An invalid cache tag placeholder is shown inside braces",
			InvalidCacheTagPlaceholderErrorMessage("x"),
			`The "format" argument defines invalid placeholder "{x}": placeholders must be of the form "{$args.<argumentName>}", where a field of an Input Object argument is referenced by a period-delimited path, e.g. "{$args.filter.category}".`,
		},
		{
			"Two fields that are external in every subgraph",
			AllExternalFieldInstancesError("T", []Pair[string, []string]{{"a", []string{"s1", "s2"}}, {"b", []string{"s1"}}}),
			`The Object "T" is invalid because the following field definitions are declared "@external" on all instances of that field:
 "a" in subgraphs "s1", "s2"
 "b" in subgraph "s1"
At least one instance of a field definition must always be resolvable (and therefore not declared "@external").`,
		},
		{
			"An invalid directive definition keeps the trailing quotation mark",
			InvalidDirectiveDefinitionError("d", []string{"- x"}),
			"The directive definition for \"@d\" is invalid for the following reason:\n- x\"",
		},
		{
			"Unknown field data keeps the period after the newline",
			UnknownFieldDataError("T.f"),
			"Could not find FieldData for field \"T.f\"\n.This should never happen. Please report this issue on GitHub.",
		},
		{
			"A union with two members that are not objects",
			InvalidUnionMemberTypeError("U", []string{"A", "B"}),
			" The union \"U\" defines the following members that are not object types:\n  A\n  B",
		},
	})
}

func TestComposite(t *testing.T) {
	checkTexts(t, []textCase{
		{
			"A selection set location without a path names the enclosing type",
			SelectionSetLocation(nil, "T", true),
			"enclosing type name \"T\".\n",
		},
		{
			"A selection set location with the return type",
			SelectionSetLocation([]string{"Q.a", "T.a"}, "U", true),
			"field coordinates \"T.a\" that returns \"U\".\n",
		},
		{
			"A selection set location without the return type",
			SelectionSetLocation([]string{"T.a"}, "U", false),
			"field coordinates \"T.a\".\n",
		},
		{
			"A selection set location with a type string and no path",
			SelectionSetLocationWithTypeString(nil, "T", "Object"),
			"enclosing type name \"T\", which is type \"Object\".\n",
		},
		{
			"A shared enum missing a value in one subgraph and used as output in two",
			IncompatibleSharedEnumError(
				[]Pair[string, []string]{{"a", []string{"X"}}},
				[]Pair[string, []string]{{"b", []string{"X"}}},
				[]Pair[string, []string]{{"b", []string{"X"}}, {"c", []string{"X", "Y"}}},
				"E",
			),
			`Enum "E" is used as both an input and output but is inconsistently defined across inclusive subgraphs.
 The following subgraph does not define every Enum Value:
  Subgraph "b": "X"
 The Enum is used as an input in the following subgraph:
  Subgraph "a": "X"
 The Enum is used as an output in the following subgraphs:
  Subgraph "b": "X"
  Subgraph "c": "X", "Y"
To update an Enum used as both an input and output, add any new Enum values with the @inaccessible directive in the origin subgraph. Next, add those new Enum values to all other subgraphs that define the Enum—this time without the @inaccessible directive. Finally, once all subgraphs have been updated, remove @inaccessible from the Enum values in the origin subgraph.`,
		},
		{
			"A field shareable nowhere and a field shareable in one of three subgraphs",
			InvalidFieldShareabilityError("T", []UnshareableField{
				{Name: "a", Subgraphs: []string{"s1", "s2"}, NotShareable: []string{"s1", "s2"}},
				{Name: "b", Subgraphs: []string{"s1", "s2", "s3"}, Shareable: []string{"s1"}, NotShareable: []string{"s2", "s3"}},
			}),
			"The Object \"T\" defines the same fields in multiple subgraphs without the \"@shareable\" directive:" +
				"\n The field \"a\" is defined in the following subgraphs: \"s1\", \"s2\".\n However, it is not declared \"@shareable\" in any of them." +
				"\n" +
				"\n The field \"b\" is defined and declared \"@shareable\" in the following subgraph: \"s1\".\n However, it is not declared \"@shareable\" in the following subgraphs: \"s2\", \"s3\".",
		},
		{
			"An object in two subgraphs merged with an Interface Object",
			IncompatibleParentTypeMergeError("T", "Object", []string{"a", "b"}, "", false, "c"),
			` "T" is defined using incompatible types across subgraphs. It is defined as type "Object" in subgraphs "a", "b" but type "Interface Object" (an "Object" type that also defines the "@interfaceObject" directive) in subgraph "c".`,
		},
		{
			"An object in one subgraph merged with an Enum",
			IncompatibleParentTypeMergeError("T", "Object", []string{"a"}, "Enum", true, "c"),
			` "T" is defined using incompatible types across subgraphs. It is defined as type "Object" in subgraph "a" but type "Enum" in subgraph "c".`,
		},
		{
			"An interface implementation with missing fields and an invalid field",
			InvalidInterfaceImplementationError("T", "Object", []InterfaceImplementation{{
				InterfaceName:       "I",
				UnimplementedFields: []string{"a", "b"},
				InvalidFields: []FieldImplementation{{
					Name:                    "c",
					UnimplementedArguments:  []string{"x"},
					InvalidArguments:        []InvalidArgument{{Name: "y", Expected: "Int", Actual: "String"}},
					ImplementedResponseType: "String",
					OriginalResponseType:    "Int!",
					InterfaceContextCoords:  []string{"I.c(z: ...)"},
					IsInaccessible:          true,
				}},
			}}),
			`The Object "T" has the following Interface implementation errors:
 The implementation of Interface "I" by "T" is invalid because:
  The following fields are not implemented: "a", "b"
  The field "c" is invalid because:
   The following argument is not implemented: "x"
   The following implemented argument is invalid:
    The argument "y" must define type "Int" and not "String"
   The implemented response type "String" is not a valid subtype (equally or more restrictive) of the response type "Int!" for "I.c".
   "@fromContext" cannot be defined on an Interface field.
    The following argument defines "@fromContext": "I.c(z: ...)"
   The field has been declared "@inaccessible"; however, the same field has not been declared "@inaccessible" on the Interface definition.
   Consequently, the Interface implementation cannot be satisfied.
`,
		},
		{
			"A required Input field missing in two subgraphs",
			InvalidRequiredInputValueError("Input Object", "In", []RequiredInputValue{{Name: "a", RequiredSubgraphs: []string{"s1"}, MissingSubgraphs: []string{"s2", "s3"}}}, false),
			`The Input Object "In" could not be federated because:
 The Input field "a" is required in the following subgraph: "s1"
 However, the Input field "a" is not defined in the following subgraphs: "s2", "s3"
 If an Input field is required on a Input Object in any one subgraph, it must be at least defined as optional on all other definitions of that Input Object in all other subgraphs.
`,
		},
		{
			"An Object type condition on a Union it is not a member of",
			InvalidInlineFragmentTypeConditionErrorMessage("fs", []string{"Q.a"}, "C", "Union", "U", "Object"),
			` The following field set is invalid:
  "fs"
 This is because an inline fragment with the type condition "C" is defined on the selection set corresponding to the field coordinates "Q.a" that returns "U", which is type "Union".
 However, Object "C" is not a member of Union "U".`,
		},
		{
			"An Object type condition on an Object has no reason",
			InvalidInlineFragmentTypeConditionErrorMessage("fs", nil, "C", "Object", "U", "Object"),
			` The following field set is invalid:
  "fs"
 This is because an inline fragment with the type condition "C" is defined on the selection set corresponding to the enclosing type name "U", which is type "Object".
`,
		},
		{
			"An entity interface with an implementation missing in one subgraph",
			UndefinedEntityInterfaceImplementationsError([]UndefinedImplementations{{InterfaceName: "I", ConcreteTypes: []string{"A", "B"}, Missing: []Pair[string, []string]{{"s1", []string{"B"}}}}}),
			`Federation was unsuccessful because any one subgraph that defines a specific entity Interface must also define each and every entity Object that implements that entity Interface.
Each entity Object must also explicitly define its implementation of the entity Interface.
 Across all subgraphs, the entity interface "I" is implemented by the following entities:
  "A", "B"
 However, the definition of at least one of these implementations is missing in a subgraph that defines the entity interface "I":
  Subgraph "s1" does not define the following implementations: "B"
`,
		},
		{
			"A root field without events directives and a root field with two invalid ones",
			InvalidRootTypeFieldEventsDirectivesErrorMessage([]Pair[string, []string]{{"Query.a", nil}, {"Mutation.b", []string{"x", "y"}}}),
			` Root type fields defined in an Event Driven graph must define a valid events directive:
  Mutation type fields must define either a edfs publish or request directive."
  Query type fields must define "@edfs__natsRequest"
  Subscription type fields must define an edfs subscribe directive
 The following root field paths are invalid:
  The root field path "Query.a" does not define any valid events directives.
  The root field path "Mutation.b" defines the following invalid events directives: "@x", "@y"
`,
		},
		{
			"Delivery guarantees with an unknown field and an invalid mode",
			InvalidDeliveryGuaranteesInputFieldsErrorMessage(nil, []string{"a"}, "ON", true),
			`The "deliveryGuarantees" argument must be a valid input object with the following form:
  input cosmoStreams__DeliveryGuarantees {
    mode: cosmoStreams__DeliveryGuaranteeMode! = OFF
  }
  enum cosmoStreams__DeliveryGuaranteeMode {
    OFF
    CURSOR
  }
 However, the provided input was invalid for the following reasons:
  The following field is not part of a valid "cosmoStreams__DeliveryGuarantees" input definition: "a".
  The value "ON" provided to field "mode" is not a valid "cosmoStreams__DeliveryGuaranteeMode" enum value.`,
		},
		{
			"An inaccessible required argument keeps the double space after the semicolon",
			InaccessibleRequiredInputValueError(true, "a", "T.f(a: ...)", "T.f"),
			`The argument "a" defined at coordinates "T.f(a: ...)" is declared "@inaccessible";  however, it is a required argument of field "T.f".`,
		},
		{
			"A non-external conditional __typename field",
			NonExternalConditionalFieldError("T.f", "provides", "a { __typename }", "s", "A.__typename"),
			`The field "T.f" in subgraph "s" defines a "@provides" directive with the following field set:
 "a { __typename }".
However, none of the field set ancestors of "__typename" is declared "@external".
Consequently, "A.__typename" is already provided by subgraph "s" and should not form part of a "@provides" directive field set.`,
		},
		{
			"A non-external conditional field that is not __typename",
			NonExternalConditionalFieldError("T.f", "requires", "b", "s", "A.b"),
			`The field "T.f" in subgraph "s" defines a "@requires" directive with the following field set:
 "b".
However, neither the field "A.b" nor any of its field set ancestors are declared "@external".
Consequently, "A.b" is already provided by subgraph "s" and should not form part of a "@requires" directive field set.`,
		},
		{
			"Semantic non-null levels that differ between two subgraphs",
			SemanticNonNullInconsistentLevelsError("T.f", []Pair[string, []uint32]{{"a", []uint32{0, 1}}, {"b", []uint32{0}}}),
			`The "@semanticNonNull" directive defined on field "T.f" is invalid due to inconsistent values provided to the "levels" argument across the following subgraphs:
 Subgraph "a" defines levels 0,1.
 Subgraph "b" defines levels 0.
The list value provided to the "levels" argument must be consistently defined across all subgraphs that define "@semanticNonNull" on field "T.f".`,
		},
		{
			"A shared field returning two named types",
			IncompatibleFederatedFieldNamedTypeError("T.f", []Pair[string, []string]{{"String", []string{"a"}}, {"Int", []string{"b", "c"}}}),
			`Each instance of a shared field must resolve identically across subgraphs.
The field "T.f" could not be federated due to incompatible types across subgraphs.
The discrepancies are as follows:
 The named type "String" is returned by the following subgraph: "a".
 The named type "Int" is returned by the following subgraphs: "b", "c".`,
		},
		{
			"An unresolvable path with two reasons",
			UnresolvablePathError("T.f", "sel", []string{"r1", "r2"}),
			"The field \"T.f\" is unresolvable at the following path:\nsel\nThis is because:\n - r1\n - r2",
		},
	})
}

func fieldSteps(names ...string) []Step {
	var steps []Step
	for _, name := range names {
		steps = append(steps, Step{Kind: StepField, Name: name})
	}
	return steps
}

func TestResolvability(t *testing.T) {
	field := UnresolvableField{TypeName: "T", Name: "f", Resolving: []string{"c"}}
	checkTexts(t, []textCase{
		{
			"The coordinates of an unresolvable field are its type and name",
			field.Coordinates(),
			"T.f",
		},
		{
			"A leaf below a field and an inline fragment",
			SelectionSet([]Step{{Kind: StepField, Name: "a"}, {Kind: StepFragment, Name: "B"}}, "c", true),
			" a {\n  ... on B {\n   c <--\n  }\n }\n",
		},
		{
			"A field that is not a leaf gets an ellipsis selection",
			SelectionSet(fieldSteps("a"), "b", false),
			" a {\n  b { <--\n    ...\n   }\n }\n",
		},
		{
			"A leaf without a path",
			SelectionSet(nil, "f", true),
			" f <--\n",
		},
		{
			"A path of thirteen fields loses two from its middle and says three were truncated",
			SelectionSet(fieldSteps("f0", "f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f11", "f12"), "leaf", true),
			" f0 {\n" +
				"  f1 {\n" +
				"   f2 {\n" +
				"    f3 {\n" +
				"     f4 {\n" +
				"      f5 {\n" +
				"       ... # and 3 truncated selections\n" +
				"       f8 {\n" +
				"        f9 {\n" +
				"         f10 {\n" +
				"          f11 {\n" +
				"           f12 {\n" +
				"            leaf <--\n" +
				"           }\n" +
				"          }\n" +
				"         }\n" +
				"        }\n" +
				"       }\n" +
				"      }\n" +
				"     }\n" +
				"    }\n" +
				"   }\n" +
				"  }\n" +
				" }\n",
		},
		{
			"A path of eleven fields is not truncated",
			SelectionSet(fieldSteps("f0", "f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10"), "x", true),
			" f0 {\n" +
				"  f1 {\n" +
				"   f2 {\n" +
				"    f3 {\n" +
				"     f4 {\n" +
				"      f5 {\n" +
				"       f6 {\n" +
				"        f7 {\n" +
				"         f8 {\n" +
				"          f9 {\n" +
				"           f10 {\n" +
				"            x <--\n" +
				"           }\n" +
				"          }\n" +
				"         }\n" +
				"        }\n" +
				"       }\n" +
				"      }\n" +
				"     }\n" +
				"    }\n" +
				"   }\n" +
				"  }\n" +
				" }\n",
		},
	})

	checkLists(t, "Reasons without an entity ancestor below a root field shared by two subgraphs",
		Reasons("Query.t", []string{"a", "b"}, &field, nil, "a"),
		[]string{
			`The root type field "Query.t" is defined in the following subgraphs: "a", "b".`,
			`The field "T.f" is defined in the following subgraph: "c".`,
			`None of the subgraphs that shares the same root type field "Query.t" can provide a route to access "f".`,
			`The type "T" is not a descendant of an entity ancestor that can provide a shared route to access "f".`,
			`The type "T" has no accessible target entities (resolvable @key directives) in any other subgraph, so accessing other subgraphs is not possible.`,
		})

	external := UnresolvableField{TypeName: "T", Name: "f", Resolving: []string{"c"}, External: []string{"d"}}
	checkLists(t, "Reasons with an entity ancestor whose keys to two subgraphs with the field are not satisfied",
		Reasons("Query.t", []string{"a"}, &external, &Ancestor{
			TypeName:  "E",
			Subgraphs: []string{"a"},
			Targets: []Pair[string, []Pair[string, []string]]{
				{"a", []Pair[string, []string]{{"id", []string{"a"}}}},
				{"c", []Pair[string, []string]{{"id", nil}, {"upc", nil}}},
				{"d", []Pair[string, []string]{{"k", nil}}},
			},
		}, "a"),
		[]string{
			`The root type field "Query.t" is defined in the following subgraph: "a".`,
			`The field "T.f" is defined (and resolvable) in the following subgraph: "c".`,
			`The field "T.f" is defined "@external" (and unresolvable) in the following subgraph: "d".`,
			`The entity ancestor "E" in subgraph "a" does not satisfy the key field set "id" to access subgraph "c".`,
			`The entity ancestor "E" in subgraph "a" does not satisfy the key field set "upc" to access subgraph "c".`,
			`The entity ancestor "E" in subgraph "a" does not satisfy the key field set "k" to access subgraph "d".`,
			`The type "T" is not a descendant of any other entity ancestors that can provide a shared route to access "f".`,
			`The type "T" has no accessible target entities (resolvable @key directives) in any other subgraph, so accessing other subgraphs is not possible.`,
		})

	entityField := UnresolvableField{TypeName: "E", Name: "f", Resolving: []string{"c"}}
	checkLists(t, "Reasons for an entity field whose ancestor has no target subgraph that defines it",
		Reasons("Query.t", []string{"a"}, &entityField, &Ancestor{
			TypeName:  "E",
			Subgraphs: []string{"a"},
			Targets:   []Pair[string, []Pair[string, []string]]{{"b", []Pair[string, []string]{{"id", nil}}}},
		}, "a"),
		[]string{
			`The root type field "Query.t" is defined in the following subgraph: "a".`,
			`The field "E.f" is defined in the following subgraph: "c".`,
			`The entity ancestor "E" in subgraph "a" has no accessible target entities (resolvable @key directives) in the subgraphs where "E.f" is defined.`,
			`The type "E" is not a descendant of any other entity ancestors that can provide a shared route to access "f".`,
		})

	checkLists(t, "Shared reasons prefer a satisfied key over an unsatisfied one",
		SharedReasons("Query.t", []string{"a", "b"}, &field, &Ancestor{
			TypeName:  "E",
			Subgraphs: []string{"a", "b", "c"},
			Targets:   []Pair[string, []Pair[string, []string]]{{"c", []Pair[string, []string]{{"id", []string{"a", "c"}}, {"upc", nil}}}},
		}),
		[]string{
			`The root type field "Query.t" is defined in the following subgraphs: "a", "b".`,
			`The field "T.f" is defined in the following subgraph: "c".`,
			`The entity ancestor "E" in subgraph "a" is able to satisfy at least one key field set to access subgraph "c", but this still does not provide a route to resolve "T.f".`,
			`The type "T" is not a descendant of any other entity ancestors that can provide a shared route to access "f".`,
			`The type "T" has no accessible target entities (resolvable @key directives) in any other subgraph, so accessing other subgraphs is not possible.`,
		})

	checkLists(t, "Shared reasons keep the double space before do for two subgraphs of a field that is not on the entity",
		SharedReasons("Query.t", []string{"a", "b"}, &field, &Ancestor{
			TypeName:  "E",
			Subgraphs: []string{"a", "b", "c"},
			Targets:   []Pair[string, []Pair[string, []string]]{{"c", []Pair[string, []string]{{"upc", nil}}}},
		})[2:3],
		[]string{`The entity ancestors "E" in subgraphs "a", "b"  do not satisfy the key field set "upc" to access subgraph "c".`})

	entityB := UnresolvableField{TypeName: "E", Name: "f", Resolving: []string{"b"}}
	checkLists(t, "Shared reasons for an entity field list the unsatisfied key from the other subgraph",
		SharedReasons("Query.t", []string{"a", "b"}, &entityB, &Ancestor{
			TypeName:  "E",
			Subgraphs: []string{"a", "b"},
			Targets:   []Pair[string, []Pair[string, []string]]{{"b", []Pair[string, []string]{{"id", []string{"a"}}}}},
		}),
		[]string{
			`The root type field "Query.t" is defined in the following subgraphs: "a", "b".`,
			`The field "E.f" is defined in the following subgraph: "b".`,
			`The entity ancestor "E" in subgraph "a" does not satisfy the key field set "id" to access subgraph "b".`,
			`The type "E" is not a descendant of any other entity ancestors that can provide a shared route to access "f".`,
		})
}
