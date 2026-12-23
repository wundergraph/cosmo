package resolve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/testing/flags"
)

type _fakeDataSource struct {
	t                 TestingTB
	input             []byte
	data              []byte
	artificialLatency time.Duration
}

// checkInput reports an input mismatch and returns an error. It must not FailNow:
// Load is called from loader goroutines, not the test goroutine,
// so the error is propagated through ResolveGraphQLResponse.
func (f *_fakeDataSource) checkInput(input []byte) error {
	if f.input != nil && !bytes.Equal(f.input, input) {
		assert.Equal(f.t, string(f.input), string(input), "input mismatch")
		return fmt.Errorf("fake data source: input mismatch: want %q, got %q", f.input, input)
	}
	return nil
}

func (f *_fakeDataSource) Load(ctx context.Context, headers http.Header, input []byte) (data []byte, err error) {
	if f.artificialLatency != 0 {
		time.Sleep(f.artificialLatency)
	}
	if err := f.checkInput(input); err != nil {
		return nil, err
	}
	return f.data, nil
}

func (f *_fakeDataSource) LoadWithFiles(ctx context.Context, headers http.Header, input []byte, files []*httpclient.FileUpload) (data []byte, err error) {
	if f.artificialLatency != 0 {
		time.Sleep(f.artificialLatency)
	}
	if err := f.checkInput(input); err != nil {
		return nil, err
	}
	return f.data, nil
}

func FakeDataSource(data string) *_fakeDataSource {
	return &_fakeDataSource{
		data: []byte(data),
	}
}

func fakeDataSourceWithInputCheck(t TestingTB, input []byte, data []byte) *_fakeDataSource {
	return &_fakeDataSource{
		t:     t,
		input: input,
		data:  data,
	}
}

type blockingDataSource struct {
	data        []byte
	ready       chan struct{}
	release     chan struct{}
	readyOnce   sync.Once
	releaseOnce sync.Once
}

