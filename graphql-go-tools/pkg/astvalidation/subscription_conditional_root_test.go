package astvalidation

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestSubscriptionRootSelectionCannotUseSkipOrInclude(t *testing.T) {
	validateSub := func(t *testing.T, opSrc string) (ValidationState, operationreport.Report) {
		t.Helper()
		def := unsafeparser.ParseGraphqlDocumentString(testDefinition)
		op := unsafeparser.ParseGraphqlDocumentString(opSrc)
		validator := NewOperationValidator([]Rule{SubscriptionSingleRootFieldSymbolic()})
		var report operationreport.Report
		state := validator.Validate(&op, &def, &report)
		return state, report
	}

	t.Run("legacy SubscriptionSingleRootField preserves legacy behavior for root include", func(t *testing.T) {
		def := unsafeparser.ParseGraphqlDocumentString(testDefinition)
		op := unsafeparser.ParseGraphqlDocumentString(`
			subscription sub($i: Boolean!) {
				newMessage @include(if: $i) {
					body
				}
			}`)
		validator := NewOperationValidator([]Rule{SubscriptionSingleRootField()})
		var report operationreport.Report
		state := validator.Validate(&op, &def, &report)
		require.Equal(t, Valid, state)
		require.False(t, report.HasErrors())
	})

	t.Run("subscription with multiple root fields inside inline fragment is rejected", func(t *testing.T) {
		state, report := validateSub(t, `
			subscription sub {
				... on Subscription {
					newMessage { body }
					subscribeDog { name }
				}
			}`)
		require.Equal(t, Invalid, state)
		require.Len(t, report.ExternalErrors, 1)
	})

	t.Run("subscription root field with skip directive is rejected", func(t *testing.T) {
		state, report := validateSub(t, `
			subscription sub($s: Boolean!) {
				newMessage @skip(if: $s) {
					body
				}
			}`)
		require.Equal(t, Invalid, state)
		require.Len(t, report.ExternalErrors, 1)
		require.Equal(t, `subscription: sub root selection cannot use @skip directive`, report.ExternalErrors[0].Message)
	})

	t.Run("subscription root field with include directive is rejected", func(t *testing.T) {
		state, report := validateSub(t, `
			subscription sub($i: Boolean!) {
				newMessage @include(if: $i) {
					body
				}
			}`)
		require.Equal(t, Invalid, state)
		require.Len(t, report.ExternalErrors, 1)
		require.Equal(t, `subscription: sub root selection cannot use @include directive`, report.ExternalErrors[0].Message)
	})

	t.Run("subscription root inline fragment with include directive is rejected", func(t *testing.T) {
		state, report := validateSub(t, `
			subscription sub($i: Boolean!) {
				... @include(if: $i) {
					newMessage {
						body
					}
				}
			}`)
		require.Equal(t, Invalid, state)
		require.Len(t, report.ExternalErrors, 1)
		require.Equal(t, `subscription: sub root selection cannot use @include directive`, report.ExternalErrors[0].Message)
	})

	t.Run("subscription root fragment spread with skip directive is rejected", func(t *testing.T) {
		state, report := validateSub(t, `
			subscription sub($s: Boolean!) {
				...subFrag @skip(if: $s)
			}
			fragment subFrag on Subscription {
				newMessage {
					body
				}
			}`)
		require.Equal(t, Invalid, state)
		require.Len(t, report.ExternalErrors, 1)
		require.Equal(t, `subscription: sub root selection cannot use @skip directive`, report.ExternalErrors[0].Message)
	})

	t.Run("subscription nested field with skip and include directives is valid", func(t *testing.T) {
		state, report := validateSub(t, `
			subscription sub($i: Boolean!, $s: Boolean!) {
				newMessage {
					body @include(if: $i)
					sender @skip(if: $s)
				}
			}`)
		require.Equal(t, Valid, state)
		require.False(t, report.HasErrors())
	})

	t.Run("subscription aliased introspection root field is rejected", func(t *testing.T) {
		state, report := validateSub(t, `
			subscription sub {
				t: __typename
			}`)
		require.Equal(t, Invalid, state)
		require.Len(t, report.ExternalErrors, 1)
	})
}

func TestDeferStreamOnValidOperationsSymbolic(t *testing.T) {
	runSymbolic := func(t *testing.T, opSrc, vars string) operationreport.Report {
		t.Helper()
		def := unsafeparser.ParseGraphqlDocumentString(testDefinition)
		op := unsafeparser.ParseGraphqlDocumentString(opSrc)
		op.Input.Variables = []byte(vars)
		normalizer := astnormalization.NewWithOpts(
			astnormalization.WithRemoveFragmentDefinitions(),
			astnormalization.WithRemoveUnusedVariables(),
			astnormalization.WithInlineFragmentSpreads(),
			astnormalization.WithEnableDefer(),
			astnormalization.WithPreserveConditionals(),
			astnormalization.WithPrevalidationRules(
				DeferStreamOnValidOperationsSymbolic(),
				DeferStreamHaveUniqueLabels(),
				DirectivesAreInValidLocations(),
				StreamAppliedToListFieldsOnly(),
			),
		)
		var report operationreport.Report
		normalizer.NormalizeOperation(&op, &def, &report)
		return report
	}

	t.Run("mutation root defer with variable is rejected", func(t *testing.T) {
		report := runSymbolic(t, `mutation M($d: Boolean!) { ... @defer(if: $d) { mutateDog { name } } }`, `{"d":false}`)
		require.True(t, report.HasErrors())
	})

	t.Run("subscription root defer with variable is rejected", func(t *testing.T) {
		report := runSymbolic(t, `subscription S($d: Boolean!) { ... @defer(if: $d) { subscribeDog { name } } }`, `{"d":false}`)
		require.True(t, report.HasErrors())
	})

	t.Run("subscription nested defer with literal true is rejected", func(t *testing.T) {
		report := runSymbolic(t, `subscription S { newMessage { ... @defer(if: true) { body } } }`, `{}`)
		require.True(t, report.HasErrors())
	})

	t.Run("subscription nested defer with variable is deferred to runtime validation", func(t *testing.T) {
		report := runSymbolic(t, `subscription S($d: Boolean = true) { newMessage { ... @defer(if: $d) { body } } }`, `{}`)
		require.False(t, report.HasErrors())
	})

	t.Run("subscription nested static defer inside conditional ancestor is deferred to runtime visibility check", func(t *testing.T) {
		report := runSymbolic(t, `subscription S($show: Boolean!) { newMessage { ... @include(if: $show) { ... @defer { body } } } }`, `{"show":false}`)
		require.False(t, report.HasErrors())
	})

	t.Run("subscription nested stream with variable true on list field is rejected as disallowed on subscriptions", func(t *testing.T) {
		report := runSymbolic(t, `subscription S($active: Boolean!) { subscribeDog { extras @stream(if: $active) { string } } }`, `{"active":true}`)
		require.True(t, report.HasErrors())
		require.NotEmpty(t, report.ExternalErrors)
		require.Equal(t, `directive "@stream" is not allowed on subscription operations`, report.ExternalErrors[0].Message)
	})
}
