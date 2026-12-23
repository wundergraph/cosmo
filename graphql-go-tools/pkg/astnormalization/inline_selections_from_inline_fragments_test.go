package astnormalization

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestResolveInlineFragments(t *testing.T) {
	t.Run("simple", func(t *testing.T) {
		run(t, inlineSelectionsFromInlineFragments, testDefinition, `
					query conflictingBecauseAlias {
						dog {
							... {
								name
							}
							... on Dog {
								nickname
							}
							... {
								... {
									doubleNested
									... on Dog {
										nestedDogName
									}
								}
							}
							extra { string }
							extra { string: noString }
						}
					}`,
			`
					query conflictingBecauseAlias {
						dog {
							name
							nickname
							doubleNested
							nestedDogName
							extra { string }
							extra { string: noString }
						}
					}`)
	})
	t.Run("with interface type", func(t *testing.T) {
		run(t, inlineSelectionsFromInlineFragments, testDefinition, `
					query conflictingBecauseAlias {
						dog {
							... on Pet {
								name
							}
						}
					}`,
			`
					query conflictingBecauseAlias {
						dog {
							name
						}
					}`)
	})

	t.Run("with nested non compatible fragments", func(t *testing.T) {
		run(t, inlineSelectionsFromInlineFragments, testDefinition, `
					{
						dog {
							... on Pet {
								... on Cat {
									meowVolume
								}
							}
						}
					}`,
			`
					{
						dog {
							... on Pet {
								... on Cat {
									meowVolume
								}
							}
						}
					}`)
	})

	t.Run("with nested compatible fragments", func(t *testing.T) {
		run(t, inlineSelectionsFromInlineFragments, testDefinition, `
					{
						dog {
							... on Pet {
								... on Dog {
									name
								}
							}
						}
					}`,
			`
					{
						dog {
							name
						}
					}`)
	})

	t.Run("with internal defer", func(t *testing.T) {
		run(t, inlineSelectionsFromInlineFragments, testDefinition, `
					query pet {
						pet {
							... on Dog {
								name @__defer_internal(id: 1)
								nickname @__defer_internal(id: 1)
								... {
									barkVolume @__defer_internal(id: 2, parentDeferId: 1)
								}
							}
							... on Dog {
								... {
									extra @__defer_internal(id: 3) {	
										noString @__defer_internal(id: 3)
									}
								}
								... {
									extra @__defer_internal(id: 4) {	
										string @__defer_internal(id: 4)
										noString @__defer_internal(id: 4)
									}
								}
							}
							... on Cat {
								name @__defer_internal(id: 5)
								meowVolume @__defer_internal(id: 5)
							}
						}
					}`,
			`
					query pet {
						pet {
							... on Dog {
								name @__defer_internal(id: 1)
								nickname @__defer_internal(id: 1)
								barkVolume @__defer_internal(id: 2, parentDeferId: 1)
							}
							... on Dog {
								extra @__defer_internal(id: 3) {	
									noString @__defer_internal(id: 3)
								}
								extra @__defer_internal(id: 4) {	
									string @__defer_internal(id: 4)
									noString @__defer_internal(id: 4)
								}
							}
							... on Cat {
								name @__defer_internal(id: 5)
								meowVolume @__defer_internal(id: 5)
							}
						}
					}`)
	})

	t.Run("without selection set", func(t *testing.T) {
		definition := unsafeparser.ParseGraphqlDocumentString(testDefinition)
		require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&definition))

		// A valid operation with one inline fragment directly in the query.
		operation := unsafeparser.ParseGraphqlDocumentString(`{ ... on Query { __typename } }`)
		fragment := &operation.InlineFragments[0]

		// Mark the fragment as having no selection set, leaving `{ ... on Query }`.
		// The parser rejects that operation, so the document is edited directly.
		// The fragment still references `{ __typename }`, which must not be read
		// when HasSelections is false.
		fragment.HasSelections = false

		report := operationreport.Report{}
		walker := astvisitor.NewWalker(48)
		inlineSelectionsFromInlineFragments(&walker)
		walker.Walk(&operation, &definition, &report)
		require.False(t, report.HasErrors())

		// The fragment is skipped and stays in place.
		got, err := astprinter.PrintString(&operation)
		require.NoError(t, err)
		assert.Equal(t, "{... on Query }", got)
	})
}
