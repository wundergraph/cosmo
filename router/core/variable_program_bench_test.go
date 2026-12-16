package core

import (
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
)

const teamSchema = `type Query { team(id: ID!, first: Int!, second: Int!, name: String, enabled: Boolean, rate: Float): String }`
const teamQuery = `query Q($id: ID!) { team(id:$id, first:3, second:7, name:"red", enabled:true, rate:1.5) }`

func newLiteralProcessor(tb testing.TB, schema string) *OperationProcessor {
	tb.Helper()
	doc, report := astparser.ParseGraphqlDocumentString(schema)
	require.False(tb, report.HasErrors())
	require.NoError(tb, asttransform.MergeDefinitionWithBaseSchema(&doc))
	caches := NewOperationCaches()
	tb.Cleanup(caches.Close)
	caches.Normalization = newTestRistrettoCache[NormalizationCacheEntry](tb)
	caches.VariablesNormalization = newTestRistrettoCache[VariablesNormalizationCacheEntry](tb)
	caches.RemapVariables = newTestRistrettoCache[RemapVariablesCacheEntry](tb)
	caches.Validation = newTestRistrettoCache[bool](tb)
	processor, err := NewOperationProcessor(OperationProcessorOptions{
		Caches: caches, Executor: &Executor{ClientSchema: &doc, RouterSchema: &doc},
		MaxOperationSizeInBytes: 1 << 20, ParseKitPoolSize: runtime.GOMAXPROCS(0),
	})
	require.NoError(tb, err)
	return processor
}

func BenchmarkScalarLiteralExtraction(b *testing.B) {
	for _, mode := range []string{"Serial", "Parallel"} {
		b.Run(mode, func(b *testing.B) {
			p := newLiteralProcessor(b, teamSchema)
			var worker atomic.Uint64
			newRequest := func() func() error {
				id := worker.Add(1) << 40
				return func() error {
					id++
					k := NewOperationKit(p)
					defer k.Free()
					vars := strconv.AppendUint([]byte(`{"id":`), id, 10)
					k.parsedOperation.Request = GraphQLRequest{Query: teamQuery, OperationName: "Q", Variables: append(vars, '}')}
					if err := k.unmarshalOperation(); err != nil {
						return err
					}
					if err := k.Parse(); err != nil {
						return err
					}
					if _, err := k.NormalizeOperation("test", false); err != nil {
						return err
					}
					if _, err := k.ValidateOperation(); err != nil {
						return err
					}
					if _, _, err := k.NormalizeVariables(); err != nil {
						return err
					}
					if _, err := k.RemapVariables(false); err != nil {
						return err
					}
					return k.ValidateOperationVariables(false, k.parsedOperation.RemapVariables, nil)
				}
			}
			run := newRequest()
			for range 3 {
				require.NoError(b, run())
				p.caches.Wait()
			}
			for range 2048 {
				require.NoError(b, run())
			}
			p.caches.Wait()
			b.ReportAllocs()
			b.ResetTimer()
			if mode == "Parallel" {
				b.RunParallel(func(pb *testing.PB) {
					run := newRequest()
					for pb.Next() {
						if err := run(); err != nil {
							b.Error(err)
							return
						}
					}
				})
				return
			}
			for b.Loop() {
				if err := run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
