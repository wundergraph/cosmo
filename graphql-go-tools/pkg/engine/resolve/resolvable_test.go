package resolve

import (
	"bytes"
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func TestPendingLabelEscaping(t *testing.T) {
	var out bytes.Buffer
	r := Resolvable{out: &out}
	r.printPendingEntries(map[int]DeferDescriptor{1: {ID: 1, Label: "one\v\ntwo"}})
	assert.JSONEq(t, `{"data":{},"pending":[{"id":"1","path":[],"label":"one\u000b\ntwo"}]}`,
		`{"data":{}`+out.String()+`}`)
}

func TestResolvable_Resolve(t *testing.T) {
	topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1","name":"user-1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
	res := NewResolvable(nil, ResolvableOptions{})
	ctx := &Context{
		Variables: nil,
	}
	err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
	assert.NoError(t, err)
	assert.NotNil(t, res)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("topProducts"),
				Value: &Array{
					Path: []string{"topProducts"},
					Item: &Object{
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
							{
								Name: []byte("stock"),
								Value: &Integer{
									Path: []string{"stock"},
								},
							},
							{
								Name: []byte("reviews"),
								Value: &Array{
									Path: []string{"reviews"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("body"),
												Value: &String{
													Path: []string{"body"},
												},
											},
											{
												Name: []byte("author"),
												Value: &Object{
													Path: []string{"author"},
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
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
	}

	out := &bytes.Buffer{}
	err = res.Resolve(context.Background(), object, nil, out)
	assert.NoError(t, err)
	assert.Equal(t, `{"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":{"name":"user-1"}},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]}}`, out.String())
}

func TestResolvable_ResolveWithTypeMismatch(t *testing.T) {
	topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1","name":true}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
	res := NewResolvable(nil, ResolvableOptions{})
	ctx := &Context{
		Variables: nil,
	}
	err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
	assert.NoError(t, err)
	assert.NotNil(t, res)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("topProducts"),
				Value: &Array{
					Path: []string{"topProducts"},
					Item: &Object{
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
							{
								Name: []byte("stock"),
								Value: &Integer{
									Path: []string{"stock"},
								},
							},
							{
								Name: []byte("reviews"),
								Value: &Array{
									Path: []string{"reviews"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("body"),
												Value: &String{
													Path: []string{"body"},
												},
											},
											{
												Name: []byte("author"),
												Value: &Object{
													Path:     []string{"author"},
													Nullable: true,
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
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
	}

	out := &bytes.Buffer{}
	err = res.Resolve(context.Background(), object, nil, out)
	assert.NoError(t, err)
	assert.Equal(t, `{"errors":[{"message":"String cannot represent non-string value: \"true\"","path":["topProducts",0,"reviews",0,"author","name"]}],"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":null},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]}}`, out.String())
}

func TestResolvable_ResolveWithErrorBubbleUp(t *testing.T) {
	topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
	res := NewResolvable(nil, ResolvableOptions{})
	ctx := &Context{
		Variables: nil,
	}
	err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
	assert.NoError(t, err)
	assert.NotNil(t, res)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("topProducts"),
				Value: &Array{
					Path: []string{"topProducts"},
					Item: &Object{
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
							{
								Name: []byte("stock"),
								Value: &Integer{
									Path: []string{"stock"},
								},
							},
							{
								Name: []byte("reviews"),
								Value: &Array{
									Path: []string{"reviews"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("body"),
												Value: &String{
													Path: []string{"body"},
												},
											},
											{
												Name: []byte("author"),
												Value: &Object{
													Nullable: true,
													Path:     []string{"author"},
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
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
	}

	out := &bytes.Buffer{}
	err = res.Resolve(context.Background(), object, nil, out)
	assert.NoError(t, err)
	assert.Equal(t, `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.topProducts.reviews.author.name'.","path":["topProducts",0,"reviews",0,"author","name"]}],"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":null},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]}}`, out.String())
}

func TestResolvable_ResolveUnresolvableObject(t *testing.T) {
	// The response shape of the unresolvable object mirrors a plan where the field selections
	// were dropped during rewrites, e.g. { a { field } } where a returns an interface
	// without possible runtime types able to provide the field.
	newObject := func() *Object {
		return &Object{
			Fields: []*Field{
				{
					Name: []byte("a"),
					Value: &Object{
						Nullable:     true,
						Path:         []string{"a"},
						TypeName:     "Node",
						Unresolvable: true,
					},
				},
			},
		}
	}

	expectedOut := `{"errors":[{"message":"Unable to resolve field 'a' of abstract type 'Node': no runtime types are able to provide the requested fields.","path":["a"]}],"data":null}`

	t.Run("data is null", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		err := res.Init(&Context{}, []byte(`{"a":null}`), ast.OperationTypeQuery)
		assert.NoError(t, err)

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), newObject(), nil, out)
		assert.NoError(t, err)
		assert.Equal(t, expectedOut, out.String())
	})

	t.Run("data is present", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		err := res.Init(&Context{}, []byte(`{"a":{"__typename":"Node"}}`), ast.OperationTypeQuery)
		assert.NoError(t, err)

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), newObject(), nil, out)
		assert.NoError(t, err)
		assert.Equal(t, expectedOut, out.String())
	})
}

func TestResolvable_ApolloCompatibilityMode_NonNullability(t *testing.T) {
	t.Run("Non-nullable root field", func(t *testing.T) {
		topProducts := `{"topProducts":null}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("topProducts"),
					Value: &Array{
						Path: []string{"topProducts"},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":null,"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable field Query.topProducts.","path":["topProducts"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
	t.Run("Non-Nullable root field and nested field", func(t *testing.T) {
		topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("topProducts"),
					Value: &Array{
						Path: []string{"topProducts"},
						Item: &Object{
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Path: []string{"name"},
									},
								},
								{
									Name: []byte("stock"),
									Value: &Integer{
										Path: []string{"stock"},
									},
								},
								{
									Name: []byte("reviews"),
									Value: &Array{
										Path: []string{"reviews"},
										Item: &Object{
											Fields: []*Field{
												{
													Name: []byte("body"),
													Value: &String{
														Path: []string{"body"},
													},
												},
												{
													Name: []byte("author"),
													Value: &Object{
														Nullable: true,
														Path:     []string{"author"},
														Fields: []*Field{
															{
																Name: []byte("name"),
																Value: &String{
																	Path: []string{"name"},
																},
															},
														},
														TypeName: "User",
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

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":null},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]},"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable field User.name.","path":["topProducts",0,"reviews",0,"author","name"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
	t.Run("Nullable root field and non-Nullable nested field", func(t *testing.T) {
		topProducts := `{"topProduct":{"name":null}}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("topProduct"),
					Value: &Object{
						Path:     []string{"topProduct"},
						Nullable: true,
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
						},
						TypeName: "Product",
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"topProduct":null},"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable field Product.name.","path":["topProduct","name"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
	t.Run("Non-Nullable sibling field", func(t *testing.T) {
		topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","reviews":[{"author":{"__typename":"User","name":"Bob"},"body":null}]}]}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("topProducts"),
					Value: &Array{
						Path: []string{"topProducts"},
						Item: &Object{
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Path: []string{"name"},
									},
								},
								{
									Name: []byte("reviews"),
									Value: &Array{
										Path: []string{"reviews"},
										Item: &Object{
											Fields: []*Field{
												{
													Name: []byte("author"),
													Value: &Object{
														Path: []string{"author"},
														Fields: []*Field{
															{
																Name: []byte("name"),
																Value: &String{
																	Path: []string{"name"},
																},
															},
														},
														TypeName: "User",
													},
												},
												{
													Name: []byte("body"),
													Value: &String{
														Path: []string{"body"},
													},
												},
											},
											TypeName: "Review",
										},
									},
								},
							},
						},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":null,"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable field Review.body.","path":["topProducts",0,"reviews",0,"body"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
	t.Run("Non-nullable array and array item", func(t *testing.T) {
		topProducts := `{"topProducts":[null]}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("topProducts"),
					Value: &Array{
						Path: []string{"topProducts"},
						Item: &Object{
							TypeName: "Product",
						},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":null,"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable array element of type Product at index 0.","path":["topProducts",0],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
	t.Run("Nullable array and non-nullable array item", func(t *testing.T) {
		topProducts := `{"topProducts":[null]}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("topProducts"),
					Value: &Array{
						Nullable: true,
						Path:     []string{"topProducts"},
						Item: &Object{
							TypeName: "Product",
						},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"topProducts":null},"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable array element of type Product at index 0.","path":["topProducts",0],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
	t.Run("Non-Nullable array, array item, and array item field", func(t *testing.T) {
		topProducts := `{"topProducts":[{"author":{"name":"Name"}},{"author":null}]}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("topProducts"),
					Value: &Array{
						Path: []string{"topProducts"},
						Item: &Object{
							Fields: []*Field{
								{
									Name: []byte("author"),
									Value: &Object{
										Path: []string{"author"},
										Fields: []*Field{
											{
												Name: []byte("name"),
												Value: &String{
													Path: []string{"name"},
												},
											},
										},
										TypeName: "User",
									},
								},
							},
							TypeName: "Product",
						},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":null,"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable field User.author.","path":["topProducts",1,"author"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
}

func TestResolvable_ResolveWithErrorBubbleUpUntilData(t *testing.T) {
	topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1","name":"user-1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
	res := NewResolvable(nil, ResolvableOptions{})
	ctx := &Context{
		Variables: nil,
	}
	err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
	assert.NoError(t, err)
	assert.NotNil(t, res)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("topProducts"),
				Value: &Array{
					Path: []string{"topProducts"},
					Item: &Object{
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
							{
								Name: []byte("stock"),
								Value: &Integer{
									Path: []string{"stock"},
								},
							},
							{
								Name: []byte("reviews"),
								Value: &Array{
									Path: []string{"reviews"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("body"),
												Value: &String{
													Path: []string{"body"},
												},
											},
											{
												Name: []byte("author"),
												Value: &Object{
													Path: []string{"author"},
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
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
	}

	out := &bytes.Buffer{}
	err = res.Resolve(context.Background(), object, nil, out)
	assert.NoError(t, err)
	assert.Equal(t, `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.topProducts.reviews.author.name'.","path":["topProducts",0,"reviews",1,"author","name"]}],"data":null}`, out.String())
}

func TestResolvable_InvalidEnumValues(t *testing.T) {
	t.Run("Invalid enum value", func(t *testing.T) {
		enum := `{"enum":"B"}`
		res := NewResolvable(nil, ResolvableOptions{})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(enum), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("enum"),
					Value: &Enum{
						InaccessibleValues: make([]string, 0),
						Values: []string{
							"A",
						},
						TypeName: "Enum",
						Path:     []string{"enum"},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"errors":[{"message":"Enum \"Enum\" cannot represent value: \"B\"","path":["enum"],"extensions":{"code":"INTERNAL_SERVER_ERROR"}}],"data":null}`, out.String())
	})

	t.Run("Inaccessible enum value", func(t *testing.T) {
		enum := `{"enum":"B"}`
		res := NewResolvable(nil, ResolvableOptions{})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(enum), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("enum"),
					Value: &Enum{
						InaccessibleValues: []string{
							"B",
						},
						Values: []string{
							"A", "B",
						},
						TypeName: "Enum",
						Path:     []string{"enum"},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"errors":[{"message":"Invalid value found for field Query.enum.","path":["enum"],"extensions":{"code":"INVALID_GRAPHQL"}}],"data":null}`, out.String())
	})

	t.Run("Invalid enum value with value completion Apollo compatibility flag", func(t *testing.T) {
		enum := `{"enum":"B"}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(enum), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("enum"),
					Value: &Enum{
						InaccessibleValues: make([]string, 0),
						Values: []string{
							"A",
						},
						TypeName: "Enum",
						Path:     []string{"enum"},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":null,"extensions":{"valueCompletion":[{"message":"Invalid value found for field Query.enum.","path":["enum"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})

	t.Run("Inaccessible enum value with value completion Apollo compatibility flag", func(t *testing.T) {
		enum := `{"enum":"B"}`
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := &Context{
			Variables: nil,
		}
		err := res.Init(ctx, []byte(enum), ast.OperationTypeQuery)
		assert.NoError(t, err)
		assert.NotNil(t, res)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("enum"),
					Value: &Enum{
						InaccessibleValues: []string{
							"B",
						},
						Values: []string{
							"A", "B",
						},
						TypeName: "Enum",
						Path:     []string{"enum"},
					},
				},
			},
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), object, nil, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":null,"extensions":{"valueCompletion":[{"message":"Invalid value found for field Query.enum.","path":["enum"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})
}

func BenchmarkResolvable_Resolve(b *testing.B) {
	topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1","name":"user-1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
	res := NewResolvable(nil, ResolvableOptions{})
	ctx := &Context{
		Variables: nil,
	}
	err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
	assert.NoError(b, err)
	assert.NotNil(b, res)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("topProducts"),
				Value: &Array{
					Path: []string{"topProducts"},
					Item: &Object{
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
							{
								Name: []byte("stock"),
								Value: &Integer{
									Path: []string{"stock"},
								},
							},
							{
								Name: []byte("reviews"),
								Value: &Array{
									Path: []string{"reviews"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("body"),
												Value: &String{
													Path: []string{"body"},
												},
											},
											{
												Name: []byte("author"),
												Value: &Object{
													Path: []string{"author"},
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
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
	}

	out := &bytes.Buffer{}
	expected := []byte(`{"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":{"name":"user-1"}},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]}}`)
	b.SetBytes(int64(len(expected)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		err = res.Resolve(context.Background(), object, nil, out)
		if err != nil {
			b.Fatal(err)
		}
		if !bytes.Equal(expected, out.Bytes()) {
			b.Fatal("not equal")
		}
	}
}

func BenchmarkResolvable_ResolveWithErrorBubbleUp(b *testing.B) {
	topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
	res := NewResolvable(nil, ResolvableOptions{})
	ctx := &Context{
		Variables: nil,
	}
	err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
	assert.NoError(b, err)
	assert.NotNil(b, res)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("topProducts"),
				Value: &Array{
					Path: []string{"topProducts"},
					Item: &Object{
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
							{
								Name: []byte("stock"),
								Value: &Integer{
									Path: []string{"stock"},
								},
							},
							{
								Name: []byte("reviews"),
								Value: &Array{
									Path: []string{"reviews"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("body"),
												Value: &String{
													Path: []string{"body"},
												},
											},
											{
												Name: []byte("author"),
												Value: &Object{
													Nullable: true,
													Path:     []string{"author"},
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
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
	}

	out := &bytes.Buffer{}
	err = res.Resolve(context.Background(), object, nil, out)
	assert.NoError(b, err)
	expected := []byte(`{"errors":[{"message":"Cannot return null for non-nullable field 'Query.topProducts.reviews.author.name'.","path":["topProducts",0,"reviews",0,"author","name"]}],"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":null},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]}}`)
	b.SetBytes(int64(len(expected)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		err = res.Resolve(context.Background(), object, nil, out)
		if err != nil {
			b.Fatal(err)
		}
		if !bytes.Equal(expected, out.Bytes()) {
			b.Fatal("not equal")
		}
	}
}

func TestResolvable_WithTracingNotStarted(t *testing.T) {
	res := NewResolvable(nil, ResolvableOptions{})
	// Do not start a trace with SetTraceStart(), but request it to be output
	ctx := NewContext(context.Background())
	ctx.TracingOptions.Enable = true
	ctx.TracingOptions.IncludeTraceOutputInResponseExtensions = true
	err := res.Init(ctx, []byte(`{"hello": "world"}`), ast.OperationTypeQuery)
	assert.NoError(t, err)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("hello"),
				Value: &String{
					Path: []string{"hello"},
				},
			},
		},
	}
	out := &bytes.Buffer{}
	fetchTree := Sequence()
	err = res.Resolve(ctx.ctx, object, fetchTree, out)

	assert.NoError(t, err)
	assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"trace":{"version":"1","info":null,"fetches":{"kind":"Sequence"}}}}`, out.String())
}

func TestResolveFloat(t *testing.T) {
	t.Run("default behaviour", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		ctx := NewContext(context.Background())
		err := res.Init(ctx, []byte(`{"f":1.0}`), ast.OperationTypeQuery)
		assert.NoError(t, err)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("f"),
					Value: &Float{
						Path: []string{"f"},
					},
				},
			},
		}
		out := &bytes.Buffer{}
		fetchTree := Sequence()
		err = res.Resolve(ctx.ctx, object, fetchTree, out)

		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"f":1.0}}`, out.String())
	})
	t.Run("invalid float", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		ctx := NewContext(context.Background())
		err := res.Init(ctx, []byte(`{"f":false}`), ast.OperationTypeQuery)
		assert.NoError(t, err)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("f"),
					Value: &Float{
						Path: []string{"f"},
					},
				},
			},
		}
		out := &bytes.Buffer{}
		fetchTree := Sequence()
		err = res.Resolve(ctx.ctx, object, fetchTree, out)

		assert.NoError(t, err)
		assert.Equal(t, `{"errors":[{"message":"Float cannot represent non-float value: \"false\"","path":["f"]}],"data":null}`, out.String())
	})
	t.Run("truncate float", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityTruncateFloatValues: true,
		})
		ctx := NewContext(context.Background())
		err := res.Init(ctx, []byte(`{"f":1.0}`), ast.OperationTypeQuery)
		assert.NoError(t, err)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("f"),
					Value: &Float{
						Path: []string{"f"},
					},
				},
			},
		}
		out := &bytes.Buffer{}
		fetchTree := Sequence()
		err = res.Resolve(ctx.ctx, object, fetchTree, out)

		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"f":1}}`, out.String())
	})
	t.Run("truncate float with decimal place", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityTruncateFloatValues: true,
		})
		ctx := NewContext(context.Background())
		err := res.Init(ctx, []byte(`{"f":1.1}`), ast.OperationTypeQuery)
		assert.NoError(t, err)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("f"),
					Value: &Float{
						Path: []string{"f"},
					},
				},
			},
		}
		out := &bytes.Buffer{}
		fetchTree := Sequence()
		err = res.Resolve(ctx.ctx, object, fetchTree, out)

		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"f":1.1}}`, out.String())
	})
}

func TestResolvable_ValueCompletion(t *testing.T) {
	t.Run("nested object", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
		})
		ctx := NewContext(context.Background())
		err := res.Init(ctx, []byte(`{"object":{"hello":"world","__typename":"NotHello"}}`), ast.OperationTypeQuery)
		assert.NoError(t, err)
		object := &Object{
			Fields: []*Field{
				{
					Name: []byte("object"),
					Value: &Object{
						Nullable:      true,
						Path:          []string{"object"},
						TypeName:      "Hello",
						PossibleTypes: map[string]struct{}{"Hello": {}},
						SourceName:    "World",
						Fields: []*Field{
							{
								Name: []byte("hello"),
								Value: &String{
									Path: []string{"hello"},
								},
							},
						},
					},
				},
			},
		}
		out := &bytes.Buffer{}
		fetchTree := Sequence()
		err = res.Resolve(ctx.ctx, object, fetchTree, out)

		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"object":null},"extensions":{"valueCompletion":[{"message":"Invalid __typename found for object at field Query.object.","path":["object"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())

		res.Reset()
		err = res.Init(ctx, []byte(`{"object":{"hello":"world","__typename":"Hello"}}`), ast.OperationTypeQuery)
		assert.NoError(t, err)
		out.Reset()
		err = res.Resolve(ctx.ctx, object, fetchTree, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"object":{"hello":"world"}}}`, out.String())

		res.Reset()
		err = res.Init(ctx, []byte(`{"object":{"hello":"world","__typename":"NotEvenATinyBitHello"}}`), ast.OperationTypeQuery)
		assert.NoError(t, err)
		out.Reset()
		err = res.Resolve(ctx.ctx, object, fetchTree, out)
		assert.NoError(t, err)
		assert.Equal(t, `{"data":{"object":null},"extensions":{"valueCompletion":[{"message":"Invalid __typename found for object at field Query.object.","path":["object"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
	})

	t.Run("complex", func(t *testing.T) {
		respJson := []byte(`{
            "entity": {
                "__typename": "Invalid",
                "id": "book1",
                "name": "Entity1"
            },
            "entities": [
                {
                    "__typename": "Invalid",
                    "id": "book2",
                    "name": "Entity1"
                },
                {
                    "__typename": "Invalid",
                    "id": "book3",
                    "name": "Entity1"
                }
            ],
            "entitiesUnion": [
                {
                    "__typename": "Invalid",
                    "id": "book4",
                    "name": "Entity1"
                },
                {
                    "__typename": "Invalid",
                    "id": "book5",
                    "name": "Entity1"
                }
            ],
            "entitiesInterface": [
                {
                    "__typename": "Invalid",
                    "id": "book6",
                    "name": "Entity1"
                },
                {
                    "__typename": "Invalid",
                    "id": "book7",
                    "name": "Entity1"
                }
            ]
        }`)

		t.Run("nullable", func(t *testing.T) {
			res := NewResolvable(nil, ResolvableOptions{
				ApolloCompatibilityValueCompletionInExtensions: true,
			})
			ctx := NewContext(context.Background())
			err := res.Init(ctx, respJson, ast.OperationTypeQuery)
			assert.NoError(t, err)

			object := &Object{
				Fields: []*Field{
					{
						Name: []byte("entity"),
						Value: &Object{
							Nullable:      true,
							Path:          []string{"entity"},
							TypeName:      "Entity",
							PossibleTypes: map[string]struct{}{"Entity": {}},
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Path: []string{"name"},
									},
								},
							},
						},
					},
					{
						Name: []byte("entities"),
						Value: &Array{
							Nullable: true,
							Path:     []string{"entities"},
							Item: &Object{
								Nullable:      true,
								TypeName:      "Entity",
								PossibleTypes: map[string]struct{}{"Entity": {}},
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Path: []string{"name"},
										},
									},
								},
							},
						},
					},
					{
						Name: []byte("entitiesUnion"),
						Value: &Array{
							Nullable: true,
							Path:     []string{"entities"},
							Item: &Object{
								Nullable:      true,
								TypeName:      "Union",
								PossibleTypes: map[string]struct{}{"Entity": {}},
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Path: []string{"name"},
										},
										OnTypeNames: [][]byte{[]byte("Entity")},
									},
								},
							},
						},
					},
					{
						Name: []byte("entitiesInterface"),
						Value: &Array{
							Nullable: true,
							Path:     []string{"entitiesInterface"},
							Item: &Object{
								Nullable:      true,
								TypeName:      "Interface",
								PossibleTypes: map[string]struct{}{"Entity": {}},
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Path: []string{"name"},
										},
									},
								},
							},
						},
					},
				},
			}
			out := &bytes.Buffer{}
			fetchTree := Sequence()
			err = res.Resolve(ctx.ctx, object, fetchTree, out)

			assert.NoError(t, err)
			assert.Equal(t, `{"data":{"entity":null,"entities":[null,null],"entitiesUnion":[null,null],"entitiesInterface":[null,null]},"extensions":{"valueCompletion":[{"message":"Invalid __typename found for object at field Query.entity.","path":["entity"],"extensions":{"code":"INVALID_GRAPHQL"}},{"message":"Invalid __typename found for object at array element of type Entity at index 0.","path":["entities",0],"extensions":{"code":"INVALID_GRAPHQL"}},{"message":"Invalid __typename found for object at array element of type Entity at index 1.","path":["entities",1],"extensions":{"code":"INVALID_GRAPHQL"}},{"message":"Invalid __typename found for object at array element of type Union at index 0.","path":["entities",0],"extensions":{"code":"INVALID_GRAPHQL"}},{"message":"Invalid __typename found for object at array element of type Union at index 1.","path":["entities",1],"extensions":{"code":"INVALID_GRAPHQL"}},{"message":"Invalid __typename found for object at array element of type Interface at index 0.","path":["entitiesInterface",0],"extensions":{"code":"INVALID_GRAPHQL"}},{"message":"Invalid __typename found for object at array element of type Interface at index 1.","path":["entitiesInterface",1],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
		})

		t.Run("mixed nullability", func(t *testing.T) {
			res := NewResolvable(nil, ResolvableOptions{
				ApolloCompatibilityValueCompletionInExtensions: true,
			})
			ctx := NewContext(context.Background())
			err := res.Init(ctx, respJson, ast.OperationTypeQuery)
			assert.NoError(t, err)

			object := &Object{
				Fields: []*Field{
					{
						Name: []byte("entity"),
						Value: &Object{
							Nullable:      true,
							Path:          []string{"entity"},
							TypeName:      "Entity",
							PossibleTypes: map[string]struct{}{"Entity": {}},
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Path: []string{"name"},
									},
								},
							},
						},
					},
					{
						Name: []byte("entities"),
						Value: &Array{
							Nullable: false,
							Path:     []string{"entities"},
							Item: &Object{
								Nullable:      false,
								TypeName:      "Entity",
								PossibleTypes: map[string]struct{}{"Entity": {}},
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Path: []string{"name"},
										},
									},
								},
							},
						},
					},
					{
						Name: []byte("entitiesUnion"),
						Value: &Array{
							Nullable: true,
							Path:     []string{"entities"},
							Item: &Object{
								Nullable:      true,
								TypeName:      "Union",
								PossibleTypes: map[string]struct{}{"Entity": {}},
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Path: []string{"name"},
										},
										OnTypeNames: [][]byte{[]byte("Entity")},
									},
								},
							},
						},
					},
					{
						Name: []byte("entitiesInterface"),
						Value: &Array{
							Nullable: true,
							Path:     []string{"entitiesInterface"},
							Item: &Object{
								Nullable:      true,
								TypeName:      "Interface",
								PossibleTypes: map[string]struct{}{"Entity": {}},
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Path: []string{"name"},
										},
									},
								},
							},
						},
					},
				},
			}
			out := &bytes.Buffer{}
			fetchTree := Sequence()
			err = res.Resolve(ctx.ctx, object, fetchTree, out)

			assert.NoError(t, err)
			assert.Equal(t, `{"data":null,"extensions":{"valueCompletion":[{"message":"Invalid __typename found for object at field Query.entity.","path":["entity"],"extensions":{"code":"INVALID_GRAPHQL"}},{"message":"Invalid __typename found for object at array element of type Entity at index 0.","path":["entities",0],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`, out.String())
		})
	})
}

