package resolve

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

func BenchmarkEntityProducerSignals(b *testing.B) {
	for _, tc := range []struct {
		name, bID, dID, want string
	}{
		{"matching", "1", "2", "Ada"},
		{"different", "3", "4", "Kim"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			l := parallelLoader(context.Background())
			l.enableEntityReuse = true
			seed := `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":` + tc.bID +
				`},"c":{"__typename":"Employee","id":2},"d":{"__typename":"Employee","id":` + tc.dID + `}}`
			pair := func(a, b string) *FetchTreeNode {
				return Parallel(
					siblingFetch(FakeDataSource(`{"data":{"_entities":[{"name":"Ada"}]}}`), a, "name"),
					siblingFetch(FakeDataSource(`{"data":{"_entities":[{"nick":"Kim"}]}}`), b, "nick"),
				)
			}
			tree := Sequence(pair("a", "b"), pair("c", "d"))
			run := func() {
				l.Init(l.ctx, l.info)
				l.dataBuffer.Set(astjson.MustParse(seed))
				if err := l.ResolveFetchNode(tree); err != nil {
					b.Fatal(err)
				}
			}
			run()
			require.Equal(b, tc.want, string(l.dataBuffer.Get().GetStringBytes("b", "nick")))
			require.Equal(b, tc.want, string(l.dataBuffer.Get().GetStringBytes("d", "nick")))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
		})
	}
}
