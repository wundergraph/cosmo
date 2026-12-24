package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkMarshalPlainStrings(b *testing.B) {
	const count = 64
	input := "[" + strings.Repeat(`"apricot",`, count-1) + `"apricot"]`
	v := MustParse(input)
	dst := v.MarshalTo(nil)
	require.Equal(b, input, string(dst))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		dst = v.MarshalTo(dst[:0])
	}
	b.ReportMetric(count*float64(b.N)/b.Elapsed().Seconds(), "strings/s")
	require.Equal(b, input, string(dst))
}
