package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkScanPlainString(b *testing.B) {
	long := strings.Repeat("plain text ", 45)
	const rest = `,"next":"another field after this one"}`
	for _, tc := range []struct{ name, text, tail string }{
		{"OneByteField", "a", rest},
		{"ShortField", "pear", rest},
		{"ShortTail", "pear", ""},
		{"QuoteInBlock", long, rest},
		{"QuoteInTail", long, ""},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := tc.text + `"` + tc.tail
			s, tail, plain, err := parseRawStringFast(input)
			require.NoError(b, err)
			require.Equal(b, tc.text, s)
			require.Equal(b, tc.tail, tail)
			require.True(b, plain)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, _, _, err := parseRawStringFast(input); err != nil {
					b.Fatal(err)
				}
			}
			scanned := float64(len(tc.text)+1) * float64(b.N)
			b.ReportMetric(scanned/(1<<20)/b.Elapsed().Seconds(), "MiB/s")
		})
	}
}