func TestResolvable_WithTracing(t *testing.T) {
	topProducts := `{"topProducts":[{"name":"Table","__typename":"Product","upc":"1","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1","name":"user-1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":8},{"name":"Couch","__typename":"Product","upc":"2","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1","name":"user-1"}}],"stock":2},{"name":"Chair","__typename":"Product","upc":"3","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2","name":"user-2"}}],"stock":5}]}`
	res := NewResolvable(nil, ResolvableOptions{})
	background := SetTraceStart(context.Background(), true)
	ctx := NewContext(background)
	ctx.TracingOptions.Enable = true
	ctx.TracingOptions.EnablePredictableDebugTimings = true
	ctx.TracingOptions.IncludeTraceOutputInResponseExtensions = true
	err := res.Init(ctx, []byte(topProducts), ast.OperationTypeQuery)
	assert.NoError(t, err)
	assert.NotNil(t, res)
	object := &Object{
		Fields: []*Field{
			{
				Name: []byte("topProducts"),
				Value: &Array{
					Path: []string{"topProducts"},
					Item: &Object{
						Fields: []*Field{
							{
								Name: []byte("name"),
								Value: &String{
									Path: []string{"name"},
								},
							},
							{
								Name: []byte("stock"),
								Value: &Integer{
									Path: []string{"stock"},
								},
							},
							{
								Name: []byte("reviews"),
								Value: &Array{
									Path: []string{"reviews"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("body"),
												Value: &String{
													Path: []string{"body"},
												},
											},
											{
												Name: []byte("author"),
												Value: &Object{
													Path: []string{"author"},
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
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
	}

	SetParseStats(ctx.ctx, PhaseStats{})
	SetNormalizeStats(ctx.ctx, PhaseStats{})
	SetValidateStats(ctx.ctx, PhaseStats{})
	SetPlannerStats(ctx.ctx, PhaseStats{})

	out := &bytes.Buffer{}
	fetchTree := Sequence()
	err = res.Resolve(ctx.ctx, object, fetchTree, out)

	assert.NoError(t, err)
	assert.Equal(t, `{"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":{"name":"user-1"}},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]},"extensions":{"trace":{"version":"1","info":{"trace_start_time":"","trace_start_unix":0,"parse_stats":{"duration_nanoseconds":5,"duration_pretty":"5ns","duration_since_start_nanoseconds":5,"duration_since_start_pretty":"5ns"},"normalize_stats":{"duration_nanoseconds":5,"duration_pretty":"5ns","duration_since_start_nanoseconds":10,"duration_since_start_pretty":"10ns"},"validate_stats":{"duration_nanoseconds":5,"duration_pretty":"5ns","duration_since_start_nanoseconds":15,"duration_since_start_pretty":"15ns"},"planner_stats":{"duration_nanoseconds":5,"duration_pretty":"5ns","duration_since_start_nanoseconds":20,"duration_since_start_pretty":"20ns"}},"fetches":{"kind":"Sequence"}}}}`, out.String())
}

func TestResolvable_SubgraphExtensions(t *testing.T) {
	helloObject := &Object{
		Fields: []*Field{
			{Name: []byte("hello"), Value: &String{Path: []string{"hello"}}},
		},
	}

	runResolve := func(t *testing.T, opts ResolvableOptions, extensions ...string) string {
		t.Helper()
		res := NewResolvable(nil, opts)
		ctx := &Context{}
		err := res.Init(ctx, []byte(`{"hello":"world"}`), ast.OperationTypeQuery)
		assert.NoError(t, err)

		for _, ext := range extensions {
			res.subgraphExtensions = append(res.subgraphExtensions,
				astjson.MustParse(ext).GetObject())
		}

		out := &bytes.Buffer{}
		err = res.Resolve(context.Background(), helloObject, nil, out)
		assert.NoError(t, err)
		return out.String()
	}

	// runResolveWithSubgraphResponse drives the full loader → resolvable path so
	// the test exercises the same code that runs in production when a subgraph
	// returns an error response.
	runResolveWithSubgraphResponse := func(t *testing.T, opts ResolvableOptions, response string) string {
		t.Helper()
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		ds := mockedDS(t, ctrl, "{}", response)

		fetchTree := Single(&SingleFetch{
			InputTemplate: InputTemplate{
				Segments: []TemplateSegment{
					{Data: []byte(`{}`), SegmentType: StaticSegmentType},
				},
			},
			FetchConfiguration: FetchConfiguration{
				DataSource: ds,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
		})

		ctx := NewContext(context.Background())
		resolvable := NewResolvable(nil, opts)
		err := resolvable.Init(ctx, nil, ast.OperationTypeQuery)
		assert.NoError(t, err)

		loader := &Loader{
			dataBuffer:                     &DataBuffer{data: resolvable.data},
			allowCustomExtensionProperties: true,
			subgraphErrorPropagationMode:   SubgraphErrorPropagationModePassThrough,
			allowedSubgraphErrorFields:     map[string]struct{}{"message": {}},
		}

		err = loader.LoadGraphQLResponseData(ctx, &GraphQLResponse{
			Fetches: fetchTree,
			Data:    helloObject,
		})
		assert.NoError(t, err)

		out := &bytes.Buffer{}
		resolvable.subgraphExtensions = loader.subgraphExtensions
		resolvable.errors = loader.errors
		err = resolvable.Resolve(ctx.ctx, helloObject, fetchTree, out)
		assert.NoError(t, err)
		return out.String()
	}

	t.Run("no subgraph extensions - extensions field omitted", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{})
		assert.Equal(t, `{"data":{"hello":"world"}}`, out)
	})

	t.Run("forwards subgraph extension when no allow-list configured", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{}, `{"myExtension":"myValue"}`)
		assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"myExtension":"myValue"}}`, out)
	})

	t.Run("forwards nested extension values verbatim", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{},
			`{"myOtherExtension":{"nested":[{"value":"nestedValue"},{"value":"nestedValue2"}]}}`)
		assert.Equal(t,
			`{"data":{"hello":"world"},"extensions":{"myOtherExtension":{"nested":[{"value":"nestedValue"},{"value":"nestedValue2"}]}}}`,
			out)
	})

	t.Run("filters out keys not in AllowedSubgraphExtensions", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{
			AllowedSubgraphExtensions: map[string]struct{}{"allowed": {}},
		}, `{"allowed":"yes","blocked":"no"}`)
		assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"allowed":"yes"}}`, out)
	})

	t.Run("nil AllowedSubgraphExtensions allows everything", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{}, `{"a":"1","b":"2"}`)
		// the iteration order over the validated extensions map is non-deterministic,
		// so compare the JSON shape rather than the byte string
		assert.JSONEq(t, `{"data":{"hello":"world"},"extensions":{"a":"1","b":"2"}}`, out)
	})

	t.Run("empty AllowedSubgraphExtensions allows everything", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{
			AllowedSubgraphExtensions: map[string]struct{}{},
		}, `{"foo":"bar"}`)

		assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"foo":"bar"}}`, out)
	})

	t.Run("first-write algorithm: first subgraph wins on duplicate keys", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{
			ExtensionForwardingAlgorithm: ExtensionForwardingAlgorithmFirstWrite,
		}, `{"shared":"first"}`, `{"shared":"second"}`)
		assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"shared":"first"}}`, out)
	})

	t.Run("last-write algorithm: last subgraph wins on duplicate keys", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{
			ExtensionForwardingAlgorithm: ExtensionForwardingAlgorithmLastWrite,
		}, `{"shared":"first"}`, `{"shared":"second"}`)
		assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"shared":"second"}}`, out)
	})

	t.Run("invalid algorithm value defaults to first-write", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{
			ExtensionForwardingAlgorithm: ExtensionForwardingAlgorithm("nonsense"),
		}, `{"shared":"first"}`, `{"shared":"second"}`)
		assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"shared":"first"}}`, out)
	})

	t.Run("default algorithm (empty string) is first-write", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{},
			`{"shared":"first"}`, `{"shared":"second"}`)
		assert.Equal(t, `{"data":{"hello":"world"},"extensions":{"shared":"first"}}`, out)
	})

	t.Run("No extensions written when no allowed extensions match", func(t *testing.T) {
		out := runResolve(t, ResolvableOptions{
			AllowedSubgraphExtensions: map[string]struct{}{"not-included": {}},
		}, `{"allowed":"yes","blocked":"no"}`)
		assert.Equal(t, `{"data":{"hello":"world"}}`, out)
	})

	t.Run("preserves extensions already written by other producers", func(t *testing.T) {
		// Tracing extension is written first; a subgraph that tries to write the
		// "trace" key must be filtered out so the real trace isn't replaced.
		res := NewResolvable(nil, ResolvableOptions{})
		background := SetTraceStart(context.Background(), true)
		ctx := NewContext(background)
		ctx.TracingOptions.Enable = true
		ctx.TracingOptions.EnablePredictableDebugTimings = true
		ctx.TracingOptions.IncludeTraceOutputInResponseExtensions = true
		err := res.Init(ctx, []byte(`{"hello":"world"}`), ast.OperationTypeQuery)
		assert.NoError(t, err)

		res.subgraphExtensions = append(res.subgraphExtensions,
			astjson.MustParse(`{"trace":"replacement","other":"value"}`).GetObject())

		SetParseStats(ctx.ctx, PhaseStats{})
		SetNormalizeStats(ctx.ctx, PhaseStats{})
		SetValidateStats(ctx.ctx, PhaseStats{})
		SetPlannerStats(ctx.ctx, PhaseStats{})

		out := &bytes.Buffer{}
		err = res.Resolve(ctx.ctx, helloObject, Sequence(), out)
		assert.NoError(t, err)
		s := out.String()
		// tracing extension is preserved as a structured object
		assert.Contains(t, s, `"trace":{"version":"1"`)
		// subgraph string did not override the tracing extension
		assert.NotContains(t, s, `"trace":"replacement"`)
		// non-conflicting subgraph key is forwarded
		assert.Contains(t, s, `"other":"value"`)
	})

	t.Run("captures extensions when subgraph response carries errors and null data", func(t *testing.T) {
		out := runResolveWithSubgraphResponse(t, ResolvableOptions{},
			`{"data":null,"errors":[{"message":"boom"}],"extensions":{"foo":"bar"}}`)
		assert.Equal(t,
			`{"errors":[{"message":"boom"}],"data":null,"extensions":{"foo":"bar"}}`,
			out)
	})
}

func TestExtensionForwardingAlgorithm_isValid(t *testing.T) {
	assert.True(t, ExtensionForwardingAlgorithmFirstWrite.isValid())
	assert.True(t, ExtensionForwardingAlgorithmLastWrite.isValid())
	assert.False(t, ExtensionForwardingAlgorithm("").isValid())
	assert.False(t, ExtensionForwardingAlgorithm("nonsense").isValid())
}

func TestMapExtensionForwardingAlgorithm(t *testing.T) {
	assert.Equal(t, ExtensionForwardingAlgorithmFirstWrite, MapExtensionForwardingAlgorithm("first_write"))
	assert.Equal(t, ExtensionForwardingAlgorithmLastWrite, MapExtensionForwardingAlgorithm("last_write"))
	// unknown values fall back to first_write
	assert.Equal(t, ExtensionForwardingAlgorithmFirstWrite, MapExtensionForwardingAlgorithm(""))
	assert.Equal(t, ExtensionForwardingAlgorithmFirstWrite, MapExtensionForwardingAlgorithm("nonsense"))
}