func newBlockingDataSource(data []byte) *blockingDataSource {
	return &blockingDataSource{
		data:    data,
		ready:   make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (f *blockingDataSource) waitForRelease() {
	f.readyOnce.Do(func() {
		close(f.ready)
	})
	<-f.release
}

func (f *blockingDataSource) Load(ctx context.Context, headers http.Header, input []byte) (data []byte, err error) {
	f.waitForRelease()
	return f.data, nil
}

func (f *blockingDataSource) LoadWithFiles(ctx context.Context, headers http.Header, input []byte, files []*httpclient.FileUpload) (data []byte, err error) {
	f.waitForRelease()
	return f.data, nil
}

func (f *blockingDataSource) Ready() <-chan struct{} {
	return f.ready
}

func (f *blockingDataSource) Release() {
	f.releaseOnce.Do(func() {
		close(f.release)
	})
}

type blockingWriter struct {
	buf         bytes.Buffer
	ready       chan struct{}
	release     chan struct{}
	readyOnce   sync.Once
	releaseOnce sync.Once
}

func newBlockingWriter() *blockingWriter {
	return &blockingWriter{
		ready:   make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.readyOnce.Do(func() {
		close(w.ready)
	})
	<-w.release
	return w.buf.Write(p)
}

func (w *blockingWriter) Ready() <-chan struct{} {
	return w.ready
}

func (w *blockingWriter) Release() {
	w.releaseOnce.Do(func() {
		close(w.release)
	})
}

func (w *blockingWriter) String() string {
	return w.buf.String()
}

// waitForFollowerCount polls until a flight has at least count followers registered.
func waitForFollowerCount(t *testing.T, r *Resolver, count int32) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		if r.inboundRequestSingleFlight.maxFollowers() >= int(count) {
			return
		}
		select {
		case <-deadline:
			t.Fatal("timeout waiting for followers to enter singleflight")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

type TestErrorWriter struct {
}

func (t *TestErrorWriter) WriteError(ctx *Context, err error, res *GraphQLResponse, w io.Writer) {
	_, err = fmt.Fprintf(w, `{"errors":[{"message":"%s"}],"data":null}`, err.Error())
	if err != nil {
		panic(err)
	}
	err = w.(*SubscriptionRecorder).Flush()
	if err != nil {
		panic(err)
	}
}

var subscriptionHeartbeatInterval = 100 * time.Millisecond

func newResolver(ctx context.Context) *Resolver {
	return New(ctx, ResolverOptions{
		MaxConcurrency:                1024,
		Debug:                         false,
		PropagateSubgraphErrors:       true,
		PropagateSubgraphStatusCodes:  true,
		AsyncErrorWriter:              &TestErrorWriter{},
		SubscriptionHeartbeatInterval: subscriptionHeartbeatInterval,
	})
}

type customResolver struct{}

func (customResolver) Resolve(_ *Context, value []byte) ([]byte, error) {
	return value, nil
}

type customErrResolve struct{}

func (customErrResolve) Resolve(_ *Context, value []byte) ([]byte, error) {
	return nil, errors.New("custom error")
}

func TestResolver_ConcurrencyGetters(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r := New(ctx, ResolverOptions{
		MaxConcurrency:   4,
		AsyncErrorWriter: &TestErrorWriter{},
	})

	require.Equal(t, 4, r.MaxConcurrentResolves())
	require.Equal(t, 0, r.InflightResolves())

	<-r.maxConcurrency
	<-r.maxConcurrency
	require.Equal(t, 2, r.InflightResolves())
	require.Equal(t, 4, r.MaxConcurrentResolves())

	r.maxConcurrency <- struct{}{}
	require.Equal(t, 1, r.InflightResolves())

	r.maxConcurrency <- struct{}{}
	require.Equal(t, 0, r.InflightResolves())
}

func TestResolver_ResolveNode(t *testing.T) {
	testFn := func(enableSingleFlight bool, fn func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newResolver(rCtx)
		response, ctx, expectedOutput := fn(t, ctrl)
		if t.Skipped() {
			return func(t *testing.T) {}
		}

		if response.Info == nil {
			response.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		return func(t *testing.T) {
			buf := &bytes.Buffer{}
			_, err := r.ResolveGraphQLResponse(&ctx, response, nil, buf)
			assert.NoError(t, err)
			assert.Equal(t, expectedOutput, buf.String())
			ctrl.Finish()
		}
	}

	testGraphQLErrFn := func(fn func(t *testing.T, r *Resolver, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedErr string)) func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		c, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newResolver(c)
		response, ctx, expectedErr := fn(t, r, ctrl)

		if response.Info == nil {
			response.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		return func(t *testing.T) {
			t.Helper()
			buf := &bytes.Buffer{}
			_, err := r.ResolveGraphQLResponse(&ctx, response, nil, buf)
			assert.NoError(t, err)
			assert.Equal(t, expectedErr, buf.String())
			ctrl.Finish()
		}
	}

	t.Run("Nullable empty object", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Data: &Object{
				Nullable: true,
			},
		}, *NewContext(context.Background()), `{"data":{}}`
	}))
	t.Run("empty object", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Data: &Object{},
		}, *NewContext(context.Background()), `{"data":{}}`
	}))
	t.Run("BigInt", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: FakeDataSource(`{"n": 12345, "ns_small": "12346", "ns_big": "1152921504606846976"}`),
				},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("n"),
						Value: &BigInt{
							Path:     []string{"n"},
							Nullable: false,
						},
					},
					{
						Name: []byte("ns_small"),
						Value: &BigInt{
							Path:     []string{"ns_small"},
							Nullable: false,
						},
					},
					{
						Name: []byte("ns_big"),
						Value: &BigInt{
							Path:     []string{"ns_big"},
							Nullable: false,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"n":12345,"ns_small":"12346","ns_big":"1152921504606846976"}}`
	}))
	t.Run("Scalar", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"int": 12345, "float": 3.5, "int_str": "12346", "bigint_str": "1152921504606846976", "str":"value", "object":{"foo": "bar"}, "encoded_object": "{\"foo\": \"bar\"}"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("int"),
						Value: &Scalar{
							Path:     []string{"int"},
							Nullable: false,
						},
					},
					{
						Name: []byte("float"),
						Value: &Scalar{
							Path:     []string{"float"},
							Nullable: false,
						},
					},
					{
						Name: []byte("int_str"),
						Value: &Scalar{
							Path:     []string{"int_str"},
							Nullable: false,
						},
					},
					{
						Name: []byte("bigint_str"),
						Value: &Scalar{
							Path:     []string{"bigint_str"},
							Nullable: false,
						},
					},
					{
						Name: []byte("str"),
						Value: &Scalar{
							Path:     []string{"str"},
							Nullable: false,
						},
					},
					{
						Name: []byte("object"),
						Value: &Scalar{
							Path:     []string{"object"},
							Nullable: false,
						},
					},
					{
						Name: []byte("encoded_object"),
						Value: &Scalar{
							Path:     []string{"encoded_object"},
							Nullable: false,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"int":12345,"float":3.5,"int_str":"12346","bigint_str":"1152921504606846976","str":"value","object":{"foo":"bar"},"encoded_object":"{\"foo\": \"bar\"}"}}`
	}))
	t.Run("object with null field", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Data: &Object{
				Fields: []*Field{
					{
						Name:  []byte("foo"),
						Value: &Null{},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"foo":null}}`
	}))
	t.Run("default graphql object", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Data: &Object{
				Fields: []*Field{
					{
						Name:  []byte("data"),
						Value: &Null{},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"data":null}}`
	}))
	t.Run("graphql object with simple data source", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id":"1","name":"Jens","registered":true,"pet":{"name":"Barky","kind":"Dog"}}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &String{
										Path: []string{"id"},
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path: []string{"name"},
									},
								},
								{
									Name: []byte("registered"),
									Value: &Boolean{
										Path: []string{"registered"},
									},
								},
								{
									Name: []byte("pet"),
									Value: &Object{
										Path: []string{"pet"},
										Fields: []*Field{
											{
												Name: []byte("name"),
												Value: &String{
													Path: []string{"name"},
												},
											},
											{
												Name: []byte("kind"),
												Value: &String{
													Path: []string{"kind"},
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
		}, *NewContext(context.Background()), `{"data":{"user":{"id":"1","name":"Jens","registered":true,"pet":{"name":"Barky","kind":"Dog"}}}}`
	}))
	t.Run("fetch with context variable resolver", testFn(true, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), []byte(`{"id":1}`)).
			Do(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"name":"Jens"}`), nil
			}).
			Return([]byte(`{"name":"Jens"}`), nil)
		res := &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					Input:      `{"id":$$0$$}`,
					Variables: NewVariables(&ContextVariable{
						Path: []string{"id"},
					}),
				},
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"id":`),
						},
						{
							SegmentType:        VariableSegmentType,
							VariableKind:       ContextVariableKind,
							VariableSourcePath: []string{"id"},
							Renderer:           NewPlainVariableRenderer(),
						},
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`}`),
						},
					},
				},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path: []string{"name"},
						},
					},
				},
			},
		}
		resolveCtx := NewContext(context.Background())
		resolveCtx.Variables = astjson.MustParseBytes([]byte(`{"id":1}`))
		return res, *resolveCtx, `{"data":{"name":"Jens"}}`
	}))
	t.Run("resolve array of strings", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"strings": ["Alex", "true", "123"]}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("strings"),
						Value: &Array{
							Path: []string{"strings"},
							Item: &String{
								Nullable: false,
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"strings":["Alex","true","123"]}}`
	}))
	t.Run("resolve array of mixed scalar types", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"strings": ["Alex", "true", 123]}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("strings"),
						Value: &Array{
							Path: []string{"strings"},
							Item: &String{
								Nullable: false,
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"String cannot represent non-string value: \"123\"","path":["strings",2]}],"data":null}`
	}))
	t.Run("resolve array items", func(t *testing.T) {
		t.Run("with unescape json enabled", func(t *testing.T) {
			t.Run("json encoded input", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"jsonList":["{\"field\":\"value\"}"]}`)},
					}),
					Data: &Object{
						Fields: []*Field{
							{
								Name: []byte("jsonList"),
								Value: &Array{
									Path: []string{"jsonList"},
									Item: &String{
										Nullable:             false,
										UnescapeResponseJson: true,
									},
								},
							},
						},
					},
				}, *NewContext(context.Background()), `{"data":{"jsonList":[{"field":"value"}]}}`
			}))
		})
		t.Run("with unescape json disabled", func(t *testing.T) {
			t.Run("json encoded input", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"jsonList":["{\"field\":\"value\"}"]}`)},
					}),
					Data: &Object{
						Fields: []*Field{
							{
								Name: []byte("jsonList"),
								Value: &Array{
									Path: []string{"jsonList"},
									Item: &String{
										Nullable:             false,
										UnescapeResponseJson: false,
									},
								},
							},
						},
					},
				}, *NewContext(context.Background()), `{"data":{"jsonList":["{\"field\":\"value\"}"]}}`
			}))
		})
	})
	t.Run("resolve arrays", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"friends":[{"id":1,"name":"Alex"},{"id":2,"name":"Patric"}],"strings":["foo","bar","baz"],"integers":[123,456,789],"floats":[1.2,3.4,5.6],"booleans":[true,false,true]}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("synchronousFriends"),
						Value: &Array{
							Path:     []string{"friends"},
							Nullable: true,
							Item: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &Integer{
											Path: []string{"id"},
										},
									},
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
						Name: []byte("asynchronousFriends"),
						Value: &Array{
							Path:     []string{"friends"},
							Nullable: true,
							Item: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &Integer{
											Path: []string{"id"},
										},
									},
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
						Name: []byte("nullableFriends"),
						Value: &Array{
							Path:     []string{"nonExistingField"},
							Nullable: true,
							Item:     &Object{},
						},
					},
					{
						Name: []byte("strings"),
						Value: &Array{
							Path:     []string{"strings"},
							Nullable: true,
							Item: &String{
								Nullable: false,
							},
						},
					},
					{
						Name: []byte("integers"),
						Value: &Array{
							Path:     []string{"integers"},
							Nullable: true,
							Item: &Integer{
								Nullable: false,
							},
						},
					},
					{
						Name: []byte("floats"),
						Value: &Array{
							Path:     []string{"floats"},
							Nullable: true,
							Item: &Float{
								Nullable: false,
							},
						},
					},
					{
						Name: []byte("booleans"),
						Value: &Array{
							Path:     []string{"booleans"},
							Nullable: true,
							Item: &Boolean{
								Nullable: false,
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"synchronousFriends":[{"id":1,"name":"Alex"},{"id":2,"name":"Patric"}],"asynchronousFriends":[{"id":1,"name":"Alex"},{"id":2,"name":"Patric"}],"nullableFriends":null,"strings":["foo","bar","baz"],"integers":[123,456,789],"floats":[1.2,3.4,5.6],"booleans":[true,false,true]}}`
	}))
	t.Run("array response from data source", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{
						DataSource: FakeDataSource(`{"data":{"pets":[{"__typename":"Dog","name":"Woofie"},{"__typename":"Cat","name":"Mietzie"}]}}`),
						PostProcessing: PostProcessingConfiguration{
							SelectResponseDataPath: []string{"data"},
						},
					},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("pets"),
							Value: &Array{
								Path: []string{"pets"},
								Item: &Object{
									Fields: []*Field{
										{
											OnTypeNames: [][]byte{[]byte("Dog")},
											Name:        []byte("name"),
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
			}, *NewContext(context.Background()),
			`{"data":{"pets":[{"name":"Woofie"},{}]}}`
	}))
	t.Run("non null object with field condition can be null", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"__typename":"Dog","name":"Woofie"}`)},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("cat"),
							Value: &Object{
								Nullable: false,
								Fields: []*Field{
									{
										OnTypeNames: [][]byte{[]byte("Cat")},
										Name:        []byte("name"),
										Value: &String{
											Path: []string{"name"},
										},
									},
								},
							},
						},
					},
				},
			}, *NewContext(context.Background()),
			`{"data":{"cat":{}}}`
	}))
	t.Run("object with multiple type conditions", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"namespaceCreate":{"__typename":"Error","code":"UserAlreadyHasPersonalNamespace","message":""}}`)},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("namespaceCreate"),
							Value: &Object{
								Path: []string{"namespaceCreate"},
								Fields: []*Field{
									{
										Name:        []byte("namespace"),
										OnTypeNames: [][]byte{[]byte("NamespaceCreated")},
										Value: &Object{
											Path:     []string{"namespace"},
											Nullable: false,
											Fields: []*Field{
												{
													Name: []byte("id"),
													Value: &String{
														Nullable: false,
														Path:     []string{"id"},
													},
												},
												{
													Name: []byte("name"),
													Value: &String{
														Nullable: false,
														Path:     []string{"name"},
													},
												},
											},
										},
									},
									{
										Name:        []byte("code"),
										OnTypeNames: [][]byte{[]byte("Error")},
										Value: &String{
											Nullable: false,
											Path:     []string{"code"},
										},
									},
									{
										Name:        []byte("message"),
										OnTypeNames: [][]byte{[]byte("Error")},
										Value: &String{
											Nullable: false,
											Path:     []string{"message"},
										},
									},
								},
							},
						},
					},
				},
			}, *NewContext(context.Background()),
			`{"data":{"namespaceCreate":{"code":"UserAlreadyHasPersonalNamespace","message":""}}}`
	}))
	t.Run("resolve fieldsets based on __typename", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"pets":[{"__typename":"Dog","name":"Woofie"},{"__typename":"Cat","name":"Mietzie"}]}`)},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("pets"),
							Value: &Array{
								Path: []string{"pets"},
								Item: &Object{
									Fields: []*Field{
										{
											OnTypeNames: [][]byte{[]byte("Dog")},
											Name:        []byte("name"),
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
			}, *NewContext(context.Background()),
			`{"data":{"pets":[{"name":"Woofie"},{}]}}`
	}))

	t.Run("resolve fieldsets based on __typename when field is Nullable", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"pet":{"id": "1", "detail": null}}`)},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("pet"),
							Value: &Object{
								Path: []string{"pet"},
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
									{
										Name: []byte("detail"),
										Value: &Object{
											Path:     []string{"detail"},
											Nullable: true,
											Fields: []*Field{
												{
													OnTypeNames: [][]byte{[]byte("Dog")},
													Name:        []byte("name"),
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
			}, *NewContext(context.Background()),
			`{"data":{"pet":{"id":"1","detail":null}}}`
	}))

	t.Run("resolve fieldsets asynchronous based on __typename", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"pets":[{"__typename":"Dog","name":"Woofie"},{"__typename":"Cat","name":"Mietzie"}]}`)},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("pets"),
							Value: &Array{
								Path: []string{"pets"},
								Item: &Object{
									Fields: []*Field{
										{
											OnTypeNames: [][]byte{[]byte("Dog")},
											Name:        []byte("name"),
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
			}, *NewContext(context.Background()),
			`{"data":{"pets":[{"name":"Woofie"},{}]}}`
	}))
	t.Run("resolve fields with differing nullability on non-overlapping types", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		// This test verifies that the resolver correctly handles fields where the same field name
		// has different nullability on non-overlapping concrete types (e.g. User.email: String! vs Organization.email: String).
		// A User object should resolve email as non-null, and an Organization object should resolve email as nullable.
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"entity":{"__typename":"User","email":"user@example.com"}}`)},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("entity"),
							Value: &Object{
								Path: []string{"entity"},
								PossibleTypes: map[string]struct{}{
									"User":         {},
									"Organization": {},
								},
								TypeName: "Entity",
								Fields: []*Field{
									{
										OnTypeNames: [][]byte{[]byte("User")},
										Name:        []byte("email"),
										Value: &String{
											Path: []string{"email"},
										},
									},
									{
										OnTypeNames: [][]byte{[]byte("Organization")},
										Name:        []byte("email"),
										Value: &String{
											Path:     []string{"email"},
											Nullable: true,
										},
									},
								},
							},
						},
					},
				},
			}, *NewContext(context.Background()),
			`{"data":{"entity":{"email":"user@example.com"}}}`
	}))
	t.Run("resolve fields with differing nullability on non-overlapping types - nullable variant", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		// Same scenario but the runtime object is Organization (nullable email) with a null email value
		return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"entity":{"__typename":"Organization","email":null}}`)},
				}),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("entity"),
							Value: &Object{
								Path: []string{"entity"},
								PossibleTypes: map[string]struct{}{
									"User":         {},
									"Organization": {},
								},
								TypeName: "Entity",
								Fields: []*Field{
									{
										OnTypeNames: [][]byte{[]byte("User")},
										Name:        []byte("email"),
										Value: &String{
											Path: []string{"email"},
										},
									},
									{
										OnTypeNames: [][]byte{[]byte("Organization")},
										Name:        []byte("email"),
										Value: &String{
											Path:     []string{"email"},
											Nullable: true,
										},
									},
								},
							},
						},
					},
				},
			}, *NewContext(context.Background()),
			`{"data":{"entity":{"email":null}}}`
	}))

	t.Run("with unescape json enabled", func(t *testing.T) {
		t.Run("json object within a string", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
			return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					// Datasource returns a JSON object within a string
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data":"{\"hello\":\"world\",\"numberAsString\":\"1\",\"number\":1,\"bool\":true,\"null\":null,\"array\":[1,2,3],\"object\":{\"key\":\"value\"}}"}`)},
				}),
				Data: &Object{
					Nullable: false,
					Fields: []*Field{
						{
							Name: []byte("data"),
							// Value is a string and unescape json is enabled
							Value: &String{
								Path:                 []string{"data"},
								Nullable:             true,
								UnescapeResponseJson: true,
								IsTypeName:           false,
							},
							Position: Position{
								Line:   2,
								Column: 3,
							},
						},
					},
					// expected output is a JSON object
				},
			}, *NewContext(context.Background()), `{"data":{"data":{"hello":"world","numberAsString":"1","number":1,"bool":true,"null":null,"array":[1,2,3],"object":{"key":"value"}}}}`
		}))
		t.Run("json array within a string", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
			return &GraphQLResponse{
				Fetches: Single(&SingleFetch{
					// Datasource returns a JSON array within a string
					FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data":"[1,2,3]"}`)},
				}),
				Data: &Object{
					Nullable: false,
					Fields: []*Field{
						{
							Name: []byte("data"),
							// Value is a string and unescape json is enabled
							Value: &String{
								Path:                 []string{"data"},
								Nullable:             true,
								UnescapeResponseJson: true,
								IsTypeName:           false,
							},
							Position: Position{
								Line:   2,
								Column: 3,
							},
						},
					},
					// expected output is a JSON array
				},
			}, *NewContext(context.Background()), `{"data":{"data":[1,2,3]}}`
		}))
		t.Run("plain scalar values within a string", func(t *testing.T) {
			t.Run("boolean", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						// Datasource returns a JSON boolean within a string
						FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data":"true"}`)},
					}),
					Data: &Object{
						Nullable: false,
						Fields: []*Field{
							{
								Name: []byte("data"),
								// Value is a string and unescape json is enabled
								Value: &String{
									Path:                 []string{"data"},
									Nullable:             true,
									UnescapeResponseJson: true,
									IsTypeName:           false,
								},
							},
						},
						// expected output is a string
					},
				}, *NewContext(context.Background()), `{"data":{"data":true}}`
			}))
			t.Run("int", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						// Datasource returns a JSON number within a string
						FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data": "1"}`)},
					}),
					Data: &Object{
						Nullable: false,
						Fields: []*Field{
							{
								Name: []byte("data"),
								// Value is a string and unescape json is enabled
								Value: &String{
									Path:                 []string{"data"},
									Nullable:             true,
									UnescapeResponseJson: true,
									IsTypeName:           false,
								},
								Position: Position{
									Line:   2,
									Column: 3,
								},
							},
						},
						// expected output is a string
					},
				}, *NewContext(context.Background()), `{"data":{"data":1}}`
			}))
			t.Run("float", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						// Datasource returns a JSON number within a string
						FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data": "2.0"}`)},
					}),
					Data: &Object{
						Nullable: false,
						Fields: []*Field{
							{
								Name: []byte("data"),
								// Value is a string and unescape json is enabled
								Value: &String{
									Path:                 []string{"data"},
									Nullable:             true,
									UnescapeResponseJson: true,
									IsTypeName:           false,
								},
								Position: Position{
									Line:   2,
									Column: 3,
								},
							},
						},
						// expected output is a string
					},
				}, *NewContext(context.Background()), `{"data":{"data":2.0}}`
			}))
			t.Run("null", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						// Datasource returns a JSON number within a string
						FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data": "null"}`)},
					}),
					Data: &Object{
						Nullable: false,
						Fields: []*Field{
							{
								Name: []byte("data"),
								// Value is a string and unescape json is enabled
								Value: &String{
									Path:                 []string{"data"},
									Nullable:             true,
									UnescapeResponseJson: true,
									IsTypeName:           false,
								},
								Position: Position{
									Line:   2,
									Column: 3,
								},
							},
						},
						// expected output is a string
					},
				}, *NewContext(context.Background()), `{"data":{"data":null}}`
			}))
			t.Run("string", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data": "hello world"}`)},
					}),
					Data: &Object{
						Nullable: false,
						Fields: []*Field{
							{
								Name: []byte("data"),
								// Value is a string and unescape json is enabled
								Value: &String{
									Path:                 []string{"data"},
									Nullable:             true,
									UnescapeResponseJson: true,
									IsTypeName:           false,
								},
								Position: Position{
									Line:   2,
									Column: 3,
								},
							},
						},
						// expect data value to be valid JSON string
					},
				}, *NewContext(context.Background()), `{"data":{"data":"hello world"}}`
			}))
		})
	})

	t.Run("custom", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id": "1"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("id"),
						Value: &CustomNode{
							CustomResolve: customResolver{},
							Path:          []string{"id"},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"id":"1"}}`
	}))
	t.Run("custom nullable", testGraphQLErrFn(func(t *testing.T, r *Resolver, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedErr string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id": null}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("id"),
						Value: &CustomNode{
							CustomResolve: customErrResolve{},
							Path:          []string{"id"},
							Nullable:      false,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.id'.","path":["id"]}],"data":null}`
	}))
	t.Run("custom error", testFn(false, func(t *testing.T, ctrl *gomock.Controller) (response *GraphQLResponse, ctx Context, expectedOut string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id": "1"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("id"),
						Value: &CustomNode{
							CustomResolve: customErrResolve{},
							Path:          []string{"id"},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"custom error","path":["id"]}],"data":null}`
	}))
}

func testFn(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newResolver(rCtx)
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

type apolloCompatibilityOptions struct {
	valueCompletion     bool
	suppressFetchErrors bool
}

func testFnApolloCompatibility(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string), options *apolloCompatibilityOptions) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		resolvableOptions := ResolvableOptions{
			ApolloCompatibilityValueCompletionInExtensions: true,
			ApolloCompatibilitySuppressFetchErrors:         false,
		}
		if options != nil {
			resolvableOptions.ApolloCompatibilityValueCompletionInExtensions = options.valueCompletion
			resolvableOptions.ApolloCompatibilitySuppressFetchErrors = options.suppressFetchErrors
		}
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:               1024,
			Debug:                        false,
			PropagateSubgraphErrors:      true,
			SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough,
			PropagateSubgraphStatusCodes: true,
			AsyncErrorWriter:             &TestErrorWriter{},
			ResolvableOptions:            resolvableOptions,
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func testFnSubgraphErrorsPassthrough(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:               1024,
			Debug:                        false,
			PropagateSubgraphErrors:      true,
			PropagateSubgraphStatusCodes: true,
			SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough,
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func testFnSubgraphErrorsWithExtensionFieldCode(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:               1024,
			Debug:                        false,
			PropagateSubgraphErrors:      true,
			PropagateSubgraphStatusCodes: true,
			AllowedErrorExtensionFields:  []string{"code"},
			SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough,
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func testFnSubgraphErrorsWithAllowAllExtensionFields(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:               1024,
			Debug:                        false,
			PropagateSubgraphErrors:      true,
			PropagateSubgraphStatusCodes: true,
			AllowAllErrorExtensionFields: true,
			SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough,
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func testFnSubgraphErrorsWithExtensionFieldServiceName(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:                     1024,
			Debug:                              false,
			PropagateSubgraphErrors:            true,
			PropagateSubgraphStatusCodes:       true,
			AttachServiceNameToErrorExtensions: true,
			AllowedErrorExtensionFields:        []string{"code"},
			DefaultErrorExtensionCode:          "DOWNSTREAM_SERVICE_ERROR",
			SubgraphErrorPropagationMode:       SubgraphErrorPropagationModePassThrough,
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func testFnSubgraphErrorsWithExtensionDefaultCode(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:               1024,
			Debug:                        false,
			PropagateSubgraphErrors:      true,
			PropagateSubgraphStatusCodes: true,
			AllowedErrorExtensionFields:  []string{"code"},
			SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough,
			DefaultErrorExtensionCode:    "DOWNSTREAM_SERVICE_ERROR",
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func testFnNoSubgraphErrorForwarding(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:               1024,
			Debug:                        false,
			PropagateSubgraphErrors:      false,
			PropagateSubgraphStatusCodes: false,
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func testFnWithPostEvaluation(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string, postEvaluation func(t *testing.T))) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newResolver(rCtx)
		node, ctx, expectedOutput, postEvaluation := fn(t, ctrl)

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
		postEvaluation(t)
	}
}

func testFnWithError(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedErrorMessage string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newResolver(rCtx)
		node, ctx, expectedOutput := fn(t, ctrl)

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.Error(t, err, expectedOutput)
		ctrl.Finish()
	}
}

func testFnSubgraphErrorsPassthroughAndOmitCustomFields(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, ResolverOptions{
			MaxConcurrency:               1024,
			Debug:                        false,
			PropagateSubgraphErrors:      true,
			PropagateSubgraphStatusCodes: true,
			SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough,
			AllowedErrorExtensionFields:  []string{"code"},
		})
		node, ctx, expectedOutput := fn(t, ctrl)

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(&ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

// testFnWithPostEvaluationAndOptions is like testFnWithPostEvaluation but allows
// configuring arbitrary ResolverOptions, enabling tests that need specific settings
// such as AllowedErrorExtensionFields.
func testFnWithPostEvaluationAndOptions(opts ResolverOptions, fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string, postEvaluation func(t *testing.T))) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := New(rCtx, opts)
		node, ctx, expectedOutput, postEvaluation := fn(t, ctrl)

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ResolveGraphQLResponse(ctx, node, nil, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
		postEvaluation(t)
	}
}

func TestResolver_ResolveGraphQLResponse(t *testing.T) {
	t.Run("empty graphql response", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Data: &Object{
				Nullable: true,
			},
		}, *NewContext(context.Background()), `{"data":{}}`
	}))
	t.Run("__typename without renaming", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id":1,"name":"Jannik","__typename":"User","rewritten":"User"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &Integer{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("__typename"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("aliased"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("rewritten"),
									Value: &String{
										Path:       []string{"rewritten"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"user":{"id":1,"name":"Jannik","__typename":"User","aliased":"User","rewritten":"User"}}}`
	}))
	t.Run("__typename checks", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id":1,"name":"Jannik","__typename":"NotUser","rewritten":"User"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							TypeName:      "User",
							PossibleTypes: map[string]struct{}{"User": {}},
							SourceName:    "Users",
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &Integer{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("__typename"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("aliased"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("rewritten"),
									Value: &String{
										Path:       []string{"rewritten"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Subgraph 'Users' returned invalid value 'NotUser' for __typename field.","extensions":{"code":"INVALID_GRAPHQL"}}],"data":null}`
	}))
	t.Run("__typename checks apollo compatibility object", testFnApolloCompatibility(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data":{"user":{"id":1,"name":"Jannik","__typename":"NotUser","rewritten":"User"}}}`), PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath: []string{"data"},
				}},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Path:          []string{"user"},
							TypeName:      "User",
							PossibleTypes: map[string]struct{}{"User": {}},
							SourceName:    "Users",
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &Integer{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("__typename"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("aliased"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("rewritten"),
									Value: &String{
										Path:       []string{"rewritten"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":null,"extensions":{"valueCompletion":[{"message":"Invalid __typename found for object at field Query.user.","path":["user"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`
	}, nil))
	t.Run("__typename checks apollo compatibility array", testFnApolloCompatibility(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"data":{"users":[{"id":1,"name":"Jannik","__typename":"NotUser","rewritten":"User"}]}}`), PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath: []string{"data"},
				}},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("users"),
						Value: &Array{
							Path: []string{"users"},
							Item: &Object{
								TypeName:      "User",
								PossibleTypes: map[string]struct{}{"User": {}},
								SourceName:    "Users",
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &Integer{
											Path:     []string{"id"},
											Nullable: false,
										},
									},
									{
										Name: []byte("name"),
										Value: &String{
											Path:     []string{"name"},
											Nullable: false,
										},
									},
									{
										Name: []byte("__typename"),
										Value: &String{
											Path:       []string{"__typename"},
											Nullable:   false,
											IsTypeName: true,
										},
									},
									{
										Name: []byte("aliased"),
										Value: &String{
											Path:       []string{"__typename"},
											Nullable:   false,
											IsTypeName: true,
										},
									},
									{
										Name: []byte("rewritten"),
										Value: &String{
											Path:       []string{"rewritten"},
											Nullable:   false,
											IsTypeName: true,
										},
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":null,"extensions":{"valueCompletion":[{"message":"Invalid __typename found for object at array element of type User at index 0.","path":["users",0],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`
	}, nil))
	t.Run("__typename with renaming", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		ctx = Context{
			ctx: context.Background(),
			RenameTypeNames: []RenameTypeName{
				{
					From: []byte("User"),
					To:   []byte("namespaced_User"),
				},
			},
		}
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id":1,"name":"Jannik","__typename":"User","rewritten":"User"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &Integer{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("__typename"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("aliased"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
								{
									Name: []byte("rewritten"),
									Value: &String{
										Path:       []string{"rewritten"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
							},
						},
					},
				},
			},
		}, ctx, `{"data":{"user":{"id":1,"name":"Jannik","__typename":"namespaced_User","aliased":"namespaced_User","rewritten":"namespaced_User"}}}`
	}))
	t.Run("empty graphql response for non-nullable object query field", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("country"),
						Position: Position{
							Line:   3,
							Column: 4,
						},
						Value: &Object{
							Nullable: false,
							Path:     []string{"country"},
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Nullable: true,
										Path:     []string{"name"},
									},
									Position: Position{
										Line:   4,
										Column: 5,
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.country'.","path":["country"]}],"data":null}`
	}))
	t.Run("empty graphql response for non-nullable array query field", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("countries"),
						Value: &Array{
							Path: []string{"countries"},
							Item: &Object{
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Nullable: true,
											Path:     []string{"name"},
										},
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.countries'.","path":["countries"]}],"data":null}`
	}))
	t.Run("fetch with simple error without datasource ID", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"errors":[{"message":"errorMessage"}]}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
			}, ""),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph.","extensions":{"errors":[{"message":"errorMessage"}]}}],"data":{"name":null}}`
	}))
	t.Run("fetch with simple error without datasource ID no subgraph error forwarding", testFnNoSubgraphErrorForwarding(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"errors":[{"message":"errorMessage"}]}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph at Path 'query'."}],"data":{"name":null}}`
	}))
	t.Run("fetch with simple error", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"errors":[{"message":"errorMessage"}]}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph 'Users' at Path 'query'.","extensions":{"errors":[{"message":"errorMessage"}]}}],"data":{"name":null}}`
	}))
	t.Run("fetch with simple error in pass through Subgraph Error Mode", testFnSubgraphErrorsPassthrough(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"errors":[{"message":"errorMessage"}]}`), nil
			})
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"errorMessage"}],"data":{"name":null}}`
	}))
	t.Run("fetch with pass through mode and omit custom fields", testFnSubgraphErrorsPassthroughAndOmitCustomFields(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"errors":[{"message":"errorMessage","longMessage":"This is a long message","extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}],"data":{"name":null}}`), nil
			})
		return &GraphQLResponse{
			Info: &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			},
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"errorMessage","extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}],"data":{"name":null}}`
	}))
	t.Run("fetch with returned err (with DataSourceID)", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return nil, &net.AddrError{}
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph 'Users' at Path 'query'."}],"data":{"name":null}}`
	}))
	t.Run("fetch with returned err (no DataSourceID)", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return nil, &net.AddrError{}
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph at Path 'query'."}],"data":{"name":null}}`
	}))
	t.Run("fetch with returned err and non-nullable root field", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return nil, &net.AddrError{}
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: false,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph 'Users' at Path 'query'."}],"data":null}`
	}))
	t.Run("fetch with null entity and non-nullable root field", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				// Subgraph returns null for the entity
				return []byte(`{"data":{"_entities":[null]}}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&EntityFetch{
				Input: EntityInput{
					Header: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {name}}}","variables":{"representations":[`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Item: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"__typename":"User","id":"1"}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					SkipErrItem: true,
					Footer: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
				},
				DataSource: mockDataSource,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data", "_entities", "0"},
					SelectResponseErrorsPath: []string{"errors"},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: false,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.name'.","path":["name"]}],"data":null}`
	}))
	t.Run("fetch with null entity and nullable root field", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				// Subgraph returns null for the entity
				return []byte(`{"data":{"_entities":[null]}}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&EntityFetch{
				Input: EntityInput{
					Header: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {name}}}","variables":{"representations":[`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Item: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"__typename":"User","id":"1"}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					SkipErrItem: true,
					Footer: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
				},
				DataSource: mockDataSource,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data", "_entities", "0"},
					SelectResponseErrorsPath: []string{"errors"},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"name":null}}`
	}))
	t.Run("fetch with null entity batch and non-nullable root field", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				// Subgraph returns null for the entity
				return []byte(`{"data":{"_entities":[null]}}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&BatchEntityFetch{
				Input: BatchInput{
					Header: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {name}}}","variables":{"representations":[`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Items: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"__typename":"User","id":"1"}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
					},
					SkipNullItems: true,
					SkipErrItems:  true,
					Separator: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`,`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Footer: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
				},
				DataSource: mockDataSource,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data", "_entities"},
					SelectResponseErrorsPath: []string{"errors"},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: false,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.name'.","path":["name"]}],"data":null}`
	}))
	t.Run("entity fetch with null data field in subgraph response", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				// Subgraph returns null for the data field itself (not an _entities array)
				return []byte(`{"data":null}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&EntityFetch{
				Input: EntityInput{
					Header: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {name}}}","variables":{"representations":[`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Item: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"__typename":"User","id":"1"}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					SkipErrItem: true,
					Footer: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
				},
				DataSource: mockDataSource,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data", "_entities", "0"},
					SelectResponseErrorsPath: []string{"errors"},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph 'Users' at Path 'query', Reason: no data or errors in response."}],"data":{"name":null}}`
	}))
	t.Run("entity fetch with null entity and error in subgraph response", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		// validates that when a subgraph returns {"data":{"_entities":[null]},"errors":[{"message":"errorMessage"}]}, the error is still propagated correctly

		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				// Subgraph returns null for the entity but also includes an error
				return []byte(`{"data":{"_entities":[null]},"errors":[{"message":"errorMessage"}]}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&EntityFetch{
				Input: EntityInput{
					Header: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {name}}}","variables":{"representations":[`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Item: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"__typename":"User","id":"1"}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					SkipErrItem: true,
					Footer: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
				},
				DataSource: mockDataSource,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data", "_entities", "0"},
					SelectResponseErrorsPath: []string{"errors"},
				},
				Info: &FetchInfo{
					DataSourceID:   "Users",
					DataSourceName: "Users",
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph 'Users' at Path 'query'.","extensions":{"errors":[{"message":"errorMessage"}]}}],"data":{"name":null}}`
	}))
	t.Run("root field with nested non-nullable fields returns null", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"user":{"name":null,"age":1}}`)},
			}),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Path:     []string{"user"},
							Nullable: true,
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("age"),
									Value: &Integer{
										Path:     []string{"age"},
										Nullable: false,
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.user.name'.","path":["user","name"]}],"data":{"user":null}}`
	}))
	t.Run("multiple root fields with nested non-nullable fields each return null", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"one":{"name":null,"age":1},"two":{"name":"user:","age":null}}`)},
			}),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("one"),
						Value: &Object{
							Path:     []string{"one"},
							Nullable: true,
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("age"),
									Value: &Integer{
										Path:     []string{"age"},
										Nullable: false,
									},
								},
							},
						},
					},
					{
						Name: []byte("two"),
						Value: &Object{
							Path:     []string{"two"},
							Nullable: true,
							Fields: []*Field{
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("age"),
									Value: &Integer{
										Path:     []string{"age"},
										Nullable: false,
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.one.name'.","path":["one","name"]},{"message":"Cannot return null for non-nullable field 'Query.two.age'.","path":["two","age"]}],"data":{"one":null,"two":null}}`
	}))
	t.Run("root field with double nested non-nullable field returns partial data", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"user":{"nested":{"name":null,"age":1},"age":1}}`)},
			}),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Path:     []string{"user"},
							Nullable: true,
							Fields: []*Field{
								{
									Name: []byte("nested"),
									Value: &Object{
										Path:     []string{"nested"},
										Nullable: true,
										Fields: []*Field{
											{
												Name: []byte("name"),
												Value: &String{
													Path:     []string{"name"},
													Nullable: false,
												},
											},
											{
												Name: []byte("age"),
												Value: &Integer{
													Path:     []string{"age"},
													Nullable: false,
												},
											},
										},
									},
								},
								{
									Name: []byte("age"),
									Value: &Integer{
										Path:     []string{"age"},
										Nullable: false,
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.user.nested.name'.","path":["user","nested","name"]}],"data":{"user":{"nested":null,"age":1}}}`
	}))
	t.Run("fetch with two Errors", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"errors":[{"message":"errorMessage1"},{"message":"errorMessage2"}]}`), nil
			}).Times(1)
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
			}, "query"),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: true,
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph at Path 'query'.","extensions":{"errors":[{"message":"errorMessage1"},{"message":"errorMessage2"}]}}],"data":{"name":null}}`
	}))
	t.Run("non-nullable object in nullable field", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"nullable_field": null}`)},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("nullableField"),
						Value: &Object{
							Nullable: true,
							Path:     []string{"nullable_field"},
							Fields: []*Field{
								{
									Name: []byte("notNullableField"),
									Value: &Object{
										Nullable: false,
										Path:     []string{"not_nullable_field"},
										Fields: []*Field{
											{
												Name: []byte("someField"),
												Value: &String{
													Nullable: false,
													Path:     []string{"some_field"},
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
		}, *NewContext(context.Background()), `{"data":{"nullableField":null}}`
	}))

	t.Run("interface response", func(t *testing.T) {
		t.Run("fields nullable", func(t *testing.T) {
			obj := func(fakeData string) *GraphQLResponse {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						FetchConfiguration: FetchConfiguration{
							DataSource: FakeDataSource(fakeData),
							Input:      `{"method":"POST","url":"https://swapi.com/graphql","body":{"query":"{thing {id abstractThing {__typename ... on ConcreteOne {name}}}}"}}`,
						},
						DataSourceIdentifier: []byte("graphql_datasource.Source"),
					}),
					Data: &Object{
						Fields: []*Field{
							{
								Name: []byte("thing"),
								Value: &Object{
									Path:     []string{"thing"},
									Nullable: true,
									Fields: []*Field{
										{
											Name: []byte("id"),
											Value: &String{
												Path: []string{"id"},
											},
										},
										{
											Name: []byte("abstractThing"),
											Value: &Object{
												Path:     []string{"abstractThing"},
												Nullable: true,
												Fields: []*Field{
													{
														Name: []byte("name"),
														Value: &String{
															Nullable: true,
															Path:     []string{"name"},
														},
														OnTypeNames: [][]byte{[]byte("ConcreteOne")},
													},
													{
														Name: []byte("__typename"),
														Value: &String{
															Nullable: true,
															Path:     []string{"__typename"},
														},
														OnTypeNames: [][]byte{[]byte("ConcreteOne")},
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
			}

			t.Run("interface response with matching type", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
				return obj(`{"thing":{"id":"1","abstractThing":{"__typename":"ConcreteOne","name":"foo"}}}`),
					*NewContext(context.Background()),
					`{"data":{"thing":{"id":"1","abstractThing":{"name":"foo","__typename":"ConcreteOne"}}}}`
			}))

			t.Run("interface response with not matching type", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
				return obj(`{"thing":{"id":"1","abstractThing":{"__typename":"ConcreteTwo"}}}`),
					*NewContext(context.Background()),
					`{"data":{"thing":{"id":"1","abstractThing":{}}}}`
			}))
		})

		t.Run("array of not nullable fields", func(t *testing.T) {
			obj := func(fakeData string) *GraphQLResponse {
				return &GraphQLResponse{
					Fetches: Single(&SingleFetch{
						DataSourceIdentifier: []byte("graphql_datasource.Source"),
						FetchConfiguration: FetchConfiguration{
							DataSource: FakeDataSource(fakeData),
							Input:      `{"method":"POST","url":"https://swapi.com/graphql","body":{"query":"{things {id abstractThing {__typename ... on ConcreteOne {name}}}}"}}`,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}),
					Data: &Object{
						Fields: []*Field{
							{
								Name: []byte("things"),
								Value: &Array{
									Path: []string{"things"},
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("id"),
												Value: &String{
													Path: []string{"id"},
												},
											},
											{
												Name: []byte("abstractThing"),
												Value: &Object{
													Path: []string{"abstractThing"},
													Fields: []*Field{
														{
															Name: []byte("name"),
															Value: &String{
																Path: []string{"name"},
															},
															OnTypeNames: [][]byte{[]byte("ConcreteOne")},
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
			}

			t.Run("interface response with matching type", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
				return obj(`{"data":{"things":[{"id":"1","abstractThing":{"__typename":"ConcreteOne","name":"foo"}}]}}`),
					*NewContext(context.Background()),
					`{"data":{"things":[{"id":"1","abstractThing":{"name":"foo"}}]}}`
			}))

			t.Run("interface response with not matching type", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
				return obj(`{"data":{"things":[{"id":"1","abstractThing":{"__typename":"ConcreteTwo"}}]}}`),
					*NewContext(context.Background()),
					`{"data":{"things":[{"id":"1","abstractThing":{}}]}}`
			}))
		})
	})

	t.Run("empty nullable array should resolve correctly", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"nullableArray": []}`)},
			}),
			Data: &Object{
				Nullable: true,
				Fields: []*Field{
					{
						Name: []byte("nullableArray"),
						Value: &Array{
							Path:     []string{"nullableArray"},
							Nullable: true,
							Item: &Object{
								Nullable: false,
								Fields: []*Field{
									{
										Name: []byte("foo"),
										Value: &String{
											Nullable: false,
										},
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"nullableArray":[]}}`
	}))
	t.Run("empty not nullable array should resolve correctly", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"some_path": []}`)},
			}),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("notNullableArray"),
						Value: &Array{
							Path:     []string{"some_path"},
							Nullable: false,
							Item: &Object{
								Nullable: false,
								Fields: []*Field{
									{
										Name: []byte("foo"),
										Value: &String{
											Nullable: false,
										},
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":{"notNullableArray":[]}}`
	}))
	t.Run("when data null not nullable array should resolve to data null and errors", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: FakeDataSource(`{"data":null}`),
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath: []string{"data"},
					},
				},
			}, "query"),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("nonNullArray"),
						Value: &Array{
							Nullable: false,
							Path:     []string{"nonNullArray"},
							Item: &Object{
								Nullable: false,
								Fields: []*Field{
									{
										Name: []byte("foo"),
										Value: &String{
											Nullable: false,
											Path:     []string{"foo"},
										},
									},
								},
							},
						},
					},
					{
						Name: []byte("nullableArray"),
						Value: &Array{
							Nullable: true,
							Item: &Object{
								Nullable: false,
								Fields: []*Field{
									{
										Name: []byte("foo"),
										Value: &String{
											Nullable: false,
										},
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph at Path 'query', Reason: no data or errors in response."}],"data":null}`
	}))
	t.Run("when data null and errors present not nullable array should result to null data upstream error and resolve error", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				FetchConfiguration: FetchConfiguration{
					DataSource: FakeDataSource(
						`{"errors":[{"message":"Could not get name","locations":[{"line":3,"column":5}],"path":["todos","0","name"]}],"data":null}`),
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath:   []string{"data"},
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
			}, "query"),
			Data: &Object{
				Nullable: false,
				Fields: []*Field{
					{
						Name: []byte("todos"),
						Value: &Array{
							Nullable: true,
							Path:     []string{"todos"},
							Item: &Object{
								Nullable: false,
								Fields: []*Field{
									{
										Name: []byte("name"),
										Value: &String{
											Nullable: false,
											Path:     []string{"name"},
										},
										Position: Position{
											Line:   100,
											Column: 777,
										},
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph at Path 'query'.","extensions":{"errors":[{"message":"Could not get name","locations":[{"line":3,"column":5}],"path":["todos","0","name"]}]}}],"data":{"todos":null}}`
	}))
	t.Run("complex GraphQL Server plan", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		serviceOne := NewMockDataSource(ctrl)
		serviceOne.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				actual := string(input)
				expected := `{"url":"https://service.one","body":{"query":"query($firstArg: String, $thirdArg: Int){serviceOne(serviceOneArg: $firstArg){fieldOne} anotherServiceOne(anotherServiceOneArg: $thirdArg){fieldOne} reusingServiceOne(reusingServiceOneArg: $firstArg){fieldOne}}","variables":{"thirdArg":123,"firstArg":"firstArgValue"}}}`
				assert.Equal(t, expected, actual)
				return []byte(`{"data":{"serviceOne":{"fieldOne":"fieldOneValue"},"anotherServiceOne":{"fieldOne":"anotherFieldOneValue"},"reusingServiceOne":{"fieldOne":"reUsingFieldOneValue"}}}`), nil
			})

		serviceTwo := NewMockDataSource(ctrl)
		serviceTwo.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				actual := string(input)
				expected := `{"url":"https://service.two","body":{"query":"query($secondArg: Boolean, $fourthArg: Float){serviceTwo(serviceTwoArg: $secondArg){fieldTwo} secondServiceTwo(secondServiceTwoArg: $fourthArg){fieldTwo}}","variables":{"fourthArg":12.34,"secondArg":true}}}`
				assert.Equal(t, expected, actual)
				return []byte(`{"data":{"serviceTwo":{"fieldTwo":"fieldTwoValue"},"secondServiceTwo":{"fieldTwo":"secondFieldTwoValue"}}}`), nil
			})

		nestedServiceOne := NewMockDataSource(ctrl)
		nestedServiceOne.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				actual := string(input)
				expected := `{"url":"https://service.one","body":{"query":"{serviceOne {fieldOne}}"}}`
				assert.Equal(t, expected, actual)
				return []byte(`{"data":{"serviceOne":{"fieldOne":"fieldOneValue"}}}`), nil
			})

		res := &GraphQLResponse{
			Fetches: Sequence(
				Parallel(
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`{"url":"https://service.one","body":{"query":"query($firstArg: String, $thirdArg: Int){serviceOne(serviceOneArg: $firstArg){fieldOne} anotherServiceOne(anotherServiceOneArg: $thirdArg){fieldOne} reusingServiceOne(reusingServiceOneArg: $firstArg){fieldOne}}","variables":{"thirdArg":`),
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"thirdArg"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`,"firstArg":"`),
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"firstArg"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`"}}}`),
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							Input:      `{"url":"https://service.one","body":{"query":"query($firstArg: String, $thirdArg: Int){serviceOne(serviceOneArg: $firstArg){fieldOne} anotherServiceOne(anotherServiceOneArg: $thirdArg){fieldOne} reusingServiceOne(reusingServiceOneArg: $firstArg){fieldOne}}","variables":{"thirdArg":$$1$$,"firstArg":$$0$$}}}`,
							DataSource: serviceOne,
							Variables: NewVariables(
								&ContextVariable{
									Path: []string{"firstArg"},
								},
								&ContextVariable{
									Path: []string{"thirdArg"},
								},
							),
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}, "query"),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`{"url":"https://service.two","body":{"query":"query($secondArg: Boolean, $fourthArg: Float){serviceTwo(serviceTwoArg: $secondArg){fieldTwo} secondServiceTwo(secondServiceTwoArg: $fourthArg){fieldTwo}}","variables":{"fourthArg":`),
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"fourthArg"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`,"secondArg":`),
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"secondArg"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`}}}`),
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							Input:      `{"url":"https://service.two","body":{"query":"query($secondArg: Boolean, $fourthArg: Float){serviceTwo(serviceTwoArg: $secondArg){fieldTwo} secondServiceTwo(secondServiceTwoArg: $fourthArg){fieldTwo}}","variables":{"fourthArg":$$1$$,"secondArg":$$0$$}}}`,
							DataSource: serviceTwo,
							Variables: NewVariables(
								&ContextVariable{
									Path: []string{"secondArg"},
								},
								&ContextVariable{
									Path: []string{"fourthArg"},
								},
							),
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}, "query"),
				),
				SingleWithPath(&SingleFetch{
					InputTemplate: InputTemplate{
						Segments: []TemplateSegment{
							{
								SegmentType: StaticSegmentType,
								Data:        []byte(`{"url":"https://service.one","body":{"query":"{serviceOne {fieldOne}}"}}`),
							},
						},
					},
					FetchConfiguration: FetchConfiguration{
						Input:      `{"url":"https://service.one","body":{"query":"{serviceOne {fieldOne}}"}}`,
						DataSource: nestedServiceOne,
						Variables:  Variables{},
						PostProcessing: PostProcessingConfiguration{
							SelectResponseDataPath: []string{"data"},
						},
					},
				}, "query", ObjectPath("serviceTwo")),
			),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("serviceOne"),
						Value: &Object{
							Path: []string{"serviceOne"},
							Fields: []*Field{
								{
									Name: []byte("fieldOne"),
									Value: &String{
										Path: []string{"fieldOne"},
									},
								},
							},
						},
					},
					{
						Name: []byte("serviceTwo"),
						Value: &Object{
							Path: []string{"serviceTwo"},
							Fields: []*Field{
								{
									Name: []byte("fieldTwo"),
									Value: &String{
										Path: []string{"fieldTwo"},
									},
								},
								{
									Name: []byte("serviceOneResponse"),
									Value: &Object{
										Path: []string{"serviceOne"},
										Fields: []*Field{
											{
												Name: []byte("fieldOne"),
												Value: &String{
													Path: []string{"fieldOne"},
												},
											},
										},
									},
								},
							},
						},
					},
					{
						Name: []byte("anotherServiceOne"),
						Value: &Object{
							Path: []string{"anotherServiceOne"},
							Fields: []*Field{
								{
									Name: []byte("fieldOne"),
									Value: &String{
										Path: []string{"fieldOne"},
									},
								},
							},
						},
					},
					{
						Name: []byte("secondServiceTwo"),
						Value: &Object{
							Path: []string{"secondServiceTwo"},
							Fields: []*Field{
								{
									Name: []byte("fieldTwo"),
									Value: &String{
										Path: []string{"fieldTwo"},
									},
								},
							},
						},
					},
					{
						Name: []byte("reusingServiceOne"),
						Value: &Object{
							Path: []string{"reusingServiceOne"},
							Fields: []*Field{
								{
									Name: []byte("fieldOne"),
									Value: &String{
										Path: []string{"fieldOne"},
									},
								},
							},
						},
					},
				},
			},
		}
		resolveCtx := NewContext(context.Background())
		resolveCtx.Variables = astjson.MustParseBytes([]byte(`{"firstArg":"firstArgValue","thirdArg":123,"secondArg": true, "fourthArg": 12.34}`))
		return res, *resolveCtx, `{"data":{"serviceOne":{"fieldOne":"fieldOneValue"},"serviceTwo":{"fieldTwo":"fieldTwoValue","serviceOneResponse":{"fieldOne":"fieldOneValue"}},"anotherServiceOne":{"fieldOne":"anotherFieldOneValue"},"secondServiceTwo":{"fieldTwo":"secondFieldTwoValue"},"reusingServiceOne":{"fieldOne":"reUsingFieldOneValue"}}}`
	}))
	t.Run("federation", func(t *testing.T) {
		t.Run("federation with batch", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
			userService := NewMockDataSource(ctrl)
			userService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"me":{"id":"1234","username":"Me","__typename": "User"}}}`), nil
				})

			reviewsService := NewMockDataSource(ctrl)
			reviewsService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"__typename":"User","id":"1234"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities": [{"__typename":"User","reviews": [{"body": "A highly effective form of birth control.","product": {"upc": "top-1","__typename": "Product"}},{"body": "Fedoras are one of the most fashionable hats around and can look great with a variety of outfits.","product": {"upc": "top-2","__typename": "Product"}}]}]}}`), nil
				})

			productService := NewMockDataSource(ctrl)
			productService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[{"__typename":"Product","upc":"top-1"},{"__typename":"Product","upc":"top-2"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities": [{"name": "Trilby"},{"name": "Fedora"}]}}`), nil
				})

			return &GraphQLResponse{
				Fetches: Sequence(
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: userService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}, "query"),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:  VariableSegmentType,
									VariableKind: ResolvableObjectVariableKind,
									Renderer: NewGraphQLVariableResolveRenderer(&Object{
										Fields: []*Field{
											{
												Name: []byte("__typename"),
												Value: &String{
													Path: []string{"__typename"},
												},
											},
											{
												Name: []byte("id"),
												Value: &String{
													Path: []string{"id"},
												},
											},
										},
									}),
								},
								{
									Data:        []byte(`]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: reviewsService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities", "0"},
							},
						},
					}, "query.me", ObjectPath("me")),
					SingleWithPath(&SingleFetch{
						FetchConfiguration: FetchConfiguration{
							DataSource: productService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities"},
							},
						},
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:  VariableSegmentType,
									VariableKind: ResolvableObjectVariableKind,
									Renderer: NewGraphQLVariableResolveRenderer(&Array{
										Item: &Object{
											Fields: []*Field{
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
											},
										},
									}),
								},
								{
									Data:        []byte(`}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
					}, "query.me.reviews.@.product", ObjectPath("me"), ArrayPath("reviews"), ObjectPath("product")),
				),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("me"),
							Value: &Object{
								Path:     []string{"me"},
								Nullable: true,
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
									{
										Name: []byte("username"),
										Value: &String{
											Path: []string{"username"},
										},
									},
									{
										Name: []byte("reviews"),
										Value: &Array{
											Path:     []string{"reviews"},
											Nullable: true,
											Item: &Object{
												Nullable: true,
												Fields: []*Field{
													{
														Name: []byte("body"),
														Value: &String{
															Path: []string{"body"},
														},
													},
													{
														Name: []byte("product"),
														Value: &Object{
															Path: []string{"product"},
															Fields: []*Field{
																{
																	Name: []byte("upc"),
																	Value: &String{
																		Path: []string{"upc"},
																	},
																},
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
			}, *NewContext(context.Background()), `{"data":{"me":{"id":"1234","username":"Me","reviews":[{"body":"A highly effective form of birth control.","product":{"upc":"top-1","name":"Trilby"}},{"body":"Fedoras are one of the most fashionable hats around and can look great with a variety of outfits.","product":{"upc":"top-2","name":"Fedora"}}]}}}`
		}))
		t.Run("federation with merge paths", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
			userService := NewMockDataSource(ctrl)
			userService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"me":{"id":"1234","username":"Me","__typename": "User"}}}`), nil
				})

			reviewsService := NewMockDataSource(ctrl)
			reviewsService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"__typename":"User","id":"1234"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities": [{"__typename":"User","reviews": [{"body": "A highly effective form of birth control.","product": {"upc": "top-1","__typename": "Product"}},{"body": "Fedoras are one of the most fashionable hats around and can look great with a variety of outfits.","product": {"upc": "top-2","__typename": "Product"}}]}]}}`), nil
				})

			productService := NewMockDataSource(ctrl)
			productService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[{"__typename":"Product","upc":"top-1"},{"__typename":"Product","upc":"top-2"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities": [{"name": "Trilby"},{"name": "Fedora"}]}}`), nil
				})

			return &GraphQLResponse{
				Fetches: Sequence(
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: userService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}, "query"),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:  VariableSegmentType,
									VariableKind: ResolvableObjectVariableKind,
									Renderer: NewGraphQLVariableResolveRenderer(&Object{
										Fields: []*Field{
											{
												Name: []byte("__typename"),
												Value: &String{
													Path: []string{"__typename"},
												},
											},
											{
												Name: []byte("id"),
												Value: &String{
													Path: []string{"id"},
												},
											},
										},
									}),
								},
								{
									Data:        []byte(`]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: reviewsService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities", "0"},
							},
						},
					}, "query.me", ObjectPath("me")),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:  VariableSegmentType,
									VariableKind: ResolvableObjectVariableKind,
									Renderer: NewGraphQLVariableResolveRenderer(&Array{
										Item: &Object{
											Fields: []*Field{
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
											},
										},
									}),
								},
								{
									Data:        []byte(`}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: productService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities"},
								MergePath:              []string{"data"},
							},
						},
					}, "query.me.reviews.@.product", ObjectPath("me"), ArrayPath("reviews"), ObjectPath("product")),
				),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("me"),
							Value: &Object{
								Path:     []string{"me"},
								Nullable: true,
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
									{
										Name: []byte("username"),
										Value: &String{
											Path: []string{"username"},
										},
									},
									{
										Name: []byte("reviews"),
										Value: &Array{
											Path:     []string{"reviews"},
											Nullable: true,
											Item: &Object{
												Nullable: true,
												Fields: []*Field{
													{
														Name: []byte("body"),
														Value: &String{
															Path: []string{"body"},
														},
													},
													{
														Name: []byte("product"),
														Value: &Object{
															Path: []string{"product"},
															Fields: []*Field{
																{
																	Name: []byte("upc"),
																	Value: &String{
																		Path: []string{"upc"},
																	},
																},
																{
																	Name: []byte("name"),
																	Value: &String{
																		Path: []string{"data", "name"},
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
			}, *NewContext(context.Background()), `{"data":{"me":{"id":"1234","username":"Me","reviews":[{"body":"A highly effective form of birth control.","product":{"upc":"top-1","name":"Trilby"}},{"body":"Fedoras are one of the most fashionable hats around and can look great with a variety of outfits.","product":{"upc":"top-2","name":"Fedora"}}]}}}`
		}))
		t.Run("federation with null response", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
			userService := NewMockDataSource(ctrl)
			userService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"me":{"id":"1234","username":"Me","__typename": "User"}}}`), nil
				})

			reviewsService := NewMockDataSource(ctrl)
			reviewsService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"id":"1234","__typename":"User"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities":[{"reviews": [
						{"body": "foo","product": {"upc": "top-1","__typename": "Product"}},
						{"body": "bar","product": {"upc": "top-2","__typename": "Product"}},
						{"body": "baz","product": null},
						{"body": "bat","product": {"upc": "top-4","__typename": "Product"}},
						{"body": "bal","product": {"upc": "top-5","__typename": "Product"}},
						{"body": "ban","product": {"upc": "top-6","__typename": "Product"}}
]}]}}`), nil
				})

			productService := NewMockDataSource(ctrl)
			productService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[{"upc":"top-1","__typename":"Product"},{"upc":"top-2","__typename":"Product"},{"upc":"top-4","__typename":"Product"},{"upc":"top-5","__typename":"Product"},{"upc":"top-6","__typename":"Product"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities":[{"name":"Trilby"},{"name":"Fedora"},{"name":"Boater"},{"name":"Top Hat"},{"name":"Bowler"}]}}`), nil
				})

			return &GraphQLResponse{
				Fetches: Sequence(
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: userService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}, "query"),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:  VariableSegmentType,
									VariableKind: ResolvableObjectVariableKind,
									Renderer: NewGraphQLVariableResolveRenderer(&Object{
										Fields: []*Field{
											{
												Name: []byte("id"),
												Value: &String{
													Path: []string{"id"},
												},
											},
											{
												Name: []byte("__typename"),
												Value: &String{
													Path: []string{"__typename"},
												},
											},
										},
									}),
								},
								{
									Data:        []byte(`]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
							SetTemplateOutputToNullOnVariableNull: true,
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: reviewsService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities", "0"},
							},
						},
					}, "query.me", ObjectPath("me")),
					SingleWithPath(&BatchEntityFetch{
						DataSource: productService,
						Input: BatchInput{
							Header: InputTemplate{
								Segments: []TemplateSegment{
									{
										Data:        []byte(`{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[`),
										SegmentType: StaticSegmentType,
									},
								},
							},
							Items: []InputTemplate{
								{
									Segments: []TemplateSegment{
										{
											SegmentType:  VariableSegmentType,
											VariableKind: ResolvableObjectVariableKind,
											Renderer: NewGraphQLVariableResolveRenderer(&Object{
												Fields: []*Field{
													{
														Name: []byte("upc"),
														Value: &String{
															Path: []string{"upc"},
														},
													},
													{
														Name: []byte("__typename"),
														Value: &String{
															Path: []string{"__typename"},
														},
													},
												},
											}),
										},
									},
								},
							},
							SkipNullItems: true,
							SkipErrItems:  true,
							Separator: InputTemplate{
								Segments: []TemplateSegment{
									{
										Data:        []byte(`,`),
										SegmentType: StaticSegmentType,
									},
								},
							},
							Footer: InputTemplate{
								Segments: []TemplateSegment{
									{
										Data:        []byte(`]}}}`),
										SegmentType: StaticSegmentType,
									},
								},
							},
						},
						PostProcessing: PostProcessingConfiguration{
							SelectResponseDataPath:   []string{"data", "_entities"},
							SelectResponseErrorsPath: []string{"errors"},
						},
					}, "query.me.reviews.@.product", ObjectPath("me"), ArrayPath("reviews"), ObjectPath("product")),
				),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("me"),
							Value: &Object{
								Path:     []string{"me"},
								Nullable: true,
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
									{
										Name: []byte("username"),
										Value: &String{
											Path: []string{"username"},
										},
									},
									{
										Name: []byte("reviews"),
										Value: &Array{
											Path:     []string{"reviews"},
											Nullable: true,
											Item: &Object{
												Nullable: true,
												Fields: []*Field{
													{
														Name: []byte("body"),
														Value: &String{
															Path: []string{"body"},
														},
													},
													{
														Name: []byte("product"),
														Value: &Object{
															Nullable: true,
															Path:     []string{"product"},
															Fields: []*Field{
																{
																	Name: []byte("upc"),
																	Value: &String{
																		Path: []string{"upc"},
																	},
																},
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
			}, *NewContext(context.Background()), `{"data":{"me":{"id":"1234","username":"Me","reviews":[{"body":"foo","product":{"upc":"top-1","name":"Trilby"}},{"body":"bar","product":{"upc":"top-2","name":"Fedora"}},{"body":"baz","product":null},{"body":"bat","product":{"upc":"top-4","name":"Boater"}},{"body":"bal","product":{"upc":"top-5","name":"Top Hat"}},{"body":"ban","product":{"upc":"top-6","name":"Bowler"}}]}}}`
		}))
		t.Run("federation with fetch error", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
			userService := NewMockDataSource(ctrl)
			userService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"me": {"id": "1234","username": "Me","__typename": "User"}}}`), nil
				})

			reviewsService := NewMockDataSource(ctrl)
			reviewsService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"id":"1234","__typename":"User"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities":[{"reviews":[{"body": "A highly effective form of birth control.","product":{"upc": "top-1","__typename":"Product"}},{"body":"Fedoras are one of the most fashionable hats around and can look great with a variety of outfits.","product":{"upc":"top-2","__typename":"Product"}}]}]}}`), nil
				})

			productService := NewMockDataSource(ctrl)
			productService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[{"upc":"top-1","__typename":"Product"},{"upc":"top-2","__typename":"Product"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"errors":[{"message":"errorMessage"}]}`), nil
				})

			return &GraphQLResponse{
				Fetches: Sequence(
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: userService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath:   []string{"data"},
								SelectResponseErrorsPath: []string{"errors"},
							},
						},
					}, "query"),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"id":"`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ObjectVariableKind,
									VariableSourcePath: []string{"id"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									Data:        []byte(`","__typename":"User"}]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: reviewsService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities", "0"},
							},
						},
					}, "query.me", ObjectPath("me")),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ResolvableObjectVariableKind,
									VariableSourcePath: []string{"upc"},
									Renderer: NewGraphQLVariableResolveRenderer(&Array{
										Item: &Object{
											Fields: []*Field{
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
											},
										},
									}),
								},
								{
									Data:        []byte(`}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: productService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities"},
							},
						},
					}, "query.me.reviews.@.product", ObjectPath("me"), ArrayPath("reviews"), ObjectPath("product")),
				),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("me"),
							Value: &Object{
								Path:     []string{"me"},
								Nullable: true,
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
									{
										Name: []byte("username"),
										Value: &String{
											Path: []string{"username"},
										},
									},
									{
										Name: []byte("reviews"),
										Value: &Array{
											Path:     []string{"reviews"},
											Nullable: true,
											Item: &Object{
												Nullable: true,
												Fields: []*Field{
													{
														Name: []byte("body"),
														Value: &String{
															Path: []string{"body"},
														},
													},
													{
														Name: []byte("product"),
														Value: &Object{
															Path: []string{"product"},
															Fields: []*Field{
																{
																	Name: []byte("upc"),
																	Value: &String{
																		Path: []string{"upc"},
																	},
																},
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
			}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph at Path 'query.me.reviews.@.product', Reason: no data or errors in response."},{"message":"Cannot return null for non-nullable field 'Query.me.reviews.product.name'.","path":["me","reviews",0,"product","name"]},{"message":"Cannot return null for non-nullable field 'Query.me.reviews.product.name'.","path":["me","reviews",1,"product","name"]}],"data":{"me":{"id":"1234","username":"Me","reviews":[null,null]}}}`
		}))
		t.Run("federation with fetch error and non null fields inside an array", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
			userService := NewMockDataSource(ctrl)
			userService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"me": {"id": "1234","username": "Me","__typename": "User"}}}`), nil
				})

			reviewsService := NewMockDataSource(ctrl)
			reviewsService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"id":"1234","__typename":"User"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities":[{"reviews":[{"body": "A highly effective form of birth control.","product":{"upc": "top-1","__typename":"Product"}},{"body":"Fedoras are one of the most fashionable hats around and can look great with a variety of outfits.","product":{"upc":"top-2","__typename":"Product"}}]}]}}`), nil
				})

			productService := NewMockDataSource(ctrl)
			productService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[{"upc":"top-1","__typename":"Product"},{"upc":"top-2","__typename":"Product"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"errors":[{"message":"errorMessage"}]}`), nil
				})

			return &GraphQLResponse{
				Fetches: Sequence(
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: userService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}, "query"),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"id":"`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ObjectVariableKind,
									VariableSourcePath: []string{"id"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									Data:        []byte(`","__typename":"User"}]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: reviewsService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities", "0"},
							},
						},
					}, "query.me", ObjectPath("me")),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ResolvableObjectVariableKind,
									VariableSourcePath: []string{"upc"},
									Renderer: NewGraphQLVariableResolveRenderer(&Array{
										Item: &Object{
											Fields: []*Field{
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
											},
										},
									}),
								},
								{
									Data:        []byte(`}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: productService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities"},
							},
						},
					}, "query.me.reviews.@.product", ObjectPath("me"), ArrayPath("reviews"), ObjectPath("product")),
				),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("me"),
							Value: &Object{
								Path:     []string{"me"},
								Nullable: true,
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
									{
										Name: []byte("username"),
										Value: &String{
											Path: []string{"username"},
										},
									},
									{
										Name: []byte("reviews"),
										Value: &Array{
											Path:     []string{"reviews"},
											Nullable: true,
											Item: &Object{
												Fields: []*Field{
													{
														Name: []byte("body"),
														Value: &String{
															Path: []string{"body"},
														},
													},
													{
														Name: []byte("product"),
														Value: &Object{
															Path: []string{"product"},
															Fields: []*Field{
																{
																	Name: []byte("upc"),
																	Value: &String{
																		Path: []string{"upc"},
																	},
																},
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
			}, *NewContext(context.Background()), `{"errors":[{"message":"Failed to fetch from Subgraph at Path 'query.me.reviews.@.product', Reason: no data or errors in response."},{"message":"Cannot return null for non-nullable field 'Query.me.reviews.product.name'.","path":["me","reviews",0,"product","name"]}],"data":{"me":{"id":"1234","username":"Me","reviews":null}}}`
		}))
		t.Run("federation with optional variable", testFn(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
			userService := NewMockDataSource(ctrl)
			userService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:8080/query","body":{"query":"{me {id}}"}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"me":{"id":"1234","__typename":"User"}}}`), nil
				})

			employeeService := NewMockDataSource(ctrl)
			employeeService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:8081/query","body":{"query":"query($representations: [_Any!]!, $companyId: ID!){_entities(representations: $representations){... on User {employment(companyId: $companyId){id}}}}","variables":{"companyId":"abc123","representations":[{"id":"1234","__typename":"User"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities":[{"employment":{"id":"xyz987"}}]}}`), nil
				})

			timeService := NewMockDataSource(ctrl)
			timeService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					expected := `{"method":"POST","url":"http://localhost:8082/query","body":{"query":"query($representations: [_Any!]!, $date: LocalTime){_entities(representations: $representations){... on Employee {times(date: $date){id employee {id} start end}}}}","variables":{"date":null,"representations":[{"id":"xyz987","__typename":"Employee"}]}}}`
					assert.Equal(t, expected, actual)
					return []byte(`{"data":{"_entities":[{"times":[{"id": "t1","employee":{"id":"xyz987"},"start":"2022-11-02T08:00:00","end":"2022-11-02T12:00:00"}]}]}}`), nil
				})

			res := &GraphQLResponse{
				Fetches: Sequence(
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:8080/query","body":{"query":"{me {id}}"}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: userService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data"},
							},
						},
					}, "query"),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:8081/query","body":{"query":"query($representations: [_Any!]!, $companyId: ID!){_entities(representations: $representations){... on User {employment(companyId: $companyId){id}}}}","variables":{"companyId":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"companyId"},
									Renderer:           NewJSONVariableRenderer(),
								},
								{
									Data:        []byte(`,"representations":[{"id":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ObjectVariableKind,
									VariableSourcePath: []string{"id"},
									Renderer:           NewJSONVariableRenderer(),
								},
								{
									Data:        []byte(`,"__typename":"User"}]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
							SetTemplateOutputToNullOnVariableNull: true,
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: employeeService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities", "0"},
							},
						},
					}, "query.me", ObjectPath("me")),
					SingleWithPath(&SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://localhost:8082/query","body":{"query":"query($representations: [_Any!]!, $date: LocalTime){_entities(representations: $representations){... on Employee {times(date: $date){id employee {id} start end}}}}","variables":{"date":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"date"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									Data:        []byte(`,"representations":[{"id":`),
									SegmentType: StaticSegmentType,
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ObjectVariableKind,
									VariableSourcePath: []string{"id"},
									Renderer:           NewJSONVariableRenderer(),
								},
								{
									Data:        []byte(`,"__typename":"Employee"}]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
							SetTemplateOutputToNullOnVariableNull: true,
						},
						FetchConfiguration: FetchConfiguration{
							DataSource: timeService,
							PostProcessing: PostProcessingConfiguration{
								SelectResponseDataPath: []string{"data", "_entities", "0"},
							},
						},
					}, "query.me.employment", ObjectPath("me"), ObjectPath("employment")),
				),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("me"),
							Value: &Object{
								Nullable: false,
								Path:     []string{"me"},
								Fields: []*Field{
									{
										Name: []byte("employment"),
										Value: &Object{
											Nullable: false,
											Path:     []string{"employment"},
											Fields: []*Field{
												{
													Name: []byte("id"),
													Value: &String{
														Path:     []string{"id"},
														Nullable: false,
													},
												},
												{
													Name: []byte("times"),
													Value: &Array{
														Path:     []string{"times"},
														Nullable: false,
														Item: &Object{
															Nullable: true,
															Fields: []*Field{
																{
																	Name:  []byte("id"),
																	Value: &String{Path: []string{"id"}},
																},
																{
																	Name: []byte("employee"),
																	Value: &Object{
																		Path: []string{"employee"},
																		Fields: []*Field{
																			{
																				Name: []byte("id"),
																				Value: &String{
																					Path: []string{"id"},
																				},
																			},
																		},
																	},
																},
																{
																	Name:  []byte("start"),
																	Value: &String{Path: []string{"start"}},
																},
																{
																	Name: []byte("end"),
																	Value: &String{
																		Path:     []string{"end"},
																		Nullable: true,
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
			resolveCtx := NewContext(context.Background())
			resolveCtx.Variables = astjson.MustParseBytes([]byte(`{"companyId":"abc123","date":null}`))
			return res, *resolveCtx, `{"data":{"me":{"employment":{"id":"xyz987","times":[{"id":"t1","employee":{"id":"xyz987"},"start":"2022-11-02T08:00:00","end":"2022-11-02T12:00:00"}]}}}}`
		}))
	})
}

// testFnArena is a helper function for testing ArenaResolveGraphQLResponse
func testFnArena(fn func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string)) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		ctrl := gomock.NewController(t)
		rCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newResolver(rCtx)
		node, ctx, expectedOutput := fn(t, ctrl)

		if node.Info == nil {
			node.Info = &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
			}
		}

		if t.Skipped() {
			return
		}

		buf := &bytes.Buffer{}
		_, err := r.ArenaResolveGraphQLResponse(ctx, node, buf)
		assert.NoError(t, err)
		assert.Equal(t, expectedOutput, buf.String())
		ctrl.Finish()
	}
}

func TestResolver_ArenaResolveGraphQLResponse(t *testing.T) {
	t.Run("empty graphql response", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Data: &Object{
				Nullable: true,
			},
		}, resolveCtx, `{"data":{}}`
	}))

	t.Run("simple data source", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id":"1","name":"Jens","registered":true}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &String{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("registered"),
									Value: &Boolean{
										Path:     []string{"registered"},
										Nullable: false,
									},
								},
							},
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"user":{"id":"1","name":"Jens","registered":true}}}`
	}))

	t.Run("array of strings", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"strings": ["Alex", "true", "123"]}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("strings"),
						Value: &Array{
							Path: []string{"strings"},
							Item: &String{
								Nullable: false,
							},
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"strings":["Alex","true","123"]}}`
	}))

	t.Run("array of objects", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"friends":[{"id":1,"name":"Alex"},{"id":2,"name":"Patric"}]}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("friends"),
						Value: &Array{
							Path: []string{"friends"},
							Item: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &Integer{
											Path:     []string{"id"},
											Nullable: false,
										},
									},
									{
										Name: []byte("name"),
										Value: &String{
											Path:     []string{"name"},
											Nullable: false,
										},
									},
								},
							},
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"friends":[{"id":1,"name":"Alex"},{"id":2,"name":"Patric"}]}}`
	}))

	t.Run("nested objects", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id":"1","name":"Jens","pet":{"name":"Barky","kind":"Dog"}}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &String{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("pet"),
									Value: &Object{
										Path: []string{"pet"},
										Fields: []*Field{
											{
												Name: []byte("name"),
												Value: &String{
													Path:     []string{"name"},
													Nullable: false,
												},
											},
											{
												Name: []byte("kind"),
												Value: &String{
													Path:     []string{"kind"},
													Nullable: false,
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
		}, resolveCtx, `{"data":{"user":{"id":"1","name":"Jens","pet":{"name":"Barky","kind":"Dog"}}}}`
	}))

	t.Run("scalar types", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"int": 12345, "float": 3.5, "str":"value", "bool": true}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("int"),
						Value: &Integer{
							Path:     []string{"int"},
							Nullable: false,
						},
					},
					{
						Name: []byte("float"),
						Value: &Float{
							Path:     []string{"float"},
							Nullable: false,
						},
					},
					{
						Name: []byte("str"),
						Value: &String{
							Path:     []string{"str"},
							Nullable: false,
						},
					},
					{
						Name: []byte("bool"),
						Value: &Boolean{
							Path:     []string{"bool"},
							Nullable: false,
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"int":12345,"float":3.5,"str":"value","bool":true}}`
	}))

	t.Run("null field", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Data: &Object{
				Fields: []*Field{
					{
						Name:  []byte("foo"),
						Value: &Null{},
					},
				},
			},
		}, resolveCtx, `{"data":{"foo":null}}`
	}))

	t.Run("__typename field", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"id":1,"name":"Jannik","__typename":"User"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user"),
						Value: &Object{
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &Integer{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
								{
									Name: []byte("__typename"),
									Value: &String{
										Path:       []string{"__typename"},
										Nullable:   false,
										IsTypeName: true,
									},
								},
							},
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"user":{"id":1,"name":"Jannik","__typename":"User"}}}`
	}))

	t.Run("multiple fetches", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"user1":{"id":1,"name":"User1"},"user2":{"id":2,"name":"User2"}}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("user1"),
						Value: &Object{
							Path: []string{"user1"},
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &Integer{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
							},
						},
					},
					{
						Name: []byte("user2"),
						Value: &Object{
							Path: []string{"user2"},
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &Integer{
										Path:     []string{"id"},
										Nullable: false,
									},
								},
								{
									Name: []byte("name"),
									Value: &String{
										Path:     []string{"name"},
										Nullable: false,
									},
								},
							},
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"user1":{"id":1,"name":"User1"},"user2":{"id":2,"name":"User2"}}}`
	}))

	t.Run("with variables", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), []byte(`{"id":1}`)).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"name":"Jens"}`), nil
			})
		resolveCtx := NewContext(context.Background())
		resolveCtx.Variables = astjson.MustParseBytes([]byte(`{"id":1}`))
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: mockDataSource},
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							Data:        []byte(`{"id":`),
							SegmentType: StaticSegmentType,
						},
						{
							Data:               []byte(`{{.arguments.id}}`),
							SegmentType:        VariableSegmentType,
							VariableKind:       ContextVariableKind,
							VariableSourcePath: []string{"id"},
							Renderer:           NewPlainVariableRenderer(),
						},
						{
							Data:        []byte(`}`),
							SegmentType: StaticSegmentType,
						},
					},
				},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: false,
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"name":"Jens"}}`
	}))

	t.Run("error handling", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return nil, errors.New("data source error")
			})
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: mockDataSource},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path:     []string{"name"},
							Nullable: false,
						},
					},
				},
			},
		}, resolveCtx, `{"errors":[{"message":"Failed to fetch from Subgraph."}],"data":null}`
	}))

	t.Run("bigint handling", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		return &GraphQLResponse{
			Fetches: Single(&SingleFetch{
				FetchConfiguration: FetchConfiguration{DataSource: FakeDataSource(`{"n": 12345, "ns_small": "12346", "ns_big": "1152921504606846976"}`)},
			}),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("n"),
						Value: &BigInt{
							Path:     []string{"n"},
							Nullable: false,
						},
					},
					{
						Name: []byte("ns_small"),
						Value: &BigInt{
							Path:     []string{"ns_small"},
							Nullable: false,
						},
					},
					{
						Name: []byte("ns_big"),
						Value: &BigInt{
							Path:     []string{"ns_big"},
							Nullable: false,
						},
					},
				},
			},
		}, resolveCtx, `{"data":{"n":12345,"ns_small":"12346","ns_big":"1152921504606846976"}}`
	}))

	t.Run("skip loader", testFnArena(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx *Context, expectedOutput string) {
		resolveCtx := NewContext(context.Background())
		resolveCtx.ExecutionOptions = ExecutionOptions{SkipLoader: true}
		return &GraphQLResponse{
			Data: &Object{
				Fields: []*Field{
					{
						Name:  []byte("static"),
						Value: &Null{},
					},
				},
			},
		}, resolveCtx, `{"data":null}`
	}))
}

