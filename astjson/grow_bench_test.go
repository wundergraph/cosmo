package astjson

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func fieldBatch(first, count int) string {
	var doc strings.Builder
	doc.WriteByte('{')
	for i := range count {
		if i != 0 {
			doc.WriteByte(',')
		}
		fmt.Fprintf(&doc, `"key%02d":true`, first+i)
	}
	doc.WriteByte('}')
	return doc.String()
}

func BenchmarkMergeFields(b *testing.B) {
	for _, tc := range []struct {
		name                              string
		base, first, batches, width, want int
	}{
		{"disjoint", 4, 4, 2, 8, 20},
		{"overlap", 16, 0, 1, 16, 17},
		{"small-batches", 32, 32, 16, 2, 64},
	} {
		start := fieldBatch(0, tc.base)
		if tc.name == "overlap" {
			// The first field is new and the other 15 already exist.
			start = fieldBatch(1, tc.base)
		}
		updates := make([]*Value, tc.batches)
		for i := range updates {
			// Only the globally rooted true singleton is inserted into the arena.
			updates[i] = MustParse(fieldBatch(tc.first+i*tc.width, tc.width))
		}
		for _, mode := range []string{"heap", "arena"} {
			b.Run(tc.name+"/"+mode, func(b *testing.B) {
				var a arena.Arena
				var initial int
				if mode == "arena" {
					a = arena.NewMonotonicArena()
					_, err := ParseWithArena(a, start)
					require.NoError(b, err)
					initial = a.Len()
				}
				merge := func() *Value {
					if a != nil {
						a.Reset()
					}
					left, err := ParseWithArena(a, start)
					if err != nil {
						b.Fatal(err)
					}
					for _, batch := range updates {
						if _, _, err := MergeValues(a, left, batch); err != nil {
							b.Fatal(err)
						}
					}
					return left
				}
				v := merge()
				require.Equal(b, tc.want, v.GetObject().Len())
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					v = merge()
				}
				if a != nil {
					b.ReportMetric(float64(a.Len()-initial), "merge-arena-B/op")
				}
				require.Equal(b, tc.want, v.GetObject().Len())
				runtime.KeepAlive(a)
			})
		}
	}

	// Parse both objects. The first key on the right is new, then every
	// key in the full destination appears once in its original order.
	for _, size := range []int{8, 64, 1000} {
		leftDoc, rightDoc := fieldBatch(1, size), fieldBatch(0, size+1)
		for _, mode := range []string{"heap", "arena"} {
			b.Run(fmt.Sprintf("new-first/%d/%s", size, mode), func(b *testing.B) {
				var a arena.Arena
				if mode == "arena" {
					a = arena.NewMonotonicArena()
				}
				parse := func(doc string) *Value {
					v, err := ParseWithArena(a, doc)
					if err != nil {
						b.Fatal(err)
					}
					return v
				}
				left, right := parse(leftDoc), parse(rightDoc)
				require.Equal(b, size, cap(left.GetObject().kvs))
				var initial int
				if a != nil {
					initial = a.Len()
				}
				_, _, err := MergeValues(a, left, right)
				require.NoError(b, err)
				require.Equal(b, size+1, left.GetObject().Len())
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if a != nil {
						a.Reset()
					}
					left, right = parse(leftDoc), parse(rightDoc)
					if _, _, err := MergeValues(a, left, right); err != nil {
						b.Fatal(err)
					}
				}
				if a != nil {
					b.ReportMetric(float64(a.Len()-initial), "merge-arena-B/op")
				}
				require.Equal(b, size+1, left.GetObject().Len())
				require.Equal(b, "key00", left.GetObject().kvs[size].k)
				runtime.KeepAlive(a)
			})
		}
	}
}
