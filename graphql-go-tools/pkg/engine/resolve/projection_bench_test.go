package resolve

import (
	"bytes"
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func projectionItem() *Object {
	return &Object{Fields: []*Field{
		{Name: []byte("id"), Value: &Integer{Path: []string{"id"}}},
		{Name: []byte("name"), Value: &String{Path: []string{"name"}, Nullable: true}},
		{Name: []byte("price"), Value: &Float{Path: []string{"price"}}},
		{Name: []byte("available"), Value: &Boolean{Path: []string{"available"}}},
	}}
}

func projectionPlan(source DataSource, item *Object) *GraphQLResponse {
	plan, _ := gcTestResponse(source)
	plan.Data.Fields[0] = &Field{Name: []byte("items"), Value: &Array{Path: []string{"items"}, Item: item}}
	return plan
}

func BenchmarkListProjection(b *testing.B) {
	const row = `{"id":42,"name":"Desk","price":49.50,"available":true}`
	const reordered = `{"name":"Desk","id":42,"price":49.50,"available":true}`
	const extra = `{"id":42,"name":"Desk","price":49.50,"available":true,"secret":1}`
	const nullName = `{"id":42,"name":null,"price":49.50,"available":true}`
	const swapped = `{"id":42,"price":49.50,"name":"Desk","available":true}`
	const count = 8192
	for _, tc := range []struct {
		name, mismatch string
		at             func(int) bool
	}{
		{"Ordered", row, func(int) bool { return false }},
		{"Reordered", reordered, func(int) bool { return true }},
		{"LastRowMismatch", extra, func(i int) bool { return i == count }},
		{"MiddleRowMismatch", extra, func(i int) bool { return i == count/2 }},
		{"Every50thRowMismatch", extra, func(i int) bool { return i%50 == 0 }},
		{"NullableNullsLast", nullName, func(i int) bool { return i > count*9/10 }},
		{"LastRowNull", nullName, func(i int) bool { return i == count }},
		{"LastRowReordered", reordered, func(i int) bool { return i == count }},
		{"LastRowInteriorSwap", swapped, func(i int) bool { return i == count }},
		{"PenultimateRowSwap", swapped, func(i int) bool { return i == count-1 }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input, expected := make([]string, count), make([]string, count)
			for i := range input {
				input[i], expected[i] = row, row
				if tc.at(i + 1) {
					input[i] = tc.mismatch
					if tc.mismatch == nullName {
						expected[i] = nullName
					}
				}
			}
			body := func(rows []string) string {
				return `{"data":{"items":[` + strings.Join(rows, ",") + `]}}`
			}
			want := body(expected)
			// The source lends each request the same immutable bytes. The
			// previous render has finished before the next request starts.
			payload := []byte(body(input))
			source := &borrowingSource{parallelLoad: func(context.Context, http.Header, []byte) ([]byte, error) {
				return payload, nil
			}}
			plan := projectionPlan(source, projectionItem())
			r := New(b.Context(), ResolverOptions{MaxConcurrency: 1})
			ctx := NewContext(b.Context())
			ctx.ExecutionOptions.DisableInboundRequestDeduplication = true

			// Keep the one weakly pooled arena alive. Its high-water mark
			// includes storage reused across calls that B/op cannot see.
			item := r.resolveArenaPool.Acquire(ctx.Request.ID)
			r.resolveArenaPool.Release(item)
			var out bytes.Buffer
			run := func() {
				out.Reset()
				if _, err := r.ArenaResolveGraphQLResponse(ctx, plan, &out); err != nil {
					b.Fatal(err)
				}
			}
			// Warm an entire retry interval. A one-iteration run on a
			// persistent miss then measures the cost of the next probe.
			for range 16 {
				run()
			}
			require.Equal(b, want, out.String())

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
			require.Equal(b, want, out.String())
			b.ReportMetric(float64(item.Arena.Peak()), "arena-peak-B")
			runtime.KeepAlive(item)
		})
	}
}