func TestResolver_ArenaResolveGraphQLResponse_RequestDeduplication(t *testing.T) {
	rCtx := t.Context()
	r := newResolver(rCtx)

	ds := newBlockingDataSource([]byte(`{"value":"slow"}`))
	defer ds.Release()

	response := &GraphQLResponse{
		Info: &GraphQLResponseInfo{
			OperationType: ast.OperationTypeQuery,
		},
		Fetches: Single(&SingleFetch{
			FetchConfiguration: FetchConfiguration{
				DataSource: ds,
			},
		}),
		Data: &Object{
			Fields: []*Field{
				{
					Name: []byte("value"),
					Value: &String{
						Path:     []string{"value"},
						Nullable: false,
					},
				},
			},
		},
	}

	ctxTemplateBase := NewContext(context.Background())
	ctxTemplateBase.Request.ID = 42
	ctxTemplateBase.VariablesHash = 1337
	ctxTemplate := *ctxTemplateBase

	const requestCount = 3

	type result struct {
		info   *GraphQLResolveInfo
		output string
		err    error
	}

	results := make([]result, requestCount)

	var wg sync.WaitGroup
	wg.Add(requestCount)

	leaderWriter := newBlockingWriter()

	go func() {
		defer wg.Done()
		ctx := ctxTemplate
		info, err := r.ArenaResolveGraphQLResponse(&ctx, response, leaderWriter)
		results[0] = result{info: info, output: leaderWriter.String(), err: err}
	}()

	select {
	case <-ds.Ready():
	case <-time.After(time.Second):
		t.Fatalf("timeout waiting for leader data source load")
	}

	for i := 1; i < requestCount; i++ {
		go func(i int) {
			defer wg.Done()
			ctx := ctxTemplate
			buf := &bytes.Buffer{}
			info, err := r.ArenaResolveGraphQLResponse(&ctx, response, buf)
			results[i] = result{info: info, output: buf.String(), err: err}
		}(i)
	}

	// Wait until all followers have entered the singleflight (called LoadOrStore)
	// before releasing the data source. This guarantees they join the leader's
	// inflight request rather than creating their own.
	waitForFollowerCount(t, r, int32(requestCount-1))

	ds.Release()

	select {
	case <-leaderWriter.Ready():
	case <-time.After(time.Second):
		t.Fatalf("timeout waiting for leader to start writing response")
	}

	leaderWriter.Release()
	wg.Wait()

	for _, res := range results {
		require.NoError(t, res.err)
		require.NotNil(t, res.info)
	}

	assert.False(t, results[0].info.ResolveDeduplicated)

	expectedOutput := results[0].output
	require.NotEmpty(t, expectedOutput)

	for i := 1; i < requestCount; i++ {
		assert.True(t, results[i].info.ResolveDeduplicated)
		assert.Equal(t, expectedOutput, results[i].output)
	}
}

