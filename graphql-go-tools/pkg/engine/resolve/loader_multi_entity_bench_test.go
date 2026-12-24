package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

func BenchmarkPrepareMultiEntityFetch(b *testing.B) {
	l := parallelLoader(b.Context())
	l.dataBuffer.Set(astjson.MustParse(`{"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2}}`))
	item := &FetchItem{Fetch: twoEntryMultiFetch(nil)}
	prepare := func() *preparedFetch {
		p, err := l.preparePhase(item)
		if err != nil {
			b.Fatal(err)
		}
		return p
	}
	p := prepare()
	require.False(b, p.skipLoad)
	require.Len(b, p.multiEntries, 2)
	require.Equal(b, "products-id", p.res.ds.ID)
	batchEntityToolPool.Put(p.res.tools)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		batchEntityToolPool.Put(prepare().res.tools)
	}
}
