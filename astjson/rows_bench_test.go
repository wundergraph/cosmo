package astjson

import (
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func BenchmarkProjectRows(b *testing.B) {
	const row = `{"label":"maple","stock":241,"price":1.25,"active":true}`
	const rows = 4096
	prefix := "[" + strings.Repeat(row+",", rows-1)
	for _, tc := range []struct {
		name, last        string
		read, deduplicate bool
	}{
		{"untouched", row, false, false},
		{"deduplicate", row, false, true},
		{"readAll", row, true, false},
		{"lastMismatch", strings.Replace(row, "true", "null", 1), false, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := []byte(prefix + tc.last + "]")
			a := arena.NewMonotonicArena()
			defer a.Release()
			dst := make([]byte, 0, len(input))
			parse := rowBenchmarkParser(b)
			project := func() ([]byte, int) {
				a.Reset()
				v, err := parse(a, input)
				if err != nil {
					b.Fatal(err)
				}
				if tc.deduplicate {
					DeduplicateObjectKeysRecursively(v)
				}
				var total int
				if tc.read {
					for _, item := range v.GetArray() {
						total += item.GetInt("stock")
					}
				}
				return v.MarshalTo(dst), total
			}

			out, total := project()
			require.Equal(b, input, out)
			if tc.read {
				require.Equal(b, rows*241, total)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				out, total = project()
			}
			b.ReportMetric(float64(a.Len()), "arena-B/op")
			require.Equal(b, input, out)
			if tc.read {
				require.Equal(b, rows*241, total)
			}
			runtime.KeepAlive(input)
			runtime.KeepAlive(parse)
		})
	}
}

func rowBenchmarkParser(b *testing.B) func(arena.Arena, []byte) (*Value, error) {
	layout := NewRowLayout([]RowField{
		{Name: "label", Kind: TypeString},
		{Name: "stock", Kind: TypeNumber},
		{Name: "price", Kind: TypeNumber},
		{Name: "active", Kind: TypeTrue},
	})
	var d RowDecoder
	b.Cleanup(d.Reset)
	return func(a arena.Arena, input []byte) (*Value, error) {
		d.Reset()
		d.Add(layout)
		return d.ParseBytesWithArenaNoCopy(a, input)
	}
}

// Compare lookup cost under GC pressure with the full cost of registering,
// parsing, appending and resetting once per request.
func BenchmarkRowDecoder(b *testing.B) {
	layout := NewRowLayout([]RowField{{Name: "n", Kind: TypeNumber}})
	input := []byte(`[{"n":1}]`)
	for _, mode := range []string{"append", "appendGC", "reuse", "fresh"} {
		b.Run(mode, func(b *testing.B) {
			if mode == "appendGC" {
				stop, done := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					for {
						select {
						case <-stop:
							return
						default:
							runtime.GC()
						}
					}
				}()
				defer func() { close(stop); <-done }()
			}
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				a := arena.NewMonotonicArena()
				defer a.Release()
				dst := make([]byte, 0, len(input))
				parse := func(d *RowDecoder) *Value {
					d.Add(layout)
					v, err := d.ParseBytesWithArenaNoCopy(a, input)
					if err != nil {
						panic(err)
					}
					return v
				}
				d := new(RowDecoder)
				v := parse(d)
				if mode == "append" || mode == "appendGC" {
					for pb.Next() {
						if _, ok := v.AppendRows(dst, layout); !ok {
							panic("unexpected fallback")
						}
					}
					d.Reset()
					return
				}
				d.Reset()
				for pb.Next() {
					a.Reset()
					if mode == "fresh" {
						d = new(RowDecoder)
					}
					if _, ok := parse(d).AppendRows(dst, layout); !ok {
						panic("unexpected fallback")
					}
					d.Reset()
				}
			})
			runtime.KeepAlive(input)
		})
	}
}
