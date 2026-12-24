package astvalidation

import (
	"os"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func BenchmarkOperationVisitors(b *testing.B) {
	def, report := astparser.ParseGraphqlDocumentString(`
		directive @stream(label: String, initialCount: Int) on FIELD
		type Query { items(limit: Int): [Item!]! }
		type Item { id: ID! }
		extend type Item { name: String, detail: String }
	`)
	require.False(b, report.HasErrors(), report.Error())
	require.NoError(b, asttransform.MergeDefinitionWithBaseSchema(&def))
	astnormalization.NewDefinitionNormalizer().NormalizeDefinition(&def, &report)
	require.False(b, report.HasErrors(), report.Error())
	require.Equal(b, Valid, DefaultDefinitionValidator().Validate(&def, &report), report.Error())

	// Promoted methods affect the linked executable even when no visitor calls them.
	exe, err := os.Executable()
	require.NoError(b, err)
	info, err := os.Stat(exe)
	require.NoError(b, err)

	// Share the schema. Each worker reuses its own mutable document and visitors.
	newWorker := func(b *testing.B) func() {
		parser := astparser.NewParser()
		op := ast.NewSmallDocument()
		var report operationreport.Report
		normalizer := newDeferPrevalidationNormalizer("")
		validator := DefaultOperationValidator()
		extractor := astnormalization.NewWithOpts(astnormalization.WithExtractVariables())
		run := func() {
			op.Reset()
			op.Input.ResetInputString(`
				query Items($show: Boolean!) {
					items(limit: 10) @stream(initialCount: 1, label: "items") {
						id ...Fields
						... @defer(label: "extra") { detail }
					}
				}
				fragment Fields on Item { name @include(if: $show) id @skip(if: true) }
			`)
			op.Input.Variables = append(op.Input.Variables[:0], `{"show":true}`...)
			report.Reset()
			parser.Parse(op, &report)
			if report.HasErrors() {
				b.Error(report.Error())
				return
			}
			normalizer.NormalizeOperation(op, &def, &report)
			if report.HasErrors() || validator.Validate(op, &def, &report) != Valid {
				b.Error(report.Error())
				return
			}
			extractor.NormalizeOperation(op, &def, &report)
			if report.HasErrors() {
				b.Error(report.Error())
			}
		}
		run()
		return run
	}

	b.Run("serial", func(b *testing.B) {
		run := newWorker(b)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			run()
		}
		b.ReportMetric(float64(info.Size()), "binary-bytes")
	})
	b.Run("parallel", func(b *testing.B) {
		workers := make([]func(), runtime.GOMAXPROCS(0))
		for i := range workers {
			workers[i] = newWorker(b)
		}
		var next atomic.Uint32
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			run := workers[next.Add(1)-1]
			for pb.Next() {
				run()
			}
		})
		b.ReportMetric(float64(info.Size()), "binary-bytes")
	})
}
