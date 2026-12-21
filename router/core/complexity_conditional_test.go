package core

import (
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestConditionalComplexityTreeActiveOnlyEvaluation(t *testing.T) {
	const opQuery = `query Q($deep: Boolean!, $extra: Boolean!) {
		user {
			id
			profile @include(if: $deep) {
				bio
				avatar {
					url
				}
			}
		}
		... @include(if: $extra) {
			aliasedRoot: settings {
				theme
			}
		}
		__typename
	}`

	doc, report := astparser.ParseGraphqlDocumentString(opQuery)
	require.False(t, report.HasErrors())

	tree, err := buildConditionalComplexityTree(&doc, true)
	require.NoError(t, err)

	eval := func(varsJSON string) (OperationComplexity, error) {
		v, err := astjson.ParseBytes([]byte(varsJSON))
		require.NoError(t, err)
		return tree.evaluate(resolve.NewVariablesView(v, nil))
	}

	t.Run("all conditional branches inactive computes minimal active complexity", func(t *testing.T) {
		c, err := eval(`{"deep":false,"extra":false}`)
		require.NoError(t, err)
		assert.Equal(t, OperationComplexity{
			Depth:            2, // user -> id
			TotalFields:      3, // user, id, __typename (matching legacy OperationComplexityEstimator)
			RootFields:       2, // user, __typename
			RootFieldAliases: 0,
		}, c)
	})

	t.Run("deep branch active increases depth and total fields", func(t *testing.T) {
		c, err := eval(`{"deep":true,"extra":false}`)
		require.NoError(t, err)
		assert.Equal(t, OperationComplexity{
			Depth:            4, // user -> profile -> avatar -> url
			TotalFields:      7, // user, id, profile, bio, avatar, url, __typename
			RootFields:       2, // user, __typename
			RootFieldAliases: 0,
		}, c)
	})

	t.Run("inline fragment branch active counts aliased root field", func(t *testing.T) {
		c, err := eval(`{"deep":false,"extra":true}`)
		require.NoError(t, err)
		assert.Equal(t, OperationComplexity{
			Depth:            2,
			TotalFields:      5, // user, id, settings, theme, __typename
			RootFields:       2, // user, __typename
			RootFieldAliases: 1, // aliasedRoot
		}, c)
	})

	t.Run("missing or non-boolean conditional variable fails closed", func(t *testing.T) {
		_, err := eval(`{"deep":"not-a-bool","extra":false}`)
		require.Error(t, err)
	})
}

func TestExecutionModeFingerprintIsolation(t *testing.T) {
	legacyNoDefer := executionModeFingerprint(false, false)
	legacyDefer := executionModeFingerprint(false, true)
	condNoDefer := executionModeFingerprint(true, false)
	condDefer := executionModeFingerprint(true, true)

	assert.NotEqual(t, legacyNoDefer, condNoDefer)
	assert.NotEqual(t, legacyDefer, condDefer)
	assert.NotEqual(t, condNoDefer, condDefer)

	const id uint64 = 0x123456789abcdef0
	assert.Equal(t, id, mixModeIntoHash(id, false, false))
	assert.NotEqual(t, id, mixModeIntoHash(id, true, false))
	assert.NotEqual(t, mixModeIntoHash(id, true, false), mixModeIntoHash(id, true, true))
}

func TestConditionalComplexityDeduplicatesDuplicateActiveFieldsAndMatchesLegacy(t *testing.T) {
	const opQuery = `query Q($a: Boolean!, $b: Boolean!) {
		user @include(if: $a) {
			id
		}
		user @include(if: $b) {
			name
		}
		__schema {
			queryType { name }
		}
	}`
	doc, rep := astparser.ParseGraphqlDocumentString(opQuery)
	require.False(t, rep.HasErrors())

	tree, err := buildConditionalComplexityTree(&doc, true)
	require.NoError(t, err)

	v, err := astjson.ParseBytes([]byte(`{"a":true,"b":true}`))
	require.NoError(t, err)
	c, err := tree.evaluate(resolve.NewVariablesView(v, nil))
	require.NoError(t, err)

	// When both $a and $b are true, `user` merges into ONE root field with 2 child fields (id, name),
	// and __schema is skipped because ignoreIntrospection is true.
	assert.Equal(t, OperationComplexity{
		Depth:            2,
		TotalFields:      3, // user, id, name
		RootFields:       1, // deduplicated user
		RootFieldAliases: 0,
	}, c)
}

func TestHasActiveDeferDirectiveRespectsAncestorSkipIncludeVisibility(t *testing.T) {
	const opQuery = `subscription S($show: Boolean!, $d: Boolean!) {
		event {
			id
			details @include(if: $show) {
				... @defer(if: $d) {
					bio
				}
			}
		}
	}`
	doc, rep := astparser.ParseGraphqlDocumentString(opQuery)
	require.False(t, rep.HasErrors())

	eval := func(varsJSON string) bool {
		v, err := astjson.ParseBytes([]byte(varsJSON))
		require.NoError(t, err)
		return hasActiveDeferDirective(&doc, resolve.NewVariablesView(v, nil))
	}

	assert.False(t, eval(`{"show":false,"d":true}`), "defer inside hidden selection must not reject subscription")
	assert.False(t, eval(`{"show":true,"d":false}`), "defer with if:false must not reject subscription")
	assert.True(t, eval(`{"show":true,"d":true}`), "visible active defer must reject subscription")
}

func TestNormalizationCacheKeyPreventsQueryOperationNameBoundaryCollision(t *testing.T) {
	kitA := &OperationKit{
		kit: &parseKit{keyGen: xxhash.New()},
		operationProcessor: &OperationProcessor{
			parseKitOptions: &parseKitOptions{enableConditionalPlanning: true},
		},
		parsedOperation: &ParsedOperation{
			Request: GraphQLRequest{
				Query:         "mutation A { a } mutation BA { b } #",
				OperationName: "BA",
			},
		},
	}
	kitB := &OperationKit{
		kit: &parseKit{keyGen: xxhash.New()},
		operationProcessor: &OperationProcessor{
			parseKitOptions: &parseKitOptions{enableConditionalPlanning: true},
		},
		parsedOperation: &ParsedOperation{
			Request: GraphQLRequest{
				Query:         "mutation A { a } mutation BA { b } #B",
				OperationName: "A",
			},
		},
	}

	assert.NotEqual(t, kitA.normalizationCacheKey(nil), kitB.normalizationCacheKey(nil),
		"length-prefixed framing must prevent Query+OperationName boundary collisions")
}

func TestConditionalComplexityPreservesDistinctConcreteFragmentsAndSkipsEmptyCompositeDepth(t *testing.T) {
	t.Run("distinct concrete fragment types sharing response key count separately", func(t *testing.T) {
		const opQuery = `query Q {
			search {
				... on Product {
					value: price
				}
				... on Employee {
					value: salary
				}
			}
		}`
		doc, rep := astparser.ParseGraphqlDocumentString(opQuery)
		require.False(t, rep.HasErrors())

		tree, err := buildConditionalComplexityTree(&doc, true)
		require.NoError(t, err)
		v, err := astjson.ParseBytes([]byte(`{}`))
		require.NoError(t, err)
		c, err := tree.evaluate(resolve.NewVariablesView(v, nil))
		require.NoError(t, err)

		assert.Equal(t, OperationComplexity{
			Depth:            2,
			TotalFields:      3, // search + Product.price + Employee.salary
			RootFields:       1,
			RootFieldAliases: 0,
		}, c)
	})

	t.Run("nested abstract fragments under distinct concrete types remain distinct", func(t *testing.T) {
		const opQuery = `query Q($show: Boolean!) {
			search {
				... on Product {
					... on Node @include(if: $show) {
						id
					}
				}
				... on Employee {
					... on Node @include(if: $show) {
						id
					}
				}
			}
		}`
		doc, rep := astparser.ParseGraphqlDocumentString(opQuery)
		require.False(t, rep.HasErrors())

		tree, err := buildConditionalComplexityTree(&doc, true)
		require.NoError(t, err)
		v, err := astjson.ParseBytes([]byte(`{"show":true}`))
		require.NoError(t, err)
		c, err := tree.evaluate(resolve.NewVariablesView(v, nil))
		require.NoError(t, err)

		assert.Equal(t, OperationComplexity{
			Depth:            2,
			TotalFields:      3, // search + Product>Node.id + Employee>Node.id
			RootFields:       1,
			RootFieldAliases: 0,
		}, c)
	})

	t.Run("composite field with all conditional children inactive does not add child depth", func(t *testing.T) {
		const opQuery = `query Q($showChild: Boolean!) {
			user {
				id
				profile {
					bio @include(if: $showChild)
				}
			}
		}`
		doc, rep := astparser.ParseGraphqlDocumentString(opQuery)
		require.False(t, rep.HasErrors())

		tree, err := buildConditionalComplexityTree(&doc, true)
		require.NoError(t, err)

		vFalse, err := astjson.ParseBytes([]byte(`{"showChild":false}`))
		require.NoError(t, err)
		cFalse, err := tree.evaluate(resolve.NewVariablesView(vFalse, nil))
		require.NoError(t, err)
		assert.Equal(t, 2, cFalse.Depth, "profile with all children inactive must stay at depth 2, not 3")

		vTrue, err := astjson.ParseBytes([]byte(`{"showChild":true}`))
		require.NoError(t, err)
		cTrue, err := tree.evaluate(resolve.NewVariablesView(vTrue, nil))
		require.NoError(t, err)
		assert.Equal(t, 3, cTrue.Depth, "profile with active bio child must reach depth 3")
	})
}
