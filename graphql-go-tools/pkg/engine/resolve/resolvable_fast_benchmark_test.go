package resolve

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func BenchmarkSinglePass(b *testing.B) {
	const row = `{"stock":8,"name":"Desk","id":"23","available":true}`
	const federated = `{"__typename":"Product","sku":"A23","stock":8,"name":"Desk","id":"23","available":true}`
	const result = `{"id":"23","label":"Desk","available":true,"stock":8}`
	products := func(row string, count int) (input, want string) {
		input = `{"products":[` + strings.Repeat(row+",", count-1) + row + `]}`
		want = `{"data":{"products":[` + strings.Repeat(result+",", count-1) + result + `]}}`
		return input, want
	}
	item := &Object{
		TypeName:      "Product",
		PossibleTypes: map[string]struct{}{"Product": {}},
		Fields: []*Field{
			{Name: []byte("id"), Value: &String{Path: []string{"id"}}},
			{Name: []byte("label"), Value: &String{Path: []string{"name"}}},
			{Name: []byte("available"), Value: &Boolean{Path: []string{"available"}}},
			{Name: []byte("stock"), Value: &Integer{Path: []string{"stock"}}},
		},
	}
	root := &Object{Fields: []*Field{
		{Name: []byte("products"), Value: &Array{Path: []string{"products"}, Item: item}},
	}}

	benchmarkResponse := func(b *testing.B, plan *Object, input, want string) {
		ctx := b.Context()
		frozen, err := FreezeObject(plan, FreezeOptions{})
		require.NoError(b, err)
		r := NewResolvable(nil, ResolvableOptions{})
		require.NoError(b, r.Init(NewContext(ctx), []byte(input), ast.OperationTypeQuery))
		var out bytes.Buffer
		require.NoError(b, r.ResolveFrozen(ctx, frozen, nil, &out))
		require.Equal(b, want, out.String())

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			out.Reset()
			if err := r.ResolveFrozen(ctx, frozen, nil, &out); err != nil {
				b.Fatal(err)
			}
		}
		require.Equal(b, want, out.String())
	}

	b.Run("Response", func(b *testing.B) {
		input, want := products(row, 128)
		benchmarkResponse(b, root, input, want)
	})

	// Federation adds the type and entity key even when neither is selected.
	b.Run("FederatedResponse", func(b *testing.B) {
		input, want := products(federated, 128)
		benchmarkResponse(b, root, input, want)
	})

	b.Run("Fallback", func(b *testing.B) {
		// Put the unsupported field last so a speculative walk would
		// serialize the entire list before falling back.
		custom := &testCustomResolve{resolveFunc: func(_ *Context, value []byte) ([]byte, error) {
			return value, nil
		}}
		plan := &Object{Fields: []*Field{
			root.Fields[0],
			{Name: []byte("count"), Value: &CustomNode{Path: []string{"count"}, CustomResolve: custom}},
		}}
		input, want := products(row, 128)
		input = strings.TrimSuffix(input, `}`) + `,"count":128}`
		want = strings.TrimSuffix(want, `}}`) + `,"count":128}}`
		benchmarkResponse(b, plan, input, want)
	})

	for _, tc := range []struct {
		name, row string
		count     int
	}{
		{"ArenaResponse", row, 128},
		{"ArenaResponse400KB", row, 7407},
		{"ArenaResponse2.2MB", row, 40741},
		{"ArenaFederatedResponse400KB", federated, 400000 / (len(federated) + 1)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input, want := products(tc.row, tc.count)
			ctx := NewContext(b.Context())
			r := New(b.Context(), ResolverOptions{})
			response := &GraphQLResponse{
				Data:    root,
				Info:    &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
				Fetches: simpleFetch(input),
			}
			require.NoError(b, response.FreezeForExecution(FreezeOptions{}))
			var out bytes.Buffer
			// A collection during setup can clear the weakly held arena
			// and response buffer. Let the pools refill before timing.
			for range 10 {
				out.Reset()
				_, err := r.ArenaResolveGraphQLResponse(ctx, response, &out)
				require.NoError(b, err)
			}
			require.Equal(b, want, out.String())

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				out.Reset()
				if _, err := r.ArenaResolveGraphQLResponse(ctx, response, &out); err != nil {
					b.Fatal(err)
				}
			}
			require.Equal(b, want, out.String())
		})
	}

	b.Run("Variable", func(b *testing.B) {
		ctx := b.Context()
		onProduct := [][]byte{[]byte("Product")}
		representation := &Object{Nullable: true, Fields: []*Field{
			{Name: []byte("__typename"), Value: &String{Path: []string{"__typename"}}, OnTypeNames: onProduct},
			{Name: []byte("sku"), Value: &Scalar{Path: []string{"sku"}}, OnTypeNames: onProduct},
		}}
		renderer := NewGraphQLVariableResolveRenderer(representation)
		data := astjson.MustParse(federated)
		const want = `{"__typename":"Product","sku":"A23"}`
		out := arena.NewArenaBuffer(nil)
		require.NoError(b, renderer.RenderVariable(ctx, data, out))
		require.Equal(b, want, out.String())

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			out.Reset()
			if err := renderer.RenderVariable(ctx, data, out); err != nil {
				b.Fatal(err)
			}
		}
		require.Equal(b, want, out.String())
	})
}