func TestResolver_ArenaResolveGraphQLResponse_RequestDeduplication_SharedData(t *testing.T) {
	rCtx := t.Context()
	r := newResolver(rCtx)

	ds := newBlockingDataSource([]byte(`{"value":"slow"}`))
	defer ds.Release()

	response := &GraphQLResponse{
		Info: &GraphQLResponseInfo{
			OperationType: ast.OperationTypeQuery,
		},
		Fetches: Single(&SingleFetch{
			FetchConfiguration: FetchConfiguration{
				DataSource: ds,
			},
		}),
		Data: &Object{
			Fields: []*Field{
				{
					Name: []byte("value"),
					Value: &String{
						Path:     []string{"value"},
						Nullable: false,
					},
				},
			},
		},
	}

	type sharedHeaders struct {
		CacheControl string
	}

	// Tracks which contexts received shared data
	var followerData sync.Map

	ctxTemplateBase := NewContext(context.Background())
	ctxTemplateBase.Request.ID = 42
	ctxTemplateBase.VariablesHash = 1337

	const requestCount = 3

	type result struct {
		info   *GraphQLResolveInfo
		output string
		err    error
	}

	results := make([]result, requestCount)

	var wg sync.WaitGroup
	wg.Add(requestCount)

	leaderWriter := newBlockingWriter()

	go func() {
		defer wg.Done()
		ctx := *ctxTemplateBase
		SetDeduplicationCallbacks(&ctx,
			func(ctx context.Context) *sharedHeaders {
				return &sharedHeaders{CacheControl: "max-age=120"}
			},
			func(ctx context.Context, data *sharedHeaders) {
				followerData.Store("leader", data)
			},
		)
		info, err := r.ArenaResolveGraphQLResponse(&ctx, response, leaderWriter)
		results[0] = result{info: info, output: leaderWriter.String(), err: err}
	}()

	select {
	case <-ds.Ready():
	case <-time.After(time.Second):
		t.Fatalf("timeout waiting for leader data source load")
	}

	for i := 1; i < requestCount; i++ {
		go func(i int) {
			defer wg.Done()
			ctx := *ctxTemplateBase
			SetDeduplicationCallbacks(&ctx,
				func(ctx context.Context) *sharedHeaders {
					return &sharedHeaders{CacheControl: "max-age=120"}
				},
				func(ctx context.Context, data *sharedHeaders) {
					followerData.Store(i, data)
				},
			)
			buf := &bytes.Buffer{}
			info, err := r.ArenaResolveGraphQLResponse(&ctx, response, buf)
			results[i] = result{info: info, output: buf.String(), err: err}
		}(i)
	}

	// Wait until all followers have entered the singleflight (called LoadOrStore)
	// before releasing the data source. This guarantees they join the leader's
	// inflight request rather than creating their own.
	waitForFollowerCount(t, r, int32(requestCount-1))

	ds.Release()

	select {
	case <-leaderWriter.Ready():
	case <-time.After(time.Second):
		t.Fatalf("timeout waiting for leader to start writing response")
	}

	leaderWriter.Release()
	wg.Wait()

	for _, res := range results {
		require.NoError(t, res.err)
		require.NotNil(t, res.info)
	}

	assert.False(t, results[0].info.ResolveDeduplicated)

	// Leader should not have SetDeduplicationData called
	_, leaderReceived := followerData.Load("leader")
	assert.False(t, leaderReceived, "leader should not receive shared data via SetDeduplicationData")

	// Each follower should have received the shared data
	for i := 1; i < requestCount; i++ {
		assert.True(t, results[i].info.ResolveDeduplicated)
		data, ok := followerData.Load(i)
		require.True(t, ok, "follower %d should have received shared data", i)
		shared, ok := data.(*sharedHeaders)
		require.True(t, ok, "shared data should be *sharedHeaders")
		assert.Equal(t, "max-age=120", shared.CacheControl)
	}
}

