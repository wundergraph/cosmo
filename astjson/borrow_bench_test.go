package astjson

import (
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func BenchmarkBorrow(b *testing.B) {
	b.Run("input", func(b *testing.B) {
		data := []byte(`{"id":12,"description":"` + strings.Repeat("plain text ", 1024) + `"}`)
		a := arena.NewMonotonicArena()
		v, err := ParseBytesWithArenaNoCopy(a, data)
		require.NoError(b, err)
		require.Equal(b, data, v.MarshalTo(nil))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			a.Reset()
			v, err = ParseBytesWithArenaNoCopy(a, data)
			if err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(a.Len()), "arena-B/op")
		require.Equal(b, 12, v.GetInt("id"))
		runtime.KeepAlive(data)
	})
	b.Run("keys", func(b *testing.B) {
		keys := []string{"name", "description", "unitPrice", "quantity", "dateReceived", "color", "size", "available"}
		a := arena.NewMonotonicArena()
		build := func() *Object {
			a.Reset()
			o := ObjectValue(a).GetObject()
			for _, key := range keys {
				o.SetStableKey(a, key, valueTrue)
			}
			return o
		}
		o := build()
		require.Equal(b, len(keys), o.Len())
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			o = build()
		}
		b.ReportMetric(float64(a.Len()), "arena-B/op")
		require.Same(b, valueTrue, o.Get("available"))
		runtime.KeepAlive(keys)
	})
}
