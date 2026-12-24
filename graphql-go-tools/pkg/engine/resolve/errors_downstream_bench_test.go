package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

func BenchmarkAppendSubgraphError(b *testing.B) {
	for _, tc := range []struct {
		name, input string
	}{
		{"Message", `[{"message":"product unavailable"}]`},
		{"Details", `[{"message":"product unavailable","locations":[{"line":2,"column":15}],"path":["user","orders",3,"sku"],"extensions":{"code":"DOWN","retry":true}}]`},
		{"ExtraField", `[{"message":"product unavailable","extra":true}]`},
		{"ExtraFieldLast", `[{"message":"product unavailable","path":["user","orders",3],"extensions":{"code":"DOWN"}},{"message":"no price","path":["user","price"],"extensions":{"code":"DOWN"}},{"message":"unknown item","extra":true}]`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := astjson.MustParse(tc.input)
			values := input.GetArray()
			l := Loader{}
			res := &result{ds: DataSourceInfo{Name: "store"}, statusCode: 503}
			item := &FetchItem{ResponsePath: "query.user"}
			require.NoError(b, l.appendSubgraphError(res, item, input, values))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				clear(l.subgraphErrors)
				res.subgraphError = nil
				if err := l.appendSubgraphError(res, item, input, values); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