func TestResolver_ApolloCompatibilityMode_FetchError(t *testing.T) {
	options := apolloCompatibilityOptions{
		valueCompletion:     true,
		suppressFetchErrors: true,
	}
	t.Run("simple fetch with fetch error suppression - empty response", testFnApolloCompatibility(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte("{}"), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{query{name}}"}}`),
							SegmentType: StaticSegmentType,
						},
					},
				},
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath:   []string{"data"},
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
			}, "query"),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path: []string{"name"},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"data":null,"extensions":{"valueCompletion":[{"message":"Cannot return null for non-nullable field Query.name.","path":["name"],"extensions":{"code":"INVALID_GRAPHQL"}}]}}`
	}, &options))

	t.Run("simple fetch with fetch error suppression - response with error", testFnApolloCompatibility(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		mockDataSource := NewMockDataSource(ctrl)
		mockDataSource.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				return []byte(`{"errors":[{"message":"Cannot query field 'name' on type 'Query'"}]}`), nil
			})
		return &GraphQLResponse{
			Fetches: SingleWithPath(&SingleFetch{
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{query{name}}"}}`),
							SegmentType: StaticSegmentType,
						},
					},
				},
				FetchConfiguration: FetchConfiguration{
					DataSource: mockDataSource,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath:   []string{"data"},
						SelectResponseErrorsPath: []string{"errors"},
					},
				},
			}, "query"),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("name"),
						Value: &String{
							Path: []string{"name"},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"Cannot query field 'name' on type 'Query'"}],"data":null}`
	}, &options))

	t.Run("complex fetch with fetch error suppression", testFnApolloCompatibility(func(t *testing.T, ctrl *gomock.Controller) (node *GraphQLResponse, ctx Context, expectedOutput string) {
		userService := NewMockDataSource(ctrl)
		userService.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				actual := string(input)
				expected := `{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`
				assert.Equal(t, expected, actual)
				return []byte(`{"data":{"me": {"id": "1234","username": "Me","__typename": "User"}}}`), nil
			})

		reviewsService := NewMockDataSource(ctrl)
		reviewsService.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				actual := string(input)
				expected := `{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"id":"1234","__typename":"User"}]}}}`
				assert.Equal(t, expected, actual)
				return []byte(`{"data":{"_entities":[{"reviews":[{"body": "A highly effective form of birth control.","product":{"upc": "top-1","__typename":"Product"}},{"body":"Fedoras are one of the most fashionable hats around and can look great with a variety of outfits.","product":{"upc":"top-2","__typename":"Product"}}]}]}}`), nil
			})

		productService := NewMockDataSource(ctrl)
		productService.EXPECT().
			Load(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
				actual := string(input)
				expected := `{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":[{"upc":"top-1","__typename":"Product"},{"upc":"top-2","__typename":"Product"}]}}}`
				assert.Equal(t, expected, actual)
				return []byte(`{"errors":[{"message":"errorMessage"}]}`), nil
			})

		return &GraphQLResponse{
			Fetches: Sequence(
				SingleWithPath(&SingleFetch{
					InputTemplate: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://localhost:4001","body":{"query":"{me {id username}}"}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					FetchConfiguration: FetchConfiguration{
						DataSource: userService,
						PostProcessing: PostProcessingConfiguration{
							SelectResponseDataPath: []string{"data"},
						},
					},
				}, "query"),
				SingleWithPath(&SingleFetch{
					InputTemplate: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://localhost:4002","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {reviews {body product {upc __typename}}}}}","variables":{"representations":[{"id":"`),
								SegmentType: StaticSegmentType,
							},
							{
								SegmentType:        VariableSegmentType,
								VariableKind:       ObjectVariableKind,
								VariableSourcePath: []string{"id"},
								Renderer:           NewPlainVariableRenderer(),
							},
							{
								Data:        []byte(`","__typename":"User"}]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					FetchConfiguration: FetchConfiguration{
						DataSource: reviewsService,
						PostProcessing: PostProcessingConfiguration{
							SelectResponseDataPath: []string{"data", "_entities", "0"},
						},
					},
				}, "query.me", ObjectPath("me")),
				SingleWithPath(&SingleFetch{
					InputTemplate: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://localhost:4003","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Product {name}}}","variables":{"representations":`),
								SegmentType: StaticSegmentType,
							},
							{
								SegmentType:        VariableSegmentType,
								VariableKind:       ResolvableObjectVariableKind,
								VariableSourcePath: []string{"upc"},
								Renderer: NewGraphQLVariableResolveRenderer(&Array{
									Item: &Object{
										Fields: []*Field{
											{
												Name: []byte("upc"),
												Value: &String{
													Path: []string{"upc"},
												},
											},
											{
												Name: []byte("__typename"),
												Value: &String{
													Path: []string{"__typename"},
												},
											},
										},
									},
								}),
							},
							{
								Data:        []byte(`}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					FetchConfiguration: FetchConfiguration{
						DataSource: productService,
						PostProcessing: PostProcessingConfiguration{
							SelectResponseDataPath:   []string{"data", "_entities"},
							SelectResponseErrorsPath: []string{"errors"},
						},
					},
				}, "query.me.reviews.@.product", ObjectPath("me"), ArrayPath("reviews"), ObjectPath("product")),
			),
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("me"),
						Value: &Object{
							Path:     []string{"me"},
							Nullable: true,
							Fields: []*Field{
								{
									Name: []byte("id"),
									Value: &String{
										Path: []string{"id"},
									},
								},
								{
									Name: []byte("username"),
									Value: &String{
										Path: []string{"username"},
									},
								},
								{
									Name: []byte("reviews"),
									Value: &Array{
										Path:     []string{"reviews"},
										Nullable: true,
										Item: &Object{
											Fields: []*Field{
												{
													Name: []byte("body"),
													Value: &String{
														Path: []string{"body"},
													},
												},
												{
													Name: []byte("product"),
													Value: &Object{
														Path: []string{"product"},
														Fields: []*Field{
															{
																Name: []byte("upc"),
																Value: &String{
																	Path: []string{"upc"},
																},
															},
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
										},
									},
								},
							},
						},
					},
				},
			},
		}, *NewContext(context.Background()), `{"errors":[{"message":"errorMessage"}],"data":{"me":{"id":"1234","username":"Me","reviews":null}}}`
	}, &options))
}

func TestResolver_WithHeader(t *testing.T) {
	cases := []struct {
		name, header, variable string
	}{
		{"header and variable are of equal case", "Authorization", "Authorization"},
		{"header is downcased and variable is uppercased", "authorization", "AUTHORIZATION"},
		{"header is uppercasesed and variable is downcased", "AUTHORIZATION", "authorization"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rCtx := t.Context()
			resolver := newResolver(rCtx)

			header := make(http.Header)
			header.Set(tc.header, "foo")
			ctx := &Context{
				ctx: context.Background(),
				Request: Request{
					Header: header,
				},
			}

			ctrl := gomock.NewController(t)
			fakeService := NewMockDataSource(ctrl)
			fakeService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					assert.Equal(t, "foo", actual)
					return []byte(`{"bar":"baz"}`), nil
				})

			out := &bytes.Buffer{}
			res := &GraphQLResponse{
				Info: &GraphQLResponseInfo{
					OperationType: ast.OperationTypeQuery,
				},
				Fetches: SingleWithPath(&SingleFetch{
					FetchConfiguration: FetchConfiguration{
						DataSource: fakeService,
					},
					InputTemplate: InputTemplate{
						Segments: []TemplateSegment{
							{
								SegmentType:        VariableSegmentType,
								VariableKind:       HeaderVariableKind,
								VariableSourcePath: []string{tc.variable},
							},
						},
					},
				}, "query"),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("bar"),
							Value: &String{
								Path: []string{"bar"},
							},
						},
					},
				},
			}
			_, err := resolver.ResolveGraphQLResponse(ctx, res, nil, out)
			assert.NoError(t, err)
			assert.Equal(t, `{"data":{"bar":"baz"}}`, out.String())
		})
	}
}

func TestResolver_WithVariableRemapping(t *testing.T) {
	cases := []struct {
		name, variable string
		remap          map[string]string
		variables      *astjson.Value
		expectedOutput string
	}{
		{"a to foo", "a", map[string]string{"a": "foo"}, astjson.MustParseBytes([]byte(`{"foo":"Wunderbar"}`)), `Wunderbar`},
		{"a to a", "a", map[string]string{"a": "a"}, astjson.MustParseBytes([]byte(`{"a":"WunderWunderbar"}`)), `WunderWunderbar`},
		{"no mapping", "foo", map[string]string{}, astjson.MustParseBytes([]byte(`{"foo":"BarDeWunder"}`)), `BarDeWunder`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rCtx := t.Context()
			resolver := newResolver(rCtx)

			ctx := &Context{
				ctx:            context.Background(),
				Variables:      tc.variables,
				RemapVariables: tc.remap,
			}

			ctrl := gomock.NewController(t)
			fakeService := NewMockDataSource(ctrl)
			fakeService.EXPECT().
				Load(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
					actual := string(input)
					assert.Equal(t, tc.expectedOutput, actual)
					return []byte(`{"bar":"baz"}`), nil
				})

			out := &bytes.Buffer{}
			res := &GraphQLResponse{
				Info: &GraphQLResponseInfo{
					OperationType: ast.OperationTypeQuery,
				},
				Fetches: SingleWithPath(&SingleFetch{
					FetchConfiguration: FetchConfiguration{
						DataSource: fakeService,
					},
					InputTemplate: InputTemplate{
						Segments: []TemplateSegment{
							{
								SegmentType:        VariableSegmentType,
								VariableKind:       ContextVariableKind,
								VariableSourcePath: []string{tc.variable},
								Renderer:           NewPlainVariableRenderer(),
							},
						},
					},
				}, "query"),
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("bar"),
							Value: &String{
								Path: []string{"bar"},
							},
						},
					},
				},
			}
			_, err := resolver.ResolveGraphQLResponse(ctx, res, nil, out)
			assert.NoError(t, err)
			assert.Equal(t, `{"data":{"bar":"baz"}}`, out.String())
		})
	}
}

type SubscriptionRecorder struct {
	buf      *bytes.Buffer
	messages []string
	complete atomic.Bool
	errors   [][]byte
	mux      sync.Mutex
	onFlush  func(p []byte)
}

var _ SubscriptionResponseWriter = (*SubscriptionRecorder)(nil)

func (s *SubscriptionRecorder) AwaitMessages(t *testing.T, count int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s.mux.Lock()
		current := len(s.messages)
		s.mux.Unlock()
		if current == count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for messages: %v", s.messages)
		}
		time.Sleep(time.Millisecond * 10)
	}
}

func (s *SubscriptionRecorder) AwaitAnyMessageCount(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s.mux.Lock()
		current := len(s.messages)
		s.mux.Unlock()
		if current > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for messages: %v", s.messages)
		}
		time.Sleep(time.Millisecond * 10)
	}
}

func (s *SubscriptionRecorder) AwaitComplete(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if s.complete.Load() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for complete")
		}
		time.Sleep(time.Millisecond * 10)
	}
}

func (s *SubscriptionRecorder) Write(p []byte) (n int, err error) {
	s.mux.Lock()
	defer s.mux.Unlock()
	return s.buf.Write(p)
}

func (s *SubscriptionRecorder) Flush() error {
	s.mux.Lock()
	defer s.mux.Unlock()
	s.messages = append(s.messages, s.buf.String())
	s.buf.Reset()
	return nil
}

func (s *SubscriptionRecorder) Complete() {
	s.complete.Store(true)
}

func (s *SubscriptionRecorder) Heartbeat() error {
	s.mux.Lock()
	defer s.mux.Unlock()
	s.messages = append(s.messages, "heartbeat")
	return nil
}

func (s *SubscriptionRecorder) Error(data []byte) {
	s.mux.Lock()
	s.errors = append(s.errors, slices.Clone(data))
	s.mux.Unlock()
}

func (s *SubscriptionRecorder) Messages() []string {
	s.mux.Lock()
	defer s.mux.Unlock()
	return s.messages
}

func createFakeStream(messageFunc messageFunc, delay time.Duration, onStart func(input []byte), subscriptionOnStartFn func(ctx StartupHookContext, input []byte) (err error)) *_fakeStream {
	return &_fakeStream{
		messageFunc:           messageFunc,
		delay:                 delay,
		onStart:               onStart,
		subscriptionOnStartFn: subscriptionOnStartFn,
	}
}

type messageFunc func(counter int) (message string, done bool)

var fakeStreamRequestId atomic.Int32

type _fakeStream struct {
	messageFunc           messageFunc
	onStart               func(input []byte)
	delay                 time.Duration
	isDone                atomic.Bool
	subscriptionOnStartFn func(ctx StartupHookContext, input []byte) (err error)
	withCursor            string
	// negotiateFn returns the negotiated delivery guarantee. If nil, none is negotiated.
	negotiateFn func(ctx *Context, input []byte) (NegotiatedParams, error)
	// onStartCtx is called with the context passed to Start.
	onStartCtx func(ctx *Context)
}

func (f *_fakeStream) HashTriggerInput(input []byte, xxh *xxhash.Digest) error {
	_, err := xxh.Write(input)
	return err
}

func (f *_fakeStream) SubscriptionOnStart(ctx StartupHookContext, input []byte) (err error) {
	if f.subscriptionOnStartFn == nil {
		return nil
	}
	return f.subscriptionOnStartFn(ctx, input)
}

func (f *_fakeStream) AwaitIsDone(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if f.isDone.Load() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for complete")
		}
		time.Sleep(time.Millisecond * 10)
	}
}

func (f *_fakeStream) Negotiate(ctx *Context, input []byte) (NegotiatedParams, error) {
	if f.negotiateFn == nil {
		return NegotiatedParams{}, nil
	}
	return f.negotiateFn(ctx, input)
}

func (f *_fakeStream) Start(ctx *Context, headers http.Header, input []byte, updater SubscriptionUpdater) error {
	if f.onStartCtx != nil {
		f.onStartCtx(ctx)
	}
	if f.onStart != nil {
		f.onStart(input)
	}
	go func() {
		counter := 0
		for {
			select {
			case <-ctx.ctx.Done():
				updater.Done()
				f.isDone.Store(true)
				return
			default:
				message, done := f.messageFunc(counter)
				var md *SubscriptionUpdateMetadata
				if f.withCursor != "" {
					md = &SubscriptionUpdateMetadata{Cursor: f.withCursor}
				}
				updater.Update([]byte(message), md)
				if done {
					time.Sleep(f.delay)
					updater.Complete()
					updater.Done()
					f.isDone.Store(true)
					return
				}
				counter++
				time.Sleep(f.delay)
			}
		}
	}()
	return nil
}

type _fakePubsubStream struct {
	*_fakeStream

	subscriptionOnCreateFn func(ctx context.Context, input []byte) (newInput []byte, err error)
}

func (f *_fakePubsubStream) SubscriptionOnCreate(ctx context.Context, input []byte) (newInput []byte, err error) {
	if f.subscriptionOnCreateFn == nil {
		return input, nil
	}
	return f.subscriptionOnCreateFn(ctx, input)
}

func createFakePubsubStream(messageFunc messageFunc, delay time.Duration, onStart func(input []byte), subscriptionOnCreateFn func(ctx context.Context, input []byte) (newInput []byte, err error)) *_fakePubsubStream {
	return &_fakePubsubStream{
		_fakeStream:            createFakeStream(messageFunc, delay, onStart, nil),
		subscriptionOnCreateFn: subscriptionOnCreateFn,
	}
}

type _fakeDeliveryPubsubStream struct {
	*_fakePubsubStream

	called      atomic.Bool
	validateErr error
	negotiated  NegotiatedParams
}

func (f *_fakeDeliveryPubsubStream) Negotiate(_ *Context, _ []byte) (NegotiatedParams, error) {
	f.called.Store(true)
	return f.negotiated, f.validateErr
}

func TestResolver_ResolveGraphQLSubscription(t *testing.T) {
	defaultTimeout := time.Second * 30
	if flags.IsWindows {
		defaultTimeout = time.Second * 60
	}

	setup := func(ctx context.Context, stream SubscriptionDataSource) (*Resolver, *GraphQLSubscription, *SubscriptionRecorder, SubscriptionIdentifier) {
		fetches := Sequence()
		fetches.Trigger = &FetchTreeNode{
			Kind: FetchTreeNodeKindTrigger,
			Item: &FetchItem{
				Fetch: &SingleFetch{
					FetchDependencies: FetchDependencies{
						FetchID: 0,
					},
					Info: &FetchInfo{
						DataSourceID:   "0",
						DataSourceName: "counter",
						QueryPlan: &QueryPlan{
							Query: "subscription {\n    counter\n}",
						},
					},
				},
				ResponsePath: "counter",
			},
		}

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: stream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`),
						},
					},
				},
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("counter"),
							Value: &Integer{
								Path: []string{"counter"},
							},
							Info: &FieldInfo{
								Name:                "counter",
								ExactParentTypeName: "Subscription",
								Source: TypeFieldSource{
									IDs:   []string{"0"},
									Names: []string{"counter"},
								},
								FetchID: 0,
							},
						},
					},
				},
				Fetches: fetches,
			},
		}

		out := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		out.complete.Store(false)

		id := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 1,
		}

		return newResolver(ctx), plan, out, id
	}

	setupWithAdditionalDataLoad := func(ctx context.Context, stream SubscriptionDataSource) (*Resolver, *GraphQLSubscription, *SubscriptionRecorder, SubscriptionIdentifier) {
		fetches := Sequence()
		fetches.Trigger = &FetchTreeNode{
			Kind: FetchTreeNodeKindTrigger,
			Item: &FetchItem{
				Fetch: &SingleFetch{
					FetchDependencies: FetchDependencies{
						FetchID: 0,
					},
					Info: &FetchInfo{
						DataSourceID:   "0",
						DataSourceName: "country",
						QueryPlan: &QueryPlan{
							Query: "subscription {\n    countryUpdated {\n        name\n        time {\n            local\n        }\n        }\n}",
						},
					},
				},
				ResponsePath: "countryUpdated",
			},
		}
		fetches.ChildNodes = []*FetchTreeNode{{
			Kind: FetchTreeNodeKindSingle,
			Item: &FetchItem{
				Fetch: &SingleFetch{
					FetchDependencies: FetchDependencies{
						FetchID:           1,
						DependsOnFetchIDs: []int{0},
					},
					Info: &FetchInfo{
						DataSourceID:   "1",
						DataSourceName: "time",
						OperationType:  ast.OperationTypeQuery,
						QueryPlan: &QueryPlan{
							Query: "query($representations: [_Any!]!){\n    _entities(representations: $representations){\n        ... on Time {\n            __typename\n            local\n        }\n    }\n}",
						},
					},
				},
				ResponsePath: "countryUpdated.time",
			},
		}}

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: stream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { countryUpdated { name time { local } } }"}}`),
						},
					},
				},
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("countryUpdated"),
							Value: &Object{
								Path: []string{"countryUpdated"},
								Fields: []*Field{{
									Name: []byte("name"),
									Value: &String{
										Path: []string{"name"},
									},
								}, {
									Name: []byte("time"),
									Value: &Object{
										Path: []string{"time"},
										Fields: []*Field{{
											Name: []byte("local"),
											Value: &String{
												Path: []string{"local"},
											},
										}},
									},
								}},
								SourceName: "country",
								TypeName:   "Country",
							},
							Info: &FieldInfo{
								Name:                "countryUpdated",
								ExactParentTypeName: "Subscription",
								Source: TypeFieldSource{
									IDs:   []string{"0"},
									Names: []string{"country"},
								},
								FetchID: 0,
							},
						},
					},
				},
				Fetches: fetches,
			},
		}

		out := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		out.complete.Store(false)

		id := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 1,
		}

		return newResolver(ctx), plan, out, id
	}

	t.Run("should return errors if the upstream data has errors", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return `{"errors":[{"message":"Validation error occurred","locations":[{"line":1,"column":1}],"extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}],"data":null}`, true
		}, 0, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitMessages(t, 1, defaultTimeout)
		recorder.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 1, len(recorder.Messages()))
		assert.Equal(t, `{"errors":[{"message":"Validation error occurred","locations":[{"line":1,"column":1}],"extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}],"data":null}`, recorder.Messages()[0])
	})

	t.Run("should return an error if the data source has not been defined", func(t *testing.T) {
		c := t.Context()

		resolver, plan, recorder, id := setup(c, nil)

		ctx := &Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.Error(t, err)
	})

	t.Run("should successfully get result from upstream", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 2
		}, 1*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: true,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		recorder.AwaitComplete(t, defaultTimeout)
		messages := recorder.Messages()

		assert.Greater(t, len(messages), 2)
		time.Sleep(10 * time.Millisecond)
		// Validate that despite the time, we don't see any heartbeats sent
		assert.Contains(t, messages, `{"data":{"counter":0}}`)
		assert.Contains(t, messages, `{"data":{"counter":1}}`)
		assert.Contains(t, messages, `{"data":{"counter":2}}`)
	})

	t.Run("should successfully delete multiple finished subscriptions", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 1
		}, 1*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: true,
			},
		}

		for i := 1; i <= 10; i++ {
			id.ConnectionID = ConnectionID(i)
			id.SubscriptionID = int64(i)
			recorder.complete.Store(false)
			err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
			assert.NoError(t, err)
			recorder.AwaitComplete(t, defaultTimeout)
		}

		recorder.AwaitComplete(t, defaultTimeout)

		time.Sleep(10 * time.Millisecond)

		assert.Len(t, recorder.Messages(), 20)

		messages := recorder.Messages()

		require.Equal(t, `{"data":{"counter":0}}`, messages[0])
		require.Equal(t, `{"data":{"counter":1}}`, messages[1])
		require.Equal(t, `{"data":{"counter":0}}`, messages[2])
		require.Equal(t, `{"data":{"counter":1}}`, messages[3])
		require.Equal(t, `{"data":{"counter":0}}`, messages[4])
		require.Equal(t, `{"data":{"counter":1}}`, messages[5])
		require.Equal(t, `{"data":{"counter":0}}`, messages[6])
		require.Equal(t, `{"data":{"counter":1}}`, messages[7])
		require.Equal(t, `{"data":{"counter":0}}`, messages[8])
		require.Equal(t, `{"data":{"counter":1}}`, messages[9])
		require.Equal(t, `{"data":{"counter":0}}`, messages[10])
		require.Equal(t, `{"data":{"counter":1}}`, messages[11])
		require.Equal(t, `{"data":{"counter":0}}`, messages[12])
		require.Equal(t, `{"data":{"counter":1}}`, messages[13])
		require.Equal(t, `{"data":{"counter":0}}`, messages[14])
		require.Equal(t, `{"data":{"counter":1}}`, messages[15])
		require.Equal(t, `{"data":{"counter":0}}`, messages[16])
		require.Equal(t, `{"data":{"counter":1}}`, messages[17])
		require.Equal(t, `{"data":{"counter":0}}`, messages[18])
		require.Equal(t, `{"data":{"counter":1}}`, messages[19])
	})

	t.Run("should propagate extensions to stream", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 2
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }","extensions":{"foo":"bar"}}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := Context{
			ctx:        context.Background(),
			Extensions: []byte(`{"foo":"bar"}`),
		}

		err := resolver.AsyncResolveGraphQLSubscription(&ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitComplete(t, defaultTimeout)

		messages := recorder.Messages()
		assert.Len(t, messages, 3)
		assert.Contains(t, messages, `{"data":{"counter":0}}`)
		assert.Contains(t, messages, `{"data":{"counter":1}}`)
		assert.Contains(t, messages, `{"data":{"counter":2}}`)
	})

	t.Run("should propagate initial payload to stream", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 2
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"},"initial_payload":{"hello":"world"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := Context{
			ctx:            context.Background(),
			InitialPayload: []byte(`{"hello":"world"}`),
		}

		err := resolver.AsyncResolveGraphQLSubscription(&ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitComplete(t, defaultTimeout)

		messages := recorder.Messages()
		assert.Len(t, messages, 3)
		assert.Contains(t, messages, `{"data":{"counter":0}}`)
		assert.Contains(t, messages, `{"data":{"counter":1}}`)
		assert.Contains(t, messages, `{"data":{"counter":2}}`)
	})

	t.Run("should include cursor extension when update carries a cursor", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), true
		}, 0, nil, nil)
		fakeStream.withCursor = `curs"or\with` // provoke json escaping problems

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitComplete(t, defaultTimeout)

		messages := recorder.Messages()
		assert.Len(t, messages, 1)

		var decoded struct {
			Extensions struct {
				StreamsCursor string `json:"streamsCursor"`
			} `json:"extensions"`
		}
		require.NoError(t, json.Unmarshal([]byte(messages[0]), &decoded))
		assert.Equal(t, fakeStream.withCursor, decoded.Extensions.StreamsCursor)
	})

	t.Run("should stop stream on unsubscribe subscription", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), false
		}, time.Millisecond*10, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(&ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitAnyMessageCount(t, defaultTimeout)
		err = resolver.UnsubscribeSubscription(id)
		assert.NoError(t, err)
		fakeStream.AwaitIsDone(t, defaultTimeout)
	})

	t.Run("should stop stream on unsubscribe client", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), false
		}, time.Millisecond*10, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(&ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitAnyMessageCount(t, defaultTimeout)
		err = resolver.UnsubscribeClient(id.ConnectionID)
		assert.NoError(t, err)
		fakeStream.AwaitIsDone(t, defaultTimeout)
	})

	t.Run("should stop stream on unsubscribe client with close reason", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), false
		}, time.Millisecond*10, nil, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := NewContext(context.Background())

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitAnyMessageCount(t, defaultTimeout)
		err = resolver.UnsubscribeClient(id.ConnectionID)
		assert.NoError(t, err)
		fakeStream.AwaitIsDone(t, defaultTimeout)
	})

	t.Run("renders query plan with trigger", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SkipLoader:                 true,
				IncludeQueryPlanInResponse: true,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 1, len(recorder.Messages()))
		assert.ElementsMatch(t, []string{
			`{"data":null,"extensions":{"queryPlan":{"version":"1","kind":"Sequence","trigger":{"kind":"Trigger","path":"counter","subgraphName":"counter","subgraphId":"0","fetchId":0,"query":"subscription {\n    counter\n}"}}}}`,
		}, recorder.Messages())
	})

	t.Run("renders query plan with trigger and additional data", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { countryUpdated { name time { local } } }"}}`, string(input))
		}, nil)

		resolver, plan, recorder, id := setupWithAdditionalDataLoad(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SkipLoader:                 true,
				IncludeQueryPlanInResponse: true,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 1, len(recorder.Messages()))
		assert.ElementsMatch(t, []string{
			`{"data":null,"extensions":{"queryPlan":{"version":"1","kind":"Sequence","trigger":{"kind":"Trigger","path":"countryUpdated","subgraphName":"country","subgraphId":"0","fetchId":0,"query":"subscription {\n    countryUpdated {\n        name\n        time {\n            local\n        }\n        }\n}"},"children":[{"kind":"Single","fetch":{"kind":"Single","path":"countryUpdated.time","subgraphName":"time","subgraphId":"1","fetchId":1,"dependsOnFetchIds":[0],"query":"query($representations: [_Any!]!){\n    _entities(representations: $representations){\n        ... on Time {\n            __typename\n            local\n        }\n    }\n}"}}]}}}`,
		}, recorder.Messages())
	})

	t.Run("should successfully allow more than one subscription using http multipart", func(t *testing.T) {
		c, cancel := context.WithCancel(context.Background())
		defer cancel()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), false
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, _, _ := setup(c, fakeStream)

		const numSubscriptions = 2
		var resolverCompleted atomic.Uint32
		var recorderCompleted atomic.Uint32
		for range numSubscriptions {
			recorder := &SubscriptionRecorder{
				buf:      &bytes.Buffer{},
				messages: []string{},
				complete: atomic.Bool{},
			}
			recorder.complete.Store(false)

			// Each subscription needs its own Context so they get separate entries
			// in the trigger's subscriptions map (keyed by *Context).
			subCtx := NewContext(context.Background())
			subCtx.ExecutionOptions.SendHeartbeat = true

			go func() {
				defer recorderCompleted.Add(1)

				recorder.AwaitAnyMessageCount(t, defaultTimeout)
			}()

			go func() {
				defer resolverCompleted.Add(1)

				err := resolver.ResolveGraphQLSubscription(subCtx, plan, recorder, nil)
				assert.ErrorIs(t, err, context.Canceled)
			}()
		}
		assert.Eventually(t, func() bool {
			return recorderCompleted.Load() == numSubscriptions
		}, defaultTimeout, time.Millisecond*100)

		cancel()

		assert.Eventually(t, func() bool {
			return resolverCompleted.Load() == numSubscriptions
		}, defaultTimeout, time.Millisecond*100)
	})

	t.Run("should wait for all in flight operations to be completed", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), true
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, nil)

		resolver, plan, _, id := setup(c, fakeStream)
		recorder := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		recorder.complete.Store(false)

		ctx := Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(&ctx, plan, recorder, id, nil)
		assert.NoError(t, err)
		recorder.AwaitAnyMessageCount(t, defaultTimeout)

		err = resolver.UnsubscribeSubscription(id)
		assert.NoError(t, err)
		fakeStream.AwaitIsDone(t, defaultTimeout)
	})

	t.Run("should call SubscriptionOnStart hook", func(t *testing.T) {
		c := t.Context()

		called := make(chan bool, 1)

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 1*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, func(ctx StartupHookContext, input []byte) (err error) {
			called <- true
			return nil
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		select {
		case <-called:
			t.Log("SubscriptionOnStart hook was called")
		case <-time.After(defaultTimeout):
			t.Fatal("SubscriptionOnStart hook was not called")
		}

		recorder.AwaitComplete(t, defaultTimeout)
	})

	t.Run("SubscriptionOnStart ctx has a working subscription updater", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 1*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, func(ctx StartupHookContext, input []byte) (err error) {
			ctx.Updater([]byte(`{"data":{"counter":1000}}`))
			return nil
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: true,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		recorder.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 2, len(recorder.Messages()))
		assert.Equal(t, `{"data":{"counter":1000}}`, recorder.Messages()[0])
		assert.Equal(t, `{"data":{"counter":0}}`, recorder.Messages()[1])
	})

	t.Run("SubscriptionOnStart ctx updater only updates the right subscription", func(t *testing.T) {
		c := t.Context()

		executed := atomic.Bool{}

		id2 := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 2,
		}

		streamCanStart := make(chan struct{})
		startupHookWaitGroup := sync.WaitGroup{}
		startupHookWaitGroup.Add(2)

		// this message must come as last, on both recorders.
		messageFn := func(counter int) (message string, done bool) {
			<-streamCanStart
			return `{"data":{"counter":0}}`, true
		}

		onStartFn := func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}

		// this message must come first on the first recorder to be added to the trigger.
		subscriptionOnStartFn := func(ctx StartupHookContext, input []byte) (err error) {
			defer startupHookWaitGroup.Done()
			if !executed.CompareAndSwap(false, true) {
				return
			}
			ctx.Updater([]byte(`{"data":{"counter":1000}}`))
			return nil
		}

		fakeStream := createFakeStream(messageFn, time.Millisecond, onStartFn, subscriptionOnStartFn)

		resolver, plan, recorder, id := setup(c, fakeStream)

		recorder2 := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		recorder2.complete.Store(false)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: false,
			},
		}

		ctx2 := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: false,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		err2 := resolver.AsyncResolveGraphQLSubscription(ctx2, plan, recorder2, id2, nil)
		assert.NoError(t, err2)

		done := make(chan struct{})
		go func() {
			startupHookWaitGroup.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(defaultTimeout):
			t.Fatal("timed out waiting for subscription startup hooks")
		}

		// Wait for both subscriptions startup hooks to be executed
		startupHookWaitGroup.Wait()

		// Signal the stream to send its message now that both subscriptions are ready
		close(streamCanStart)

		recorder.AwaitComplete(t, defaultTimeout)
		recorder2.AwaitComplete(t, defaultTimeout)

		recorderWith1Message := false
		recorderWith2Messages := false

		recorders := []*SubscriptionRecorder{recorder, recorder2}

		for _, r := range recorders {
			if len(r.Messages()) == 2 {
				recorderWith2Messages = true
				assert.Equal(t, `{"data":{"counter":1000}}`, r.Messages()[0])
				assert.Equal(t, `{"data":{"counter":0}}`, r.Messages()[1])
			}
			if len(r.Messages()) == 1 {
				recorderWith1Message = true
				assert.Equal(t, `{"data":{"counter":0}}`, r.Messages()[0])
			}
		}

		assert.True(t, recorderWith1Message, "recorder 1: %v, recorder 2: %v", recorder.messages, recorder2.messages)
		assert.True(t, recorderWith2Messages, "recorder 1: %v, recorder 2: %v", recorder.messages, recorder2.messages)
	})

	t.Run("SubscriptionOnStart ctx updater on multiple subscriptions with same trigger works", func(t *testing.T) {
		c := t.Context()

		id2 := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 2,
		}

		streamCanStart := make(chan struct{})

		// Message function that waits for signal before sending the final message
		messageFn := func(counter int) (message string, done bool) {
			<-streamCanStart
			return `{"data":{"counter":0}}`, true
		}

		onStartFn := func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}

		// this handler pushes the first message to both subscribers via subscription-on-start hook.
		subscriptionOnStartFn := func(ctx StartupHookContext, input []byte) (err error) {
			ctx.Updater([]byte(`{"data":{"counter":1000}}`))
			return nil
		}

		fakeStream := createFakeStream(messageFn, 1*time.Millisecond, onStartFn, subscriptionOnStartFn)

		resolver, plan, recorder, id := setup(c, fakeStream)

		recorder2 := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		recorder2.complete.Store(false)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: false,
			},
		}

		ctx2 := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: false,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		err2 := resolver.AsyncResolveGraphQLSubscription(ctx2, plan, recorder2, id2, nil)
		assert.NoError(t, err2)

		// Wait for subscriptions to receive their initial message from the subscription-on-start hook.
		// Then we know the subscriptions are fully registered on the trigger and then we can send
		// the next message (by closing the streamCanStart channel).
		recorder.AwaitAnyMessageCount(t, defaultTimeout)
		recorder2.AwaitAnyMessageCount(t, defaultTimeout)
		close(streamCanStart)

		recorder.AwaitComplete(t, defaultTimeout)
		recorder2.AwaitComplete(t, defaultTimeout)

		// Both recorders should have received both messages in the correct order.
		for _, r := range []*SubscriptionRecorder{recorder, recorder2} {
			assert.Len(t, r.Messages(), 2, "recorder messages: %v", r.messages)
			assert.Equal(t, `{"data":{"counter":1000}}`, r.Messages()[0])
			assert.Equal(t, `{"data":{"counter":0}}`, r.Messages()[1])
		}
	})

	t.Run("SubscriptionOnStart can send a lot of updates without blocking", func(t *testing.T) {
		c := t.Context()
		workChanBufferSize := 10000

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 1*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, func(ctx StartupHookContext, input []byte) (err error) {
			for i := 0; i < workChanBufferSize+1; i++ {
				ctx.Updater(fmt.Appendf(nil, `{"data":{"counter":%d}}`, i+100))
			}
			return nil
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: true,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		recorder.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, workChanBufferSize+2, len(recorder.Messages()))
		for i := range workChanBufferSize {
			assert.Equal(t, fmt.Sprintf(`{"data":{"counter":%d}}`, i+100), recorder.Messages()[i])
		}
		assert.Equal(t, `{"data":{"counter":0}}`, recorder.Messages()[workChanBufferSize+1])
	})

	t.Run("SubscriptionOnStart can send a lot of updates in a go routine while updates are coming from other sources", func(t *testing.T) {
		c := t.Context()

		messagesToSendFromHook := int32(100)
		messagesToSendFromOtherSources := int32(100)

		firstMessageArrived := make(chan bool, 1)
		completionWg := sync.WaitGroup{}
		completionWg.Add(2) // Wait for both the fakeStream and the hook goroutine to complete

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			if counter == 0 {
				select {
				case firstMessageArrived <- true:
				default:
				}
			}
			if counter == int(messagesToSendFromOtherSources)-1 {
				completionWg.Done()
			}
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == int(messagesToSendFromOtherSources)-1
		}, 1*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, func(ctx StartupHookContext, input []byte) (err error) {
			// send the first update immediately
			ctx.Updater(fmt.Appendf(nil, `{"data":{"counter":%d}}`, 0+20000))

			// start a go routine to send the updates after the source started emitting messages
			go func() {
				defer completionWg.Done()
				// Wait for the first message to arrive before sending updates
				select {
				case <-firstMessageArrived:
					for i := 1; i < int(messagesToSendFromHook); i++ {
						ctx.Updater(fmt.Appendf(nil, `{"data":{"counter":%d}}`, i+20000))
					}
				case <-time.After(defaultTimeout):
					// if the first message did not arrive, do not send any updates
					return
				}
			}()

			return nil
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
			ExecutionOptions: ExecutionOptions{
				SendHeartbeat: false,
			},
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		// Wait for both the hook goroutine and the fakeStream to complete
		done := make(chan struct{})
		go func() {
			completionWg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(defaultTimeout * 2):
			t.Fatal("timed out waiting for completion")
		}

		recorder.AwaitComplete(t, defaultTimeout*2)

		var messagesHeartbeat int32
		for _, m := range recorder.Messages() {
			if m == "heartbeat" {
				messagesHeartbeat++
			}
		}
		assert.Equal(t, messagesToSendFromHook+messagesToSendFromOtherSources+messagesHeartbeat, int32(len(recorder.Messages())))
		assert.Equal(t, `{"data":{"counter":20000}}`, recorder.Messages()[0])
	})

	t.Run("it is possible to have two subscriptions to the same trigger", func(t *testing.T) {
		testCases := []struct {
			name                string
			guarantees          [2]string // 0 = sub1, 1 = sub2
			resumeTokens        [2]string // 0 = sub1, 1 = sub2
			wantStartedTriggers int32
		}{
			{name: "without delivery guarantee", guarantees: [2]string{"", ""}, wantStartedTriggers: 1},
			{name: "with equal delivery guarantees", guarantees: [2]string{"at-least-once", "at-least-once"}, wantStartedTriggers: 1},
			{name: "with different delivery guarantees", guarantees: [2]string{"at-least-once", ""}, wantStartedTriggers: 2},
			{name: "with equal guarantees and different resume tokens", guarantees: [2]string{"at-least-once", "at-least-once"}, resumeTokens: [2]string{"token-1", "token-2"}, wantStartedTriggers: 2},
			// a resume token also salts the trigger id with the connection and subscription id,
			// so equal tokens still never share a trigger.
			{name: "with equal guarantees and equal resume tokens", guarantees: [2]string{"at-least-once", "at-least-once"}, resumeTokens: [2]string{"token", "token"}, wantStartedTriggers: 2},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				c := t.Context()

				var startCount atomic.Int32
				// sub2Ready gates the data source goroutine so that it doesn't start
				// emitting before sub2 has been registered on the trigger. Without this,
				// the emitting goroutine's first triggerUpdate can race sub2's
				// addSubscription on the unbuffered events channel, causing sub2 to
				// miss counter=0.
				sub2Ready := make(chan struct{})
				messageFn := func(counter int) (message string, done bool) {
					return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 100
				}

				onStartFn := func(input []byte) {
					startCount.Add(1)
					assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
					// Block the data source goroutine until sub2 is registered.
					// onStart runs inside the goroutine that calls Start(), not the
					// event loop, so blocking here is safe — the event loop remains
					// free to process sub2's addSubscription event.
					<-sub2Ready
				}

				subscriptionOnStartFn := func(ctx StartupHookContext, input []byte) (err error) {
					return nil
				}

				fakeStream := createFakeStream(messageFn, 1*time.Millisecond, onStartFn, subscriptionOnStartFn)

				// Both subscriptions are resolved sequentially on this goroutine,
				// so the n-th validation belongs to the n-th subscription.
				var validateCount atomic.Int32
				fakeStream.negotiateFn = func(_ *Context, _ []byte) (NegotiatedParams, error) {
					i := validateCount.Add(1) - 1
					return NegotiatedParams{SubscriptionCursor: SubscriptionCursorNegotiatedParams{Guarantee: tc.guarantees[i], ResumeToken: tc.resumeTokens[i]}}, nil
				}

				resolver1, plan1, recorder1, id1 := setup(c, fakeStream)
				_, _, recorder2, id2 := setup(c, fakeStream)
				id2.ConnectionID = id1.ConnectionID + 1
				id2.SubscriptionID = id1.SubscriptionID + 1

				ctx1 := &Context{ctx: context.Background()}
				ctx2 := &Context{ctx: context.Background()}

				err1 := resolver1.AsyncResolveGraphQLSubscription(ctx1, plan1, recorder1, id1, nil)
				assert.NoError(t, err1)

				err2 := resolver1.AsyncResolveGraphQLSubscription(ctx2, plan1, recorder2, id2, nil)
				assert.NoError(t, err2)
				close(sub2Ready)

				recorder1.AwaitComplete(t, defaultTimeout)
				require.Equal(t, 101, len(recorder1.Messages()))
				assert.Equal(t, `{"data":{"counter":0}}`, recorder1.Messages()[0])
				assert.Equal(t, `{"data":{"counter":100}}`, recorder1.Messages()[100])

				recorder2.AwaitComplete(t, defaultTimeout)
				require.Equal(t, 101, len(recorder2.Messages()))
				assert.Equal(t, `{"data":{"counter":0}}`, recorder2.Messages()[0])
				assert.Equal(t, `{"data":{"counter":100}}`, recorder2.Messages()[100])

				assert.Equal(t, tc.wantStartedTriggers, startCount.Load(), "unexpected number of started triggers")
			})
		}
	})

	t.Run("subscriptions with equal resume tokens never share a trigger", func(t *testing.T) {
		testCases := []struct {
			name                 string
			joinAfterFirstUpdate bool
		}{
			{name: "joining before the first update", joinAfterFirstUpdate: false},
			{name: "joining after the first update", joinAfterFirstUpdate: true},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				c := t.Context()

				// startGate holds back the first trigger's updates until sub2 is registered
				// when sub2 should join before the first update.
				startGate := make(chan struct{})
				if tc.joinAfterFirstUpdate {
					close(startGate)
				}
				messageFn := func(counter int) (message string, done bool) {
					return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 100
				}

				var startCount atomic.Int32
				onStartFn := func(_ []byte) {
					if startCount.Add(1) == 1 {
						<-startGate
					}
				}

				fakeStream := createFakeStream(messageFn, 1*time.Millisecond, onStartFn, nil)
				fakeStream.negotiateFn = func(_ *Context, _ []byte) (NegotiatedParams, error) {
					return NegotiatedParams{SubscriptionCursor: SubscriptionCursorNegotiatedParams{Guarantee: "at-least-once", ResumeToken: "token"}}, nil
				}

				resolver1, plan1, recorder1, id1 := setup(c, fakeStream)
				_, _, recorder2, id2 := setup(c, fakeStream)
				id2.ConnectionID = id1.ConnectionID + 1
				id2.SubscriptionID = id1.SubscriptionID + 1

				err := resolver1.AsyncResolveGraphQLSubscription(&Context{ctx: context.Background()}, plan1, recorder1, id1, nil)
				require.NoError(t, err)
				if tc.joinAfterFirstUpdate {
					recorder1.AwaitAnyMessageCount(t, defaultTimeout)
				}

				err = resolver1.AsyncResolveGraphQLSubscription(&Context{ctx: context.Background()}, plan1, recorder2, id2, nil)
				require.NoError(t, err)
				if !tc.joinAfterFirstUpdate {
					close(startGate)
				}

				for _, recorder := range []*SubscriptionRecorder{recorder1, recorder2} {
					recorder.AwaitComplete(t, defaultTimeout)
					require.Equal(t, 101, len(recorder.Messages()))
					assert.Equal(t, `{"data":{"counter":0}}`, recorder.Messages()[0], "every subscriber must receive the replay from its resume position")
				}

				assert.Equal(t, int32(2), startCount.Load(), "every resumed subscription must start its own trigger")
			})
		}
	})

	t.Run("should propagate errors from SubscriptionOnStart hook", func(t *testing.T) {
		c := t.Context()

		expectedErr := errors.New("startup hook failed")
		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 1*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`, string(input))
		}, func(ctx StartupHookContext, input []byte) (err error) {
			return expectedErr
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := &Context{
			ctx: context.Background(),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		recorder.AwaitAnyMessageCount(t, defaultTimeout)
		messages := recorder.Messages()
		require.Greater(t, len(messages), 0, "Expected error message to be written to recorder")

		errorMessage := messages[0]
		assert.Contains(t, errorMessage, "errors", "Expected error message in GraphQL format")
		assert.Contains(t, errorMessage, expectedErr.Error(), "Expected actual error message to be included")
	})

	t.Run("should call SubscriptionOnCreate hook on pubsub datasource", func(t *testing.T) {
		c := t.Context()

		called := make(chan bool, 1)

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 1*time.Millisecond, nil, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			called <- true
			return input, nil
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := NewContext(context.Background())

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		select {
		case <-called:
			t.Log("SubscriptionOnCreate hook was called")
		case <-time.After(defaultTimeout):
			t.Fatal("SubscriptionOnCreate hook was not called")
		}

		recorder.AwaitComplete(t, defaultTimeout)
	})

	t.Run("SubscriptionOnCreate can rewrite the subscription input", func(t *testing.T) {
		c := t.Context()

		rewrittenInput := []byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { rewritten }"}}`)
		startReceived := make(chan []byte, 1)

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 1*time.Millisecond, func(input []byte) {
			startReceived <- append([]byte(nil), input...)
		}, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			return rewrittenInput, nil
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := NewContext(context.Background())

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		select {
		case got := <-startReceived:
			assert.Equal(t, string(rewrittenInput), string(got), "Start should receive the rewritten input")
		case <-time.After(defaultTimeout):
			t.Fatal("Start was not called")
		}

		recorder.AwaitComplete(t, defaultTimeout)
	})

	t.Run("should propagate errors from SubscriptionOnCreate hook", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 0
		}, 1*time.Millisecond, nil, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			return nil, errors.New("create hook failed")
		})

		resolver, plan, recorder, id := setup(c, fakeStream)

		ctx := NewContext(context.Background())

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
		assert.NoError(t, err)

		recorder.AwaitAnyMessageCount(t, defaultTimeout)
		messages := recorder.Messages()
		require.Greater(t, len(messages), 0)
		assert.Contains(t, messages[0], "errors")
		assert.Contains(t, messages[0], "failed to prepare subscription trigger")
	})

	t.Run("should reject subscription when delivery guarantee validation fails", func(t *testing.T) {
		// use a mocked pubsub stream, which returns an error during guarantee validation and
		// check the behaviour of the resolver. We expect
		// - the validation error being returned to the caller
		// - that the validation method is actually called
		// - that both startup hooks are NOT called (must only happen after successful validation)
		// - subscription is not started
		// - that the subscriptions context does not carry any delivery guarantee data

		for _, async := range []bool{true, false} {
			t.Run(fmt.Sprintf("async=%t", async), func(t *testing.T) {
				var createCalled, startupHookCalled, startCalled atomic.Bool

				sendSingleMessage := func(counter int) (message string, done bool) {
					return `{"data":{"counter":0}}`, true
				}
				messageDelay := 1 * time.Millisecond
				recordStart := func(input []byte) {
					startCalled.Store(true)
				}
				recordOnCreateHook := func(ctx context.Context, input []byte) (newInput []byte, err error) {
					createCalled.Store(true)
					return input, nil
				}
				recordOnStartHook := func(ctx StartupHookContext, input []byte) error {
					startupHookCalled.Store(true)
					return nil
				}

				fakeStream := &_fakeDeliveryPubsubStream{
					_fakePubsubStream: createFakePubsubStream(sendSingleMessage, messageDelay, recordStart, recordOnCreateHook),
					validateErr:       errors.New("input rejected"),
					negotiated:        NegotiatedParams{SubscriptionCursor: SubscriptionCursorNegotiatedParams{Guarantee: "at-least-once", ResumeToken: "token"}},
				}
				fakeStream.subscriptionOnStartFn = recordOnStartHook

				resolver, plan, recorder, id := setup(t.Context(), fakeStream)
				ctx := NewContext(t.Context())

				var err error
				if async {
					err = resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
				} else {
					err = resolver.ResolveGraphQLSubscription(ctx, plan, recorder, nil)
				}
				require.EqualError(t, err, "input rejected")

				assert.Empty(t, recorder.Messages())
				assert.True(t, fakeStream.called.Load(), "Negotiate must be called")
				assert.True(t, createCalled.Load(), "SubscriptionOnCreate must run before Negotiate")
				assert.False(t, startupHookCalled.Load(), "SubscriptionOnStart must not be called")
				assert.False(t, startCalled.Load(), "Start must not be called")
				assert.Empty(t, ctx.NegotiatedParams(), "a rejected subscription must not carry a delivery guarantee")
			})
		}
	})

	t.Run("should pass negotiated delivery guarantee to Start", func(t *testing.T) {
		for _, async := range []bool{true, false} {
			t.Run(fmt.Sprintf("async=%t", async), func(t *testing.T) {
				fakeStream := createFakeStream(func(counter int) (message string, done bool) {
					return `{"data":{"counter":0}}`, true
				}, 1*time.Millisecond, nil, nil)
				fakeStream.negotiateFn = func(_ *Context, _ []byte) (NegotiatedParams, error) {
					return NegotiatedParams{SubscriptionCursor: SubscriptionCursorNegotiatedParams{Guarantee: "at-least-once"}}, nil
				}

				startGuarantee := make(chan string, 1)
				fakeStream.onStartCtx = func(ctx *Context) {
					startGuarantee <- ctx.NegotiatedParams().SubscriptionCursor.Guarantee
				}

				resolver, plan, recorder, id := setup(t.Context(), fakeStream)
				ctx := NewContext(t.Context())

				var err error
				if async {
					err = resolver.AsyncResolveGraphQLSubscription(ctx, plan, recorder, id, nil)
				} else {
					err = resolver.ResolveGraphQLSubscription(ctx, plan, recorder, nil)
				}
				require.NoError(t, err)

				recorder.AwaitComplete(t, defaultTimeout)
				select {
				case got := <-startGuarantee:
					assert.Equal(t, "at-least-once", got)
				default:
					t.Fatal("Start was not called")
				}
			})
		}
	})

	t.Run("should call SubscriptionOnCreate hook on pubsub datasource (syncronous resolve)", func(t *testing.T) {
		c := t.Context()

		called := make(chan struct{}, 1)

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), true
		}, 1*time.Millisecond, nil, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			called <- struct{}{}
			return input, nil
		})

		resolver, plan, recorder, _ := setup(c, fakeStream)

		ctx := NewContext(context.Background())

		err := resolver.ResolveGraphQLSubscription(ctx, plan, recorder, nil)
		assert.NoError(t, err)

		select {
		case <-called:
			t.Log("SubscriptionOnCreate hook was called")
		default:
			t.Fatal("SubscriptionOnCreate hook was not called")
		}
	})

	t.Run("SubscriptionOnCreate can rewrite the subscription input (syncronous resolve)", func(t *testing.T) {
		c := t.Context()

		rewrittenInput := []byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { rewritten }"}}`)
		var startInput []byte

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), true
		}, 1*time.Millisecond, func(input []byte) {
			startInput = append([]byte(nil), input...)
		}, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			return rewrittenInput, nil
		})

		resolver, plan, recorder, _ := setup(c, fakeStream)

		ctx := NewContext(context.Background())

		err := resolver.ResolveGraphQLSubscription(ctx, plan, recorder, nil)
		assert.NoError(t, err)
		assert.Equal(t, string(rewrittenInput), string(startInput), "Start should receive the rewritten input")
	})

	t.Run("should propagate errors from SubscriptionOnCreate hook (syncronous resolve)", func(t *testing.T) {
		c := t.Context()

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), true
		}, 1*time.Millisecond, nil, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			return nil, errors.New("create hook failed")
		})

		resolver, plan, recorder, _ := setup(c, fakeStream)

		ctx := NewContext(context.Background())

		err := resolver.ResolveGraphQLSubscription(ctx, plan, recorder, nil)
		assert.NoError(t, err)

		messages := recorder.Messages()
		require.Greater(t, len(messages), 0)
		assert.Contains(t, messages[0], "errors")
		assert.Contains(t, messages[0], "failed to prepare subscription trigger")
	})

	t.Run("it is possible to have two subscriptions to the same trigger with SubscriptionOnCreate", func(t *testing.T) {
		c := t.Context()

		createCallCount := atomic.Int32{}

		// sub2Ready gates the data source goroutine so that it doesn't start
		// emitting before sub2 has been registered on the trigger. Without this,
		// the emitting goroutine's first triggerUpdate can race sub2's
		// addSubscription on the unbuffered events channel, causing sub2 to
		// miss counter=0.
		sub2Ready := make(chan struct{})

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 100
		}, 1*time.Millisecond, func(input []byte) {
			<-sub2Ready
		}, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			createCallCount.Add(1)
			return input, nil
		})

		resolver1, plan1, recorder1, id1 := setup(c, fakeStream)
		_, _, recorder2, id2 := setup(c, fakeStream)
		id2.ConnectionID = id1.ConnectionID + 1
		id2.SubscriptionID = id1.SubscriptionID + 1

		ctx1 := NewContext(context.Background())
		ctx2 := NewContext(context.Background())

		err1 := resolver1.AsyncResolveGraphQLSubscription(ctx1, plan1, recorder1, id1, nil)
		assert.NoError(t, err1)

		err2 := resolver1.AsyncResolveGraphQLSubscription(ctx2, plan1, recorder2, id2, nil)
		assert.NoError(t, err2)
		close(sub2Ready)

		recorder1.AwaitComplete(t, defaultTimeout)
		require.Equal(t, 101, len(recorder1.Messages()))
		assert.Equal(t, `{"data":{"counter":0}}`, recorder1.Messages()[0])
		assert.Equal(t, `{"data":{"counter":100}}`, recorder1.Messages()[100])

		recorder2.AwaitComplete(t, defaultTimeout)
		require.Equal(t, 101, len(recorder2.Messages()))
		assert.Equal(t, `{"data":{"counter":0}}`, recorder2.Messages()[0])
		assert.Equal(t, `{"data":{"counter":100}}`, recorder2.Messages()[100])

		assert.Equal(t, int32(2), createCallCount.Load(), "SubscriptionOnCreate should be called once per subscription")
	})

	t.Run("SubscriptionOnCreate merges two subscriptions with different inputs to one trigger", func(t *testing.T) {
		c := t.Context()

		createCallCount := atomic.Int32{}
		startCallCount := atomic.Int32{}

		// The canonical input that the hook normalizes both subscriptions to.
		canonicalInput :=
			[]byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`)

		// sub2Ready gates the data source goroutine so that it doesn't start
		// emitting before sub2 has been registered on the shared trigger.
		sub2Ready := make(chan struct{})

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 100
		}, 1*time.Millisecond, func(input []byte) {
			startCallCount.Add(1)
			<-sub2Ready
		}, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			createCallCount.Add(1)
			// Normalize any input to the canonical form so both subscriptions
			// end up on the same trigger regardless of their original inputs.
			return canonicalInput, nil
		})

		resolver1, plan1, recorder1, id1 := setup(c, fakeStream)
		_, plan2, recorder2, id2 := setup(c, fakeStream)
		id2.ConnectionID = id1.ConnectionID + 1
		id2.SubscriptionID = id1.SubscriptionID + 1

		plan1.Trigger.InputTemplate.Segments[0].Data =
			[]byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { variant_a }"}}`)
		plan2.Trigger.InputTemplate.Segments[0].Data =
			[]byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { variant_b }"}}`)

		ctx1 := NewContext(context.Background())
		ctx2 := NewContext(context.Background())

		err1 := resolver1.AsyncResolveGraphQLSubscription(ctx1, plan1, recorder1, id1, nil)
		assert.NoError(t, err1)

		err2 := resolver1.AsyncResolveGraphQLSubscription(ctx2, plan2, recorder2, id2, nil)
		assert.NoError(t, err2)
		close(sub2Ready)

		recorder1.AwaitComplete(t, defaultTimeout)
		require.Equal(t, 101, len(recorder1.Messages()))
		assert.Equal(t, `{"data":{"counter":0}}`, recorder1.Messages()[0])
		assert.Equal(t, `{"data":{"counter":100}}`, recorder1.Messages()[100])

		recorder2.AwaitComplete(t, defaultTimeout)
		require.Equal(t, 101, len(recorder2.Messages()))
		assert.Equal(t, `{"data":{"counter":0}}`, recorder2.Messages()[0])
		assert.Equal(t, `{"data":{"counter":100}}`, recorder2.Messages()[100])

		assert.Equal(t, int32(2), createCallCount.Load(), "SubscriptionOnCreate should be called once per subscription")
		assert.Equal(t, int32(1), startCallCount.Load(),
			"trigger should be started only once because both subscriptions share the same trigger after hook normalization")
	})

	t.Run("SubscriptionOnCreate failure for one subscription does not affect the other", func(t *testing.T) {
		c := t.Context()

		callCount := atomic.Int32{}

		fakeStream := createFakePubsubStream(func(counter int) (message string, done bool) {
			return fmt.Sprintf(`{"data":{"counter":%d}}`, counter), counter == 2
		}, 1*time.Millisecond, nil, func(ctx context.Context, input []byte) (newInput []byte, err error) {
			// Second call (sub B) fails; first call (sub A) succeeds.
			if callCount.Add(1) == 2 {
				return nil, errors.New("create hook failed for sub B")
			}
			return input, nil
		})

		resolver1, plan1, recorder1, id1 := setup(c, fakeStream)
		_, _, recorder2, id2 := setup(c, fakeStream)
		id2.ConnectionID = id1.ConnectionID + 1
		id2.SubscriptionID = id1.SubscriptionID + 1

		ctx1 := NewContext(context.Background())
		ctx2 := NewContext(context.Background())

		err1 := resolver1.AsyncResolveGraphQLSubscription(ctx1, plan1, recorder1, id1, nil)
		assert.NoError(t, err1)

		// Sub B's SubscriptionOnCreate fails synchronously, so recorder2 is
		// already complete with an error when AsyncResolveGraphQLSubscription returns.
		err2 := resolver1.AsyncResolveGraphQLSubscription(ctx2, plan1, recorder2, id2, nil)
		assert.NoError(t, err2)

		require.True(t, recorder2.complete.Load(), "recorder2 should be complete immediately after the hook error")
		messages2 := recorder2.Messages()
		require.Len(t, messages2, 1)
		assert.Contains(t, messages2[0], "errors")
		assert.Contains(t, messages2[0], "failed to prepare subscription trigger")

		// Sub A should continue and complete normally, unaffected by sub B's failure.
		recorder1.AwaitComplete(t, defaultTimeout)
		require.Equal(t, 3, len(recorder1.Messages()))
		assert.Equal(t, `{"data":{"counter":0}}`, recorder1.Messages()[0])
		assert.Equal(t, `{"data":{"counter":2}}`, recorder1.Messages()[2])
	})
}

