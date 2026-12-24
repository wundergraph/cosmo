package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/go-arena"
)

func BenchmarkRejectedSubgraphRequest(b *testing.B) {
	for _, name := range []string{"Authorization", "RateLimit"} {
		b.Run(name, func(b *testing.B) {
			a := arena.NewMonotonicArena()
			defer a.Release()
			l := Loader{ctx: &Context{}, jsonArena: a}
			item := &FetchItem{ResponsePath: "query.user"}
			res := &result{ds: DataSourceInfo{Name: "store"}}
			if name == "Authorization" {
				res.authorizationRejected = true
				res.authorizationRejectedReasons = []string{"missing read permission", "account locked"}
			} else {
				res.rateLimitRejected = true
				res.rateLimitRejectedReason = "quota exceeded"
				l.ctx.RateLimitOptions.ErrorExtensionCode = RateLimitErrorExtensionCode{Enabled: true, Code: "RATE_LIMIT"}
			}
			require.NoError(b, l.mergeResult(item, res, nil))
			require.NotNil(b, l.errors)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				l.errors = nil
				clear(l.subgraphErrors)
				res.subgraphError = nil
				a.Reset()
				if err := l.mergeResult(item, res, nil); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(a.Len()), "arena-B/op")
		})
	}
}
