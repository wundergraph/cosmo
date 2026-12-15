package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkParseCompactFields(b *testing.B) {
	for _, tc := range []struct{ name, row string }{
		{"scalars", `{"label":"maple","location":"shelf","stock":241,"price":1.25,"note":"ready"}`},
		{"escaped", `{"label":"maple","location":"top\nshelf","stock":241,"price":1.25,"note":"ready"}`},
		{"nested", `{"label":"maple","location":"shelf","stock":241,"price":1.25,"sizes":[2,3]}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			doc := "[" + strings.Repeat(tc.row+",", 4095) + tc.row + "]"
			v := benchmarkParseScalars(b, doc)
			require.Equal(b, doc, v.String())
		})
	}
}

func BenchmarkParseObjectFixtures(b *testing.B) {
	for _, tc := range []struct{ name, doc string }{
		{"small", smallFixture},
		{"medium", mediumFixture},
		{"large", largeFixture},
		{"bunchFields", getFromFile("testdata/bunchFields.json")},
		{"canada", canadaFixture},
		{"twitter", twitterFixture},
		{"citm", citmFixture},
	} {
		b.Run(tc.name+"/heap", func(b *testing.B) {
			v, err := Parse(tc.doc)
			require.NoError(b, err)
			require.NotNil(b, v)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				v, err = Parse(tc.doc)
				if err != nil {
					b.Fatal(err)
				}
			}
			require.NotNil(b, v)
		})
		b.Run(tc.name+"/arena", func(b *testing.B) {
			benchmarkParseScalars(b, tc.doc)
		})
	}
}