func Test_ResolveGraphQLSubscriptionWithFilter(t *testing.T) {
	defaultTimeout := time.Second * 30
	if flags.IsWindows {
		defaultTimeout = time.Second * 60
	}

	/*

		GraphQL Schema:

		directive @key(fields: String!) repeatable on OBJECT | INTERFACE

		directive @openfed__subscriptionFilter(
			condition: SubscriptionFilter!
		) on FIELD_DEFINITION

		input openfed__SubscriptionFilterCondition {
			AND: [openfed__SubscriptionFilterCondition!]
			OR: [openfed__SubscriptionFilterCondition!]
			NOT: openfed__SubscriptionFilterCondition
			IN: openfed__SubscriptionFieldCondition
		}

		input openfed__SubscriptionFieldCondition {
			field: String!
			values: [String!]
		}

		type Subscription {
			oneUserByID(id: ID!): User @openfed__subscriptionFilter(condition: { IN: { field: "id", values: ["{{ args.id }}"] } })
			oneUserNotByID(id: ID!): User  @openfed__subscriptionFilter(condition: { NOT: { IN: { field: "id", values: ["{{ args.id }}"] } } })
			oneUserOrByID(first: ID! second: ID!) : User @openfed__subscriptionFilter(condition: { OR: [{ IN: { field: "id", values: ["{{ args.first }}"] } }, { IN: { field: "id", values: ["{{ args.second }}"] } }] })
			oneUserAndByID(id: ID! email: String!): User @openfed__subscriptionFilter(condition: { AND: [{ IN: { field: "id", values: ["{{ args.id }}"] } }, { IN: { field: "email", values: ["{{ args.email }}"] } }] })
			oneUserByInput(input: UserEmailInput!): User @openfed__subscriptionFilter(condition: { IN: { field: "email", values: ["{{ args.input.email }}"] } })
			oneUserByLegacyID(id: ID!): User @openfed__subscriptionFilter(condition: { IN: { field: "legacy.id", values: ["{{ args.id }}"] } })
			manyUsersByIDs(ids: [ID!]!): [User] @openfed__subscriptionFilter(condition: { IN: { field: "id", values: ["{{ args.ids }}"] } })
			manyUsersNotInIDs(ids: [ID!]!): [User] @openfed__subscriptionFilter(condition: { NOT_IN: { field: "id", values: ["{{ args.ids }}"] } })
		}

		type User @key(fields: "id") @key(fields: "email") @key(fields: "legacy.id") {
			id: ID!
			email: String!
			name: String!
			legacy: LegacyUser
		}

		type LegacyUser {
			id: ID!
		}

		input UserEmailInput {
			email: String!
		}

	*/

	t.Run("matching entity should be included", func(t *testing.T) {
		c := t.Context()

		count := 0

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			count++
			if count <= 3 {
				return `{"id":1}`, false
			}
			return `{"id":2}`, true
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000"}`, string(input))
		}, nil)

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: fakeStream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000"}`),
						},
					},
				},
			},
			Filter: &SubscriptionFilter{
				In: &SubscriptionFieldFilter{
					FieldPath: []string{"id"},
					Values: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"id"},
									Renderer:           NewPlainVariableRenderer(),
								},
							},
						},
					},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("oneUserByID"),
							Value: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &Integer{
											Path: []string{"id"},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		out := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		out.complete.Store(false)

		id := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 1,
		}

		resolver := newResolver(c)

		ctx := &Context{
			ctx:       context.Background(),
			Variables: astjson.MustParseBytes([]byte(`{"id":1}`)),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, out, id, nil)
		assert.NoError(t, err)
		out.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 3, len(out.Messages()))
		assert.ElementsMatch(t, []string{
			`{"data":{"oneUserByID":{"id":1}}}`,
			`{"data":{"oneUserByID":{"id":1}}}`,
			`{"data":{"oneUserByID":{"id":1}}}`,
		}, out.Messages())
	})

	t.Run("non-matching entity should remain", func(t *testing.T) {
		c := t.Context()

		count := 0

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			count++
			if count <= 3 {
				return `{"id":1}`, false
			}
			return `{"id":2}`, true
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000"}`, string(input))
		}, nil)

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: fakeStream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000"}`),
						},
					},
				},
			},
			Filter: &SubscriptionFilter{
				In: &SubscriptionFieldFilter{
					FieldPath: []string{"id"},
					Values: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"id"},
									Renderer:           NewPlainVariableRenderer(),
								},
							},
						},
					},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("oneUserByID"),
							Value: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &Integer{
											Path: []string{"id"},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		out := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		out.complete.Store(false)

		id := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 1,
		}

		resolver := newResolver(c)

		ctx := &Context{
			ctx:       context.Background(),
			Variables: astjson.MustParseBytes([]byte(`{"id":2}`)),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, out, id, nil)
		assert.NoError(t, err)
		out.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 1, len(out.Messages()))
		assert.ElementsMatch(t, []string{
			`{"data":{"oneUserByID":{"id":2}}}`,
		}, out.Messages())
	})

	t.Run("matching array values should be included", func(t *testing.T) {
		c := t.Context()

		count := 0

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			count++
			if count <= 3 {
				return fmt.Sprintf(`{"id":%d}`, count), false
			}
			return `{"id":4}`, true
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000"}`, string(input))
		}, nil)

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: fakeStream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000"}`),
						},
					},
				},
			},
			Filter: &SubscriptionFilter{
				In: &SubscriptionFieldFilter{
					FieldPath: []string{"id"},
					Values: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"ids"},
									Renderer:           NewPlainVariableRenderer(),
								},
							},
						},
					},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("oneUserByID"),
							Value: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &Integer{
											Path: []string{"id"},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		out := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		out.complete.Store(false)

		id := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 1,
		}

		resolver := newResolver(c)

		ctx := &Context{
			ctx:       context.Background(),
			Variables: astjson.MustParseBytes([]byte(`{"ids":[1,2]}`)),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, out, id, nil)
		assert.NoError(t, err)
		out.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 2, len(out.Messages()))
		assert.ElementsMatch(t, []string{
			`{"data":{"oneUserByID":{"id":1}}}`,
			`{"data":{"oneUserByID":{"id":2}}}`,
		}, out.Messages())
	})

	t.Run("matching array values with prefix should be included", func(t *testing.T) {
		c := t.Context()

		count := 0

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			count++
			if count <= 3 {
				return fmt.Sprintf(`{"id":"x.%d"}`, count), false
			}
			return `{"id":"x.4"}`, true
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000"}`, string(input))
		}, nil)

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: fakeStream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000"}`),
						},
					},
				},
			},
			Filter: &SubscriptionFilter{
				In: &SubscriptionFieldFilter{
					FieldPath: []string{"id"},
					Values: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`x.`),
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"ids"},
									Renderer:           NewPlainVariableRenderer(),
								},
							},
						},
					},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("oneUserByID"),
							Value: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		out := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		out.complete.Store(false)

		id := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 1,
		}

		resolver := newResolver(c)

		ctx := &Context{
			ctx:       context.Background(),
			Variables: astjson.MustParseBytes([]byte(`{"ids":["2","3"]}`)),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, out, id, nil)
		assert.NoError(t, err)
		out.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 2, len(out.Messages()))
		assert.ElementsMatch(t, []string{
			`{"data":{"oneUserByID":{"id":"x.2"}}}`,
			`{"data":{"oneUserByID":{"id":"x.3"}}}`,
		}, out.Messages())
	})

	t.Run("should err when subscription filter has multiple templates", func(t *testing.T) {
		c := t.Context()

		count := 0

		fakeStream := createFakeStream(func(counter int) (message string, done bool) {
			count++
			if count <= 3 {
				return `{"id":"x.1"}`, false
			}
			return `{"id":"x.2"}`, true
		}, 100*time.Millisecond, func(input []byte) {
			assert.Equal(t, `{"method":"POST","url":"http://localhost:4000"}`, string(input))
		}, nil)

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: fakeStream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000"}`),
						},
					},
				},
			},
			Filter: &SubscriptionFilter{
				In: &SubscriptionFieldFilter{
					FieldPath: []string{"id"},
					Values: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`x.`),
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"a"},
									Renderer:           NewPlainVariableRenderer(),
								},
								{
									SegmentType: StaticSegmentType,
									Data:        []byte(`.`),
								},
								{
									SegmentType:        VariableSegmentType,
									VariableKind:       ContextVariableKind,
									VariableSourcePath: []string{"b"},
									Renderer:           NewPlainVariableRenderer(),
								},
							},
						},
					},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("oneUserByID"),
							Value: &Object{
								Fields: []*Field{
									{
										Name: []byte("id"),
										Value: &String{
											Path: []string{"id"},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		out := &SubscriptionRecorder{
			buf:      &bytes.Buffer{},
			messages: []string{},
			complete: atomic.Bool{},
		}
		out.complete.Store(false)

		id := SubscriptionIdentifier{
			ConnectionID:   1,
			SubscriptionID: 1,
		}

		resolver := newResolver(c)

		ctx := &Context{
			ctx:       context.Background(),
			Variables: astjson.MustParseBytes([]byte(`{"a":[1,2],"b":[3,4]}`)),
		}

		err := resolver.AsyncResolveGraphQLSubscription(ctx, plan, out, id, nil)
		assert.NoError(t, err)
		out.AwaitComplete(t, defaultTimeout)
		assert.Equal(t, 4, len(out.Messages()))
		assert.ElementsMatch(t, []string{
			`{"errors":[{"message":"invalid subscription filter template"}],"data":null}`,
			`{"errors":[{"message":"invalid subscription filter template"}],"data":null}`,
			`{"errors":[{"message":"invalid subscription filter template"}],"data":null}`,
			`{"errors":[{"message":"invalid subscription filter template"}],"data":null}`,
		}, out.Messages())
	})
}

// nestedBatchingFixture returns the shared federation plan and the expected response.
func nestedBatchingFixture(tb TestingTB) (*GraphQLResponse, []byte) {
	productsService := fakeDataSourceWithInputCheck(tb,
		[]byte(`{"method":"POST","url":"http://products","body":{"query":"query{topProducts{name __typename upc}}"}}`),
		[]byte(`{"data":{"topProducts":[{"name":"Table","__typename":"Product","upc":"1"},{"name":"Couch","__typename":"Product","upc":"2"},{"name":"Chair","__typename":"Product","upc":"3"}]}}`))
	stockService := fakeDataSourceWithInputCheck(tb,
		[]byte(`{"method":"POST","url":"http://stock","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on Product {stock}}}","variables":{"representations":[{"__typename":"Product","upc":"1"},{"__typename":"Product","upc":"2"},{"__typename":"Product","upc":"3"}]}}}`),
		[]byte(`{"data":{"_entities":[{"stock":8},{"stock":2},{"stock":5}]}}`))
	reviewsService := fakeDataSourceWithInputCheck(tb,
		[]byte(`{"method":"POST","url":"http://reviews","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on Product {reviews {body author {__typename id}}}}}","variables":{"representations":[{"__typename":"Product","upc":"1"},{"__typename":"Product","upc":"2"},{"__typename":"Product","upc":"3"}]}}}`),
		[]byte(`{"data":{"_entities":[{"__typename":"Product","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2"}}]},{"__typename":"Product","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1"}}]},{"__typename":"Product","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2"}}]}]}}`))
	usersService := fakeDataSourceWithInputCheck(tb,
		[]byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on User {name}}}","variables":{"representations":[{"__typename":"User","id":"1"},{"__typename":"User","id":"2"}]}}}`),
		[]byte(`{"data":{"_entities":[{"name":"user-1"},{"name":"user-2"}]}}`))

	plan := &GraphQLResponse{
		Fetches: Sequence(
			SingleWithPath(&SingleFetch{
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							Data:        []byte(`{"method":"POST","url":"http://products","body":{"query":"query{topProducts{name __typename upc}}"}}`),
							SegmentType: StaticSegmentType,
						},
					},
				},
				FetchConfiguration: FetchConfiguration{
					DataSource: productsService,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath: []string{"data"},
					},
				},
			}, ""),
			Parallel(
				SingleWithPath(&BatchEntityFetch{
					Input: BatchInput{
						Header: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://reviews","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on Product {reviews {body author {__typename id}}}}}","variables":{"representations":[`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Items: []InputTemplate{
							{
								Segments: []TemplateSegment{
									{
										SegmentType:  VariableSegmentType,
										VariableKind: ResolvableObjectVariableKind,
										Renderer: NewGraphQLVariableResolveRenderer(&Object{
											Fields: []*Field{
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
											},
										}),
									},
								},
							},
						},
						Separator: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`,`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Footer: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
					},
					DataSource: reviewsService,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath: []string{"data", "_entities"},
					},
				}, "topProducts", ArrayPath("topProducts")),
				SingleWithPath(&BatchEntityFetch{
					Input: BatchInput{
						Header: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://stock","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on Product {stock}}}","variables":{"representations":[`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Items: []InputTemplate{
							{
								Segments: []TemplateSegment{
									{
										SegmentType:  VariableSegmentType,
										VariableKind: ResolvableObjectVariableKind,
										Renderer: NewGraphQLVariableResolveRenderer(&Object{
											Fields: []*Field{
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
											},
										}),
									},
								},
							},
						},
						Separator: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`,`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Footer: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
					},
					DataSource: stockService,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath: []string{"data", "_entities"},
					},
				}, "topProducts", ArrayPath("topProducts")),
			),
			SingleWithPath(&BatchEntityFetch{
				Input: BatchInput{
					Header: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on User {name}}}","variables":{"representations":[`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Items: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									SegmentType:  VariableSegmentType,
									VariableKind: ResolvableObjectVariableKind,
									Renderer: NewGraphQLVariableResolveRenderer(&Object{
										Fields: []*Field{
											{
												Name: []byte("__typename"),
												Value: &String{
													Path: []string{"__typename"},
												},
											},
											{
												Name: []byte("id"),
												Value: &String{
													Path: []string{"id"},
												},
											},
										},
									}),
								},
							},
						},
					},
					Separator: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`,`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Footer: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
				},
				DataSource: usersService,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath: []string{"data", "_entities"},
				},
			}, "topProducts.@.reviews.@.author", ArrayPath("topProducts"), ArrayPath("reviews"), ObjectPath("author")),
		),
		Data: &Object{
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
		},
		Info: &GraphQLResponseInfo{
			OperationType: ast.OperationTypeQuery,
		},
	}

	expected := []byte(`{"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":{"name":"user-1"}},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]}}`)

	return plan, expected
}

