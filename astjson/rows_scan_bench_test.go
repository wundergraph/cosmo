package astjson

import (
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

// Count the layout and its backing storage before allocator rounding.
func rowLayoutBytes(l *RowLayout) uintptr {
	n := unsafe.Sizeof(*l) + uintptr(cap(l.columns))*unsafe.Sizeof(rowColumn{})
	for _, c := range l.columns {
		if c.long != nil {
			n += unsafe.Sizeof(*c.long) + uintptr(len(*c.long))
		}
	}
	return n
}

func BenchmarkRowMatcher(b *testing.B) {
	const row = `{"label":"maple","stock":241}`
	const text = `{"label":"maple tree growing in the garden near the old stone wall","color":"red"}`
	const number = `{"stock":241,"sold":17,"pending":0}`
	const decimal = `{"label":"maple","stock":2.41}`
	const boolean = `{"label":"maple","active":true}`
	mixed := []RowField{{"label", TypeString}, {"stock", TypeNumber}}
	array := func(row string) string {
		return "[" + strings.Repeat(row+",", 2047) + row + "]"
	}
	for _, tc := range []struct {
		name     string
		fields   []RowField
		input    string
		deferred bool
	}{
		{"strings", []RowField{{"label", TypeString}, {"color", TypeString}}, array(text), true},
		{"integers", []RowField{{"stock", TypeNumber}, {"sold", TypeNumber}, {"pending", TypeNumber}}, array(number), true},
		{"mixed", mixed, array(row), true},
		{"earlyDecimal", mixed, "[" + decimal + "," + strings.Repeat(row+",", 2046) + row + "]", true},
		{"longDecimal", mixed, "[" + row + `,{"label":"maple","stock":` + strings.Repeat("9", 32<<10) + ".5}]", true},
		{"lateMismatch", mixed, "[" + strings.Repeat(row+",", 2047) + `{"label":"maple","stock":null}]`, false},
		{"decimals", mixed, array(decimal), true},
		{"booleans", []RowField{{"label", TypeString}, {"active", TypeTrue}}, array(boolean), true},
		{"short", mixed, "[" + row + "]", true},
		{"smallMiss", mixed, `[{"other":1}]`, false},
	} {
		for _, mode := range []string{"scalar", "auto"} {
			b.Run("case="+tc.name+"/mode="+mode, func(b *testing.B) {
				l := NewRowLayout(tc.fields)
				if mode == "scalar" {
					l.columns[0].mask = 0
				}
				input := []byte(tc.input)
				defer runtime.KeepAlive(input)
				a := arena.NewMonotonicArena()
				defer a.Release()
				var d RowDecoder
				defer d.Reset()
				decode := func() *Value {
					d.Reset()
					a.Reset()
					d.Add(l)
					v, err := d.ParseBytesWithArenaNoCopy(a, input)
					if err != nil {
						b.Fatal(err)
					}
					return v
				}
				v := decode()
				require.Equal(b, tc.deferred, v.s != "")
				require.Equal(b, tc.input, v.String())
				b.SetBytes(int64(len(input)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					v = decode()
				}
				b.ReportMetric(float64(rowLayoutBytes(l)), "B/layout")
				require.Equal(b, tc.deferred, v.s != "")
			})
		}
	}
}
