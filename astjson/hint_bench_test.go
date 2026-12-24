package astjson

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkFieldLookup(b *testing.B) {
	names := []string{
		"id", "name", "type", "price", "size", "unit", "color", "stock",
		"description", "brand", "weight", "height", "width", "depth", "category", "sku",
		"code", "rating", "available", "currency", "discount", "tags", "images", "origin",
		"region", "warehouse", "supplier", "createdAt", "updatedAt", "quantity", "cost", "status",
	}
	for _, size := range []int{8, len(names)} {
		b.Run(fmt.Sprintf("%d", size), func(b *testing.B) {
			benchmarkFieldLookup(b, names[:size])
		})
	}
}

func benchmarkFieldLookup(b *testing.B, keys []string) {
	o := &Object{}
	for i := range keys {
		o.Set(nil, strings.Clone(keys[i]), valueTrue)
	}
	run := func(b *testing.B, read func() int) {
		require.Equal(b, len(keys), read())
		b.ReportAllocs()
		b.ResetTimer()
		var hits int
		for b.Loop() {
			hits = read()
		}
		require.Equal(b, len(keys), hits)
	}
	b.Run("ordered", func(b *testing.B) {
		run(b, func() int {
			hits := 0
			hint := 0
			for _, key := range keys {
				v, next := o.GetHinted(key, hint)
				hint = next
				if v == valueTrue {
					hits++
				}
			}
			return hits
		})
	})
	b.Run("reverse", func(b *testing.B) {
		positions := make([]int, len(keys))
		run(b, func() int {
			hits := 0
			hint := 0
			for i := len(keys) - 1; i >= 0; i-- {
				v, next := o.GetHintedOr(keys[i], hint, positions[i])
				hint = next
				positions[i] = next - 1
				if v == valueTrue {
					hits++
				}
			}
			return hits
		})
	})
}