func Benchmark_NestedBatching(b *testing.B) {
	rCtx := b.Context()

	resolver := newResolver(rCtx)
	plan, expected := nestedBatchingFixture(b)

	pool := sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 1024))
		},
	}
	ctxPool := sync.Pool{
		New: func() any {
			return NewContext(context.Background())
		},
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(expected)))
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ctx := ctxPool.Get().(*Context)
			buf := pool.Get().(*bytes.Buffer)
			ctx.ctx = context.Background()
			_, err := resolver.ResolveGraphQLResponse(ctx, plan, nil, buf)
			if err != nil {
				b.Fatal(err)
			}
			if !bytes.Equal(expected, buf.Bytes()) {
				require.Equal(b, string(expected), buf.String())
			}

			buf.Reset()
			pool.Put(buf)

			ctx.Free()
			ctxPool.Put(ctx)
		}
	})
}

func Benchmark_NestedBatchingArena(b *testing.B) {
	rCtx := b.Context()

	resolver := newResolver(rCtx)
	plan, expected := nestedBatchingFixture(b)

	pool := sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 1024))
		},
	}
	ctxPool := sync.Pool{
		New: func() any {
			return NewContext(context.Background())
		},
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(expected)))
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ctx := ctxPool.Get().(*Context)
			buf := pool.Get().(*bytes.Buffer)
			ctx.ctx = context.Background()
			_, err := resolver.ArenaResolveGraphQLResponse(ctx, plan, buf)
			if err != nil {
				b.Fatal(err)
			}
			if !bytes.Equal(expected, buf.Bytes()) {
				require.Equal(b, string(expected), buf.String())
			}

			buf.Reset()
			pool.Put(buf)

			ctx.Free()
			ctxPool.Put(ctx)
		}
	})
}

