package postprocess

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestDataSourceInput_Process(t *testing.T) {
	pre := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			RawFetches: []*resolve.FetchItem{
				{
					Fetch: &resolve.SingleFetch{
						FetchConfiguration: resolve.FetchConfiguration{
							Input:      `{"method":"POST","url":"http://localhost:4001/$$0$$","body":{"query":"{me {id username __typename}}"}}`,
							DataSource: nil,
							Variables: []resolve.Variable{
								&resolve.HeaderVariable{
									Path: []string{"Authorization"},
								},
							},
							PostProcessing: resolve.PostProcessingConfiguration{
								SelectResponseDataPath:   []string{"data"},
								SelectResponseErrorsPath: []string{"errors"},
							},
						},
					},
				},
				resolve.FetchItemWithPath(&resolve.SingleFetch{
					FetchConfiguration: resolve.FetchConfiguration{
						Input: `{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[$$0$$]}}}`,
						Variables: resolve.NewVariables(
							&resolve.ResolvableObjectVariable{
								Renderer: resolve.NewGraphQLVariableResolveRenderer(&resolve.Object{
									Nullable: false,
									Fields: []*resolve.Field{
										{
											Name: []byte("__typename"),
											Value: &resolve.String{
												Path:     []string{"__typename"},
												Nullable: false,
											},
										},
										{
											Name: []byte("id"),
											Value: &resolve.String{
												Path:     []string{"id"},
												Nullable: false,
											},
										},
									},
								}),
							},
						),
						DataSource: nil,
						PostProcessing: resolve.PostProcessingConfiguration{
							SelectResponseDataPath:   []string{"data", "_entities"},
							SelectResponseErrorsPath: []string{"errors"},
						},
						SetTemplateOutputToNullOnVariableNull: true,
					},
				}, "me", resolve.ObjectPath("me")),
				resolve.FetchItemWithPath(&resolve.SingleFetch{
					FetchConfiguration: resolve.FetchConfiguration{
						Input:      `{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[$$0$$]}}}`,
						DataSource: nil,
						Variables: resolve.NewVariables(
							&resolve.ResolvableObjectVariable{
								Renderer: resolve.NewGraphQLVariableResolveRenderer(&resolve.Object{
									Nullable: false,
									Fields: []*resolve.Field{
										{
											Name: []byte("__typename"),
											Value: &resolve.String{
												Path:     []string{"__typename"},
												Nullable: false,
											},
										},
										{
											Name: []byte("upc"),
											Value: &resolve.String{
												Path:     []string{"upc"},
												Nullable: false,
											},
										},
									},
								}),
							},
						),
						PostProcessing: resolve.PostProcessingConfiguration{
							SelectResponseDataPath:   []string{"data", "_entities"},
							SelectResponseErrorsPath: []string{"errors"},
						},
						SetTemplateOutputToNullOnVariableNull: true,
					},
				}, "me.reviews.@.product", resolve.ObjectPath("me"), resolve.ArrayPath("reviews"), resolve.ObjectPath("product")),
			},
			Data: &resolve.Object{
				Fields: []*resolve.Field{
					{
						Name: []byte("me"),
						Value: &resolve.Object{
							Path:     []string{"me"},
							Nullable: true,
							Fields: []*resolve.Field{
								{
									Name: []byte("id"),
									Value: &resolve.String{
										Path: []string{"id"},
									},
								},
								{
									Name: []byte("username"),
									Value: &resolve.String{
										Path: []string{"username"},
									},
								},
								{
									Name: []byte("reviews"),
									Value: &resolve.Array{
										Path:     []string{"reviews"},
										Nullable: true,
										Item: &resolve.Object{
											Nullable: true,
											Fields: []*resolve.Field{
												{
													Name: []byte("body"),
													Value: &resolve.String{
														Path: []string{"body"},
													},
												},
												{
													Name: []byte("product"),
													Value: &resolve.Object{
														Path: []string{"product"},
														Fields: []*resolve.Field{
															{
																Name: []byte("name"),
																Value: &resolve.String{
																	Path: []string{"name"},
																},
															},
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	expected := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			Fetches: resolve.Sequence(
				resolve.Single(&resolve.SingleFetch{
					InputTemplate: resolve.InputTemplate{
						Segments: []resolve.TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://localhost:4001/`),
								SegmentType: resolve.StaticSegmentType,
							},
							{
								SegmentType:        resolve.VariableSegmentType,
								VariableKind:       resolve.HeaderVariableKind,
								VariableSourcePath: []string{"Authorization"},
							},
							{
								Data:        []byte(`","body":{"query":"{me {id username __typename}}"}}`),
								SegmentType: resolve.StaticSegmentType,
							},
						},
					},
					FetchConfiguration: resolve.FetchConfiguration{
						DataSource: nil,
						PostProcessing: resolve.PostProcessingConfiguration{
							SelectResponseDataPath:   []string{"data"},
							SelectResponseErrorsPath: []string{"errors"},
						},
					},
				}),
				resolve.SingleWithPath(&resolve.SingleFetch{
					InputTemplate: resolve.InputTemplate{
						Segments: []resolve.TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[`),
								SegmentType: resolve.StaticSegmentType,
							},

							{
								SegmentType:  resolve.VariableSegmentType,
								VariableKind: resolve.ResolvableObjectVariableKind,
								Renderer: resolve.NewGraphQLVariableResolveRenderer(&resolve.Object{
									Nullable: false,
									Fields: []*resolve.Field{
										{
											Name: []byte("__typename"),
											Value: &resolve.String{
												Path:     []string{"__typename"},
												Nullable: false,
											},
										},
										{
											Name: []byte("id"),
											Value: &resolve.String{
												Path:     []string{"id"},
												Nullable: false,
											},
										},
									},
								}),
							},
							{
								SegmentType: resolve.StaticSegmentType,
								Data:        []byte(`]}}}`),
							},
						},
						SetTemplateOutputToNullOnVariableNull: true,
					},
					FetchConfiguration: resolve.FetchConfiguration{
						DataSource: nil,
						PostProcessing: resolve.PostProcessingConfiguration{
							SelectResponseDataPath:   []string{"data", "_entities"},
							SelectResponseErrorsPath: []string{"errors"},
						},
					},
				}, "me", resolve.ObjectPath("me")),
				resolve.SingleWithPath(&resolve.SingleFetch{
					InputTemplate: resolve.InputTemplate{
						Segments: []resolve.TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[`),
								SegmentType: resolve.StaticSegmentType,
							},

							{
								SegmentType:  resolve.VariableSegmentType,
								VariableKind: resolve.ResolvableObjectVariableKind,
								Renderer: resolve.NewGraphQLVariableResolveRenderer(&resolve.Object{
									Nullable: false,
									Fields: []*resolve.Field{
										{
											Name: []byte("__typename"),
											Value: &resolve.String{
												Path:     []string{"__typename"},
												Nullable: false,
											},
										},
										{
											Name: []byte("upc"),
											Value: &resolve.String{
												Path:     []string{"upc"},
												Nullable: false,
											},
										},
									},
								}),
							},
							{
								SegmentType: resolve.StaticSegmentType,
								Data:        []byte(`]}}}`),
							},
						},
						SetTemplateOutputToNullOnVariableNull: true,
					},
					FetchConfiguration: resolve.FetchConfiguration{
						PostProcessing: resolve.PostProcessingConfiguration{
							SelectResponseDataPath:   []string{"data", "_entities"},
							SelectResponseErrorsPath: []string{"errors"},
						},
					},
				}, "me.reviews.@.product", resolve.ObjectPath("me"), resolve.ArrayPath("reviews"), resolve.ObjectPath("product")),
			),
			Data: &resolve.Object{
				Fields: []*resolve.Field{
					{
						Name: []byte("me"),
						Value: &resolve.Object{
							Path:     []string{"me"},
							Nullable: true,
							Fields: []*resolve.Field{
								{
									Name: []byte("id"),
									Value: &resolve.String{
										Path: []string{"id"},
									},
								},
								{
									Name: []byte("username"),
									Value: &resolve.String{
										Path: []string{"username"},
									},
								},
								{
									Name: []byte("reviews"),
									Value: &resolve.Array{
										Path:     []string{"reviews"},
										Nullable: true,
										Item: &resolve.Object{
											Nullable: true,
											Fields: []*resolve.Field{
												{
													Name: []byte("body"),
													Value: &resolve.String{
														Path: []string{"body"},
													},
												},
												{
													Name: []byte("product"),
													Value: &resolve.Object{
														Path: []string{"product"},
														Fields: []*resolve.Field{
															{
																Name: []byte("name"),
																Value: &resolve.String{
																	Path: []string{"name"},
																},
															},
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	processor := NewProcessor(
		DisableMergeFields(),
		DisableDeduplicateSingleFetches(),
		DisableCreateConcreteSingleFetchTypes(),
		DisableCreateParallelNodes(),
		DisableAddMissingNestedDependencies(),
	)
	processor.Process(pre)

	assert.Equal(t, expected, pre)
	if t.Failed() {
		actualBytes, _ := json.MarshalIndent(pre, "", "  ")
		expectedBytes, _ := json.MarshalIndent(expected, "", "  ")
		if string(expectedBytes) != string(actualBytes) {
			assert.Equal(t, string(expectedBytes), string(actualBytes))
			t.Error(cmp.Diff(string(expectedBytes), string(actualBytes)))
		}
	}
}

func TestDataSourceInput_ProcessTrigger(t *testing.T) {
	pre := &plan.SubscriptionResponsePlan{
		Response: &resolve.GraphQLSubscription{
			Trigger: resolve.GraphQLSubscriptionTrigger{
				Input: []byte(`{"method":"POST","url":"http://localhost:4001/$$0$$","body":{"query":"{me {id username __typename}}"}}`),
				Variables: []resolve.Variable{
					&resolve.HeaderVariable{
						Path: []string{"Authorization"},
					},
				},
				PostProcessing: resolve.PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
			Response: &resolve.GraphQLResponse{
				RawFetches: []*resolve.FetchItem{
					{
						Fetch: &resolve.SingleFetch{
							FetchConfiguration: resolve.FetchConfiguration{
								Input:      `{"method":"POST","url":"http://localhost:4001/$$0$$","body":{"query":"{me {id username __typename}}"}}`,
								DataSource: nil,
								Variables: []resolve.Variable{
									&resolve.HeaderVariable{
										Path: []string{"Authorization"},
									},
								},
								PostProcessing: resolve.PostProcessingConfiguration{
									SelectResponseDataPath:   []string{"data"},
									SelectResponseErrorsPath: []string{"errors"},
								},
							},
						},
					},
				},
				Data: &resolve.Object{},
			},
		},
	}

	expected := &plan.SubscriptionResponsePlan{
		Response: &resolve.GraphQLSubscription{
			Trigger: resolve.GraphQLSubscriptionTrigger{
				InputTemplate: resolve.InputTemplate{
					Segments: []resolve.TemplateSegment{
						{
							Data:        []byte(`{"method":"POST","url":"http://localhost:4001/`),
							SegmentType: resolve.StaticSegmentType,
						},
						{
							SegmentType:        resolve.VariableSegmentType,
							VariableKind:       resolve.HeaderVariableKind,
							VariableSourcePath: []string{"Authorization"},
						},
						{
							Data:        []byte(`","body":{"query":"{me {id username __typename}}"}}`),
							SegmentType: resolve.StaticSegmentType,
						},
					},
				},
				PostProcessing: resolve.PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
			Response: &resolve.GraphQLResponse{
				Fetches: resolve.Sequence(
					resolve.Single(&resolve.SingleFetch{
						InputTemplate: resolve.InputTemplate{
							Segments: []resolve.TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4001/`),
									SegmentType: resolve.StaticSegmentType,
								},
								{
									SegmentType:        resolve.VariableSegmentType,
									VariableKind:       resolve.HeaderVariableKind,
									VariableSourcePath: []string{"Authorization"},
								},
								{
									Data:        []byte(`","body":{"query":"{me {id username __typename}}"}}`),
									SegmentType: resolve.StaticSegmentType,
								},
							},
						},
						FetchConfiguration: resolve.FetchConfiguration{
							PostProcessing: resolve.PostProcessingConfiguration{
								SelectResponseDataPath:   []string{"data"},
								SelectResponseErrorsPath: []string{"errors"},
							},
						},
					}),
				),
				Data: &resolve.Object{},
			},
		},
	}

	processor := NewProcessor(
		DisableMergeFields(),
		DisableDeduplicateSingleFetches(),
		DisableCreateConcreteSingleFetchTypes(),
		DisableAddMissingNestedDependencies(),
	)
	processor.Process(pre)

	if !assert.Equal(t, expected, pre) {
		actualBytes, _ := json.MarshalIndent(pre, "", "  ")
		expectedBytes, _ := json.MarshalIndent(expected, "", "  ")

		if string(expectedBytes) != string(actualBytes) {
			assert.Equal(t, string(expectedBytes), string(actualBytes))
			t.Error(cmp.Diff(string(expectedBytes), string(actualBytes)))
		}
	}
}

func TestResolveInputTemplateStorage(t *testing.T) {
	variables := resolve.NewVariables(
		&resolve.HeaderVariable{Path: []string{"X-First"}},
		&resolve.HeaderVariable{Path: []string{"X-Second"}},
	)
	static := func(value string) resolve.TemplateSegment {
		return resolve.TemplateSegment{SegmentType: resolve.StaticSegmentType, Data: []byte(value)}
	}
	first, second := variables[0].TemplateSegment(), variables[1].TemplateSegment()
	const input = `a$$1$$$$0$$β$$1$$end`
	want := []resolve.TemplateSegment{
		static("prefix"), static("a"), second, static(""), first, static("β"), second, static("end"),
	}

	for _, capacity := range []int{1, 7, 8, 12} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			segments := make([]resolve.TemplateSegment, 1, capacity)
			segments[0] = static("prefix")
			template := resolve.InputTemplate{Segments: segments, SetTemplateOutputToNullOnVariableNull: true}
			resolveInputTemplate(variables, input, &template)
			require.True(t, template.SetTemplateOutputToNullOnVariableNull)
			require.Equal(t, want, template.Segments)
			require.Equal(t, max(len(want), capacity), cap(template.Segments))
			if capacity >= len(want) {
				require.Same(t, &segments[0], &template.Segments[0])
			}
			for _, segment := range template.Segments[1:] {
				if segment.SegmentType == resolve.StaticSegmentType {
					require.Equal(t, len(segment.Data), cap(segment.Data))
				}
			}
			extra := append(template.Segments[1].Data, '!')
			require.Equal(t, []byte("a!"), extra)
			require.Equal(t, want, template.Segments)
		})
	}

	t.Run("variables at both ends", func(t *testing.T) {
		var template resolve.InputTemplate
		resolveInputTemplate(variables, "$$0$$$$1$$", &template)
		require.Equal(t, []resolve.TemplateSegment{static(""), first, static(""), second, static("")}, template.Segments)
	})

	t.Run("one segment array and one byte buffer", func(t *testing.T) {
		var template resolve.InputTemplate
		allocations := testing.AllocsPerRun(100, func() {
			template = resolve.InputTemplate{}
			resolveInputTemplate(variables, input, &template)
		})
		require.Equal(t, want[1:], template.Segments)
		require.Equal(t, 2.0, allocations)
	})
}

func TestResolveInputTemplateOwnership(t *testing.T) {
	var doc ast.Document
	doc.Input.ResetInputString(`{"name":"$$0$$","tag":"$$1$$"}`)
	variables := resolve.NewVariables(
		&resolve.HeaderVariable{Path: []string{"X-Name"}},
		&resolve.HeaderVariable{Path: []string{"X-Tag"}},
	)
	var template resolve.InputTemplate
	resolveInputTemplate(variables, ast.ByteSlice(doc.Input.RawBytes).String(), &template)
	clear(doc.Input.RawBytes)

	ctx := resolve.NewContext(t.Context())
	ctx.Request.Header = http.Header{"X-Name": {"Sue"}, "X-Tag": {"blue"}}
	var out bytes.Buffer
	require.NoError(t, template.Render(ctx, nil, &out))
	require.Equal(t, `{"name":"Sue","tag":"blue"}`, out.String())
}

func TestResolveInputTemplateSize(t *testing.T) {
	for _, tc := range []struct {
		input                 string
		segments, staticBytes int
	}{
		{"$$0$$", 3, 0},
		{"a$$12$$$$0$$β$$123$$end", 7, 6},
		{"$$10$$price: $$1$$", 5, 7},
	} {
		count, size := inputTemplateSize(tc.input)
		require.Equal(t, tc.segments, count, tc.input)
		require.Equal(t, tc.staticBytes, size, tc.input)
	}
}
