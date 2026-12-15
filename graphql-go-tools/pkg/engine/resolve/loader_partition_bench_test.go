package resolve

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

func BenchmarkPartitionResponseErrors(b *testing.B) {
	const single = `{"errors":[{"message":"bad","path":["f0",1]}]}`
	const multiple = `{"errors":[{"message":"bad","path":["f0",1]},{"message":"missing","path":["f7",2]}]}`
	for _, tc := range []struct {
		name      string
		entries   int
		response  string
		unmatched bool
	}{
		{"Clean", 3, `{"data":{"f0":[],"f1":[],"f2":[]}}`, false},
		{"Empty", 3, `{"errors":[]}`, false},
		{"Small", 3, single, false},
		{"Large", 12, single, false},
		{"Multiple8", 8, multiple, false},
		{"Multiple12", 12, multiple, false},
		{"Unmatched", 3, `{"errors":[{"message":"bad","path":["unknown",1]}]}`, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			inputArena := arena.NewMonotonicArena()
			defer inputArena.Release()
			response, err := astjson.ParseWithArena(inputArena, tc.response)
			require.NoError(b, err)
			a := arena.NewMonotonicArena()
			defer a.Release()
			l := Loader{jsonArena: a}
			prepared := &preparedFetch{
				multiEntries: make([]preparedMultiEntry, tc.entries),
				res:          &result{},
				item:         &FetchItem{},
			}
			for i := range prepared.multiEntries {
				prepared.multiEntries[i].entry = &MultiEntityFetchEntry{Alias: "f" + strconv.Itoa(i)}
			}
			parts, unmatched, err := l.partitionResponseErrors(prepared, response)
			require.NoError(b, err)
			require.Equal(b, tc.unmatched, unmatched)
			if unmatched {
				require.Error(b, prepared.res.subgraphError)
				require.Len(b, l.errors.GetArray(), 1)
			} else if items := response.GetArray("errors"); len(items) > 0 {
				require.Same(b, items[0], parts[0].GetArray()[0])
				if len(items) > 1 {
					require.Same(b, items[1], parts[7].GetArray()[0])
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				l.errors = nil
				clear(l.subgraphErrors)
				prepared.res.subgraphError = nil
				a.Reset()
				if _, _, err := l.partitionResponseErrors(prepared, response); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(a.Len()), "arena-B/op")
		})
	}
}