// TestNestedBatching_GCPressure is a regression test for ENG-9717.
// The batch entity fetch used to store heap-allocated target buckets into arena memory,
// hiding them from the GC.
func TestNestedBatching_GCPressure(t *testing.T) {
	prevGC := debug.SetGCPercent(1)
	t.Cleanup(func() { debug.SetGCPercent(prevGC) })

	resolver := newResolver(t.Context())
	plan, expected := nestedBatchingFixture(t)

	const goroutines = 14
	const iterations = 5000

	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			buf := &bytes.Buffer{}
			for range iterations {
				ctx := NewContext(context.Background())
				buf.Reset()
				_, err := resolver.ResolveGraphQLResponse(ctx, plan, nil, buf)
				if err != nil {
					t.Errorf("ResolveGraphQLResponse: %v", err)
					return
				}
				if !bytes.Equal(expected, buf.Bytes()) {
					t.Errorf("unexpected response\nwant: %s\ngot:  %s", expected, buf.Bytes())
					return
				}
			}
		})
	}
	wg.Wait()
}

// startFailStream blocks until subBReady is closed, then returns an error from Start.
type startFailStream struct {
	subBReady chan struct{}
}

func (s *startFailStream) HashTriggerInput(input []byte, xxh *xxhash.Digest) error {
	_, err := xxh.Write(input)
	return err
}

func (s *startFailStream) Negotiate(_ *Context, _ []byte) (NegotiatedParams, error) {
	return NegotiatedParams{}, nil
}

func (s *startFailStream) Start(_ *Context, _ http.Header, _ []byte, _ SubscriptionUpdater) error {
	<-s.subBReady
	return errors.New("connection refused")
}

func TestSourceStartFailure(t *testing.T) {
	t.Run("broadcasts error to all subscribers", func(t *testing.T) {
		resolverCtx := t.Context()

		subBReady := make(chan struct{})

		stream := &startFailStream{subBReady: subBReady}

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: stream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`),
						},
					},
				},
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("counter"),
							Value: &Integer{
								Path: []string{"counter"},
							},
						},
					},
				},
			},
		}

		resolver := New(resolverCtx, ResolverOptions{
			MaxConcurrency:                1024,
			AsyncErrorWriter:              &TestErrorWriter{},
			SubscriptionHeartbeatInterval: time.Hour,
		})

		writerA := &SubscriptionRecorder{buf: &bytes.Buffer{}}
		writerB := &SubscriptionRecorder{buf: &bytes.Buffer{}}

		idA := SubscriptionIdentifier{ConnectionID: NewConnectionID(), SubscriptionID: 1}
		idB := SubscriptionIdentifier{ConnectionID: NewConnectionID(), SubscriptionID: 2}

		ctxA := NewContext(context.Background())
		ctxB := NewContext(context.Background())

		// Subscribe A — creates the trigger.
		err := resolver.AsyncResolveGraphQLSubscription(ctxA, plan, writerA, idA, nil)
		require.NoError(t, err)

		// Subscribe B — joins the existing trigger.
		err = resolver.AsyncResolveGraphQLSubscription(ctxB, plan, writerB, idB, nil)
		require.NoError(t, err)

		// Unblock Source.Start() so it returns an error.
		close(subBReady)

		timeout := 2 * time.Second
		writerA.AwaitAnyMessageCount(t, timeout)
		writerB.AwaitAnyMessageCount(t, timeout)
	})
}

// hookFailStream is a SubscriptionDataSource + HookableSubscriptionDataSource.
// The hook for the subscription whose context matches failCtx blocks until
// subBRegistered is closed, then returns an error. All other hooks succeed.
type hookFailStream struct {
	subBRegistered chan struct{}
	failCtx        context.Context
	sourceStarted  atomic.Bool
}

func (s *hookFailStream) HashTriggerInput(input []byte, xxh *xxhash.Digest) error {
	_, err := xxh.Write(input)
	return err
}

func (s *hookFailStream) Negotiate(_ *Context, _ []byte) (NegotiatedParams, error) {
	return NegotiatedParams{}, nil
}

func (s *hookFailStream) Start(_ *Context, _ http.Header, _ []byte, _ SubscriptionUpdater) error {
	s.sourceStarted.Store(true)
	select {}
}

func (s *hookFailStream) SubscriptionOnStart(ctx StartupHookContext, _ []byte) error {
	if ctx.Context == s.failCtx {
		<-s.subBRegistered
		return errors.New("startup hook failed")
	}
	return nil
}

func TestStartupHookFailure(t *testing.T) {
	t.Run("cleans up all subscribers when trigger creator hook fails", func(t *testing.T) {
		resolverCtx := t.Context()

		type ctxKey struct{ name string }
		ctxAInner := context.WithValue(t.Context(), ctxKey{"sub"}, "A")
		ctxBInner := context.WithValue(t.Context(), ctxKey{"sub"}, "B")

		subBRegistered := make(chan struct{})

		stream := &hookFailStream{
			subBRegistered: subBRegistered,
			failCtx:        ctxAInner,
		}

		plan := &GraphQLSubscription{
			Trigger: GraphQLSubscriptionTrigger{
				Source: stream,
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							SegmentType: StaticSegmentType,
							Data:        []byte(`{"method":"POST","url":"http://localhost:4000","body":{"query":"subscription { counter }"}}`),
						},
					},
				},
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
			Response: &GraphQLResponse{
				Data: &Object{
					Fields: []*Field{
						{
							Name: []byte("counter"),
							Value: &Integer{
								Path: []string{"counter"},
							},
						},
					},
				},
			},
		}

		resolver := New(resolverCtx, ResolverOptions{
			MaxConcurrency:                1024,
			AsyncErrorWriter:              &TestErrorWriter{},
			SubscriptionHeartbeatInterval: time.Hour,
		})

		writerA := &SubscriptionRecorder{buf: &bytes.Buffer{}}
		writerB := &SubscriptionRecorder{buf: &bytes.Buffer{}}

		idA := SubscriptionIdentifier{ConnectionID: NewConnectionID(), SubscriptionID: 1}
		idB := SubscriptionIdentifier{ConnectionID: NewConnectionID(), SubscriptionID: 2}

		ctxA := NewContext(ctxAInner)
		ctxB := NewContext(ctxBInner)

		// Subscribe A — creates the trigger.
		err := resolver.AsyncResolveGraphQLSubscription(ctxA, plan, writerA, idA, nil)
		require.NoError(t, err)

		// Subscribe B — joins the existing trigger.
		err = resolver.AsyncResolveGraphQLSubscription(ctxB, plan, writerB, idB, nil)
		require.NoError(t, err)

		// Unblock A's startup hook so it fails.
		close(subBRegistered)

		// Sub A should receive an error.
		writerA.AwaitAnyMessageCount(t, time.Second)

		// Sub B should also be cleaned up — not left orphaned on a triggerless source.
		require.Eventually(t, func() bool {
			writerB.mux.Lock()
			hasMessages := len(writerB.messages) > 0
			writerB.mux.Unlock()
			return hasMessages || writerB.complete.Load()
		}, 2*time.Second, 10*time.Millisecond,
			"sub B was orphaned: no error, no complete — "+
				"trigger left without a data source after first subscription's startup hook failed")

		require.False(t, stream.sourceStarted.Load(), "Source.Start() should not have been called")
	})
}

func Benchmark_NoCheckNestedBatching(b *testing.B) {
	rCtx := b.Context()

	resolver := newResolver(rCtx)

	productsService := FakeDataSource(`{"data":{"topProducts":[{"name":"Table","__typename":"Product","upc":"1"},{"name":"Couch","__typename":"Product","upc":"2"},{"name":"Chair","__typename":"Product","upc":"3"}]}}`)
	stockService := FakeDataSource(`{"data":{"_entities":[{"stock":8},{"stock":2},{"stock":5}]}}`)
	reviewsService := FakeDataSource(`{"data":{"_entities":[{"__typename":"Product","reviews":[{"body":"Love Table!","author":{"__typename":"User","id":"1"}},{"body":"Prefer other Table.","author":{"__typename":"User","id":"2"}}]},{"__typename":"Product","reviews":[{"body":"Couch Too expensive.","author":{"__typename":"User","id":"1"}}]},{"__typename":"Product","reviews":[{"body":"Chair Could be better.","author":{"__typename":"User","id":"2"}}]}]}}`)
	usersService := FakeDataSource(`{"data":{"_entities":[{"name":"user-1"},{"name":"user-2"}]}}`)

	plan := &GraphQLResponse{
		Fetches: Sequence(
			SingleWithPath(&SingleFetch{
				InputTemplate: InputTemplate{
					Segments: []TemplateSegment{
						{
							Data:        []byte(`{"method":"POST","url":"http://products","body":{"query":"query{topProducts{name __typename upc}}"}}`),
							SegmentType: StaticSegmentType,
						},
					},
				},
				FetchConfiguration: FetchConfiguration{
					DataSource: productsService,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath: []string{"data"},
					},
				},
				DataSourceIdentifier: []byte("graphql"),
			}, "query"),
			Parallel(
				SingleWithPath(&BatchEntityFetch{
					DataSourceIdentifier: []byte("graphql"),
					Input: BatchInput{
						Header: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://reviews","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on Product {reviews {body author {__typename id}}}}}","variables":{"representations":[`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Items: []InputTemplate{
							{
								Segments: []TemplateSegment{
									{
										SegmentType:  VariableSegmentType,
										VariableKind: ResolvableObjectVariableKind,
										Renderer: NewGraphQLVariableResolveRenderer(&Object{
											Fields: []*Field{
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
											},
										}),
									},
								},
							},
						},
						Separator: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`,`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Footer: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
					},
					DataSource: reviewsService,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath: []string{"data", "_entities"},
					},
				}, "query.topProducts", ObjectPath("topProducts")),
				SingleWithPath(&BatchEntityFetch{
					DataSourceIdentifier: []byte("graphql"),
					Input: BatchInput{
						Header: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`{"method":"POST","url":"http://stock","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on Product {stock}}}","variables":{"representations":[`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Items: []InputTemplate{
							{
								Segments: []TemplateSegment{
									{
										SegmentType:  VariableSegmentType,
										VariableKind: ResolvableObjectVariableKind,
										Renderer: NewGraphQLVariableResolveRenderer(&Object{
											Fields: []*Field{
												{
													Name: []byte("__typename"),
													Value: &String{
														Path: []string{"__typename"},
													},
												},
												{
													Name: []byte("upc"),
													Value: &String{
														Path: []string{"upc"},
													},
												},
											},
										}),
									},
								},
							},
						},
						Separator: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`,`),
									SegmentType: StaticSegmentType,
								},
							},
						},
						Footer: InputTemplate{
							Segments: []TemplateSegment{
								{
									Data:        []byte(`]}}}`),
									SegmentType: StaticSegmentType,
								},
							},
						},
					},
					DataSource: stockService,
					PostProcessing: PostProcessingConfiguration{
						SelectResponseDataPath: []string{"data", "_entities"},
					},
				}, "query.topProducts", ObjectPath("topProducts")),
			),
			SingleWithPath(&BatchEntityFetch{
				Input: BatchInput{
					Header: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`{"method":"POST","url":"http://users","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){__typename ... on User {name}}}","variables":{"representations":[`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Items: []InputTemplate{
						{
							Segments: []TemplateSegment{
								{
									SegmentType:  VariableSegmentType,
									VariableKind: ResolvableObjectVariableKind,
									Renderer: NewGraphQLVariableResolveRenderer(&Object{
										Fields: []*Field{
											{
												Name: []byte("__typename"),
												Value: &String{
													Path: []string{"__typename"},
												},
											},
											{
												Name: []byte("id"),
												Value: &String{
													Path: []string{"id"},
												},
											},
										},
									}),
								},
							},
						},
					},
					Separator: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`,`),
								SegmentType: StaticSegmentType,
							},
						},
					},
					Footer: InputTemplate{
						Segments: []TemplateSegment{
							{
								Data:        []byte(`]}}}`),
								SegmentType: StaticSegmentType,
							},
						},
					},
				},
				DataSource: usersService,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath: []string{"data", "_entities"},
				},
			}, "query.topProducts.reviews.author", ObjectPath("topProducts"), ArrayPath("reviews"), ObjectPath("author")),
		),
		Data: &Object{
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
		},
		Info: &GraphQLResponseInfo{
			OperationType: ast.OperationTypeQuery,
		},
	}

	expected := []byte(`{"data":{"topProducts":[{"name":"Table","stock":8,"reviews":[{"body":"Love Table!","author":{"name":"user-1"}},{"body":"Prefer other Table.","author":{"name":"user-2"}}]},{"name":"Couch","stock":2,"reviews":[{"body":"Couch Too expensive.","author":{"name":"user-1"}}]},{"name":"Chair","stock":5,"reviews":[{"body":"Chair Could be better.","author":{"name":"user-2"}}]}]}}`)

	pool := sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 1024))
		},
	}

	ctxPool := sync.Pool{
		New: func() any {
			return NewContext(context.Background())
		},
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(expected)))
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ctx := ctxPool.Get().(*Context)
			buf := pool.Get().(*bytes.Buffer)
			ctx.ctx = context.Background()
			_, err := resolver.ResolveGraphQLResponse(ctx, plan, nil, buf)
			if err != nil {
				b.Fatal(err)
			}
			if !bytes.Equal(expected, buf.Bytes()) {
				require.Equal(b, string(expected), buf.String())
			}

			buf.Reset()
			pool.Put(buf)

			ctx.Free()
			ctxPool.Put(ctx)
		}
	})
}
