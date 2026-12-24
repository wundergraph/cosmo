package resolve

import (
	"strconv"
	"testing"

	"github.com/wundergraph/astjson"
)

func BenchmarkBatchPreparation(b *testing.B) {
	for _, tc := range []struct {
		name   string
		unique int
	}{{"unique", 2048}, {"interleaved", 512}} {
		b.Run(tc.name, func(b *testing.B) {
			items := make([]*astjson.Value, 2048)
			for i := range items {
				items[i] = astjson.MustParse(`{"id":"` + strconv.Itoa(i%tc.unique) + `"}`)
			}
			loader := &Loader{ctx: NewContext(b.Context())}
			fetch := &BatchEntityFetch{Input: BatchInput{
				Items:     []InputTemplate{plainIDTemplate()},
				Separator: InputTemplate{Segments: []TemplateSegment{{SegmentType: StaticSegmentType, Data: []byte(",")}}},
			}}
			// Prepare several siblings before any of their fetches finish.
			prepare := func() {
				var results [4]result
				for i := range results {
					err := loader.prepareBatchEntityFetch(&FetchItem{}, fetch, items, &results[i], &preparedFetch{})
					if err != nil {
						b.Fatal(err)
					}
				}
				for i := range results {
					if len(results[i].batchStats) != tc.unique {
						b.Fatal("incorrect number of groups")
					}
					batchEntityToolPool.Put(results[i].tools)
				}
			}
			prepare()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				prepare()
			}
		})
	}
}
