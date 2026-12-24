package core

import (
	"crypto/sha256"
	"fmt"
	"runtime"
	"runtime/debug"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router/internal/persistedoperation"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/apq"
)

func TestIndependentParserDoesNotReleaseAPooledParser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestOperationProcessor(t, OperationProcessorOptions{ParseKitPoolSize: 1})
		independent := NewIndependentOperationKit(p)
		independent.Free()
		require.Nil(t, independent.kit)
		first := NewOperationKit(p)
		NewIndependentOperationKit(p).Free()
		acquired := make(chan *OperationKit, 1)
		go func() { acquired <- NewOperationKit(p) }()
		synctest.Wait()
		require.Empty(t, acquired)
		first.Free()
		require.Nil(t, first.kit)
		second := <-acquired
		first.Free()
		second.Free()
	})
}

func TestIdleParseKitCanBeCollected(t *testing.T) {
	p := newTestOperationProcessor(t, OperationProcessorOptions{ParseKitPoolSize: 2})
	first, second := NewOperationKit(p), NewOperationKit(p)
	require.NotSame(t, first.kit.doc, second.kit.doc)
	doc := weak.Make(first.kit.doc)
	first.Free()
	for range 3 {
		runtime.GC()
	}
	require.Nil(t, doc.Value())
	second.Free()
}

func TestParseKitRetention(t *testing.T) {
	for _, tc := range []struct {
		name          string
		input, output int
		keep          bool
	}{
		{"Both buffers are at the limit", 1 << 20, 1 << 20, true},
		{"The input exceeds the limit", 1<<20 + 1, 0, false},
		{"The normalized operation exceeds the limit", 0, 1<<20 + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer debug.SetGCPercent(debug.SetGCPercent(-1))
			p := newTestOperationProcessor(t, OperationProcessorOptions{ParseKitPoolSize: 1})
			k := NewOperationKit(p)
			// The race detector can drop a Put, so retry until we get the same kit back.
			for range 32 {
				kit := k.kit
				kit.numOperations = 2
				kit.doc.Input.RawBytes = make([]byte, tc.input)
				kit.doc.Input.Variables = []byte(`{"id":42}`)
				kit.normalizedOperation.Grow(tc.output)
				_, err := kit.normalizedOperation.WriteString("query")
				require.NoError(t, err)
				_, err = kit.keyGen.WriteString("key")
				require.NoError(t, err)
				_, err = kit.sha256Hash.Write([]byte("query"))
				require.NoError(t, err)
				k.Free()
				require.Empty(t, p.parseKitSemaphore)

				k = NewOperationKit(p)
				if !tc.keep {
					require.NotSame(t, kit, k.kit)
					require.LessOrEqual(t, cap(k.kit.doc.Input.RawBytes), 1<<20)
					require.LessOrEqual(t, k.kit.normalizedOperation.Cap(), 1<<20)
					k.Free()
					return
				}
				if k.kit != kit {
					continue
				}
				require.Zero(t, k.kit.numOperations)
				require.Nil(t, k.kit.doc.Input.Variables)
				require.Empty(t, k.kit.doc.Input.RawBytes)
				require.Zero(t, k.kit.normalizedOperation.Len())
				require.Equal(t, xxhash.Sum64(nil), k.kit.keyGen.Sum64())
				require.Equal(t, sha256.New().Sum(nil), k.kit.sha256Hash.Sum(nil))
				k.Free()
				return
			}
			k.Free()
			t.Fatal("no released parse kit was reacquired")
		})
	}
}

// A document with several operations is cached under a key with the operation name.
// A hit doesn't parse, so the released parser can't tell which key it was.
func TestAutomaticPersistedOperationHitRenewsTheEntryWithTheOperationName(t *testing.T) {
	store, err := apq.NewMemoryStore(1<<20, time.Minute)
	require.NoError(t, err)
	p, _ := newManifestProcessor(t, persistedoperation.Options{APQStore: store})
	p.operationCache.automaticPersistedOperationCacheTtl = 60
	cache := p.operationCache.persistedOperationNormalizationCache

	const query = "query A { old } query B { new }"
	hash := sha256.Sum256([]byte(query))
	request := func(query string) (hit bool, ttl time.Duration) {
		k := NewOperationKit(p)
		defer k.Free()
		require.NoError(t, k.UnmarshalOperationFromBody(fmt.Appendf(nil,
			`{"query":%q,"operationName":"B","extensions":{"persistedQuery":{"version":1,"sha256Hash":"%x"}}}`, query, hash)))
		hit, isAPQ, err := k.FetchPersistedOperation(t.Context(), &ClientInfo{Name: "web"})
		require.NoError(t, err)
		if !hit {
			require.NoError(t, k.Parse())
		}
		_, err = k.NormalizeOperation("web", isAPQ)
		require.NoError(t, err)
		cache.Wait()
		ttl, ok := cache.GetTTL(k.generatePersistedOperationCacheKey("web", nil, true))
		require.True(t, ok)
		return hit, ttl
	}
	hit, _ := request(query)
	require.False(t, hit)
	time.Sleep(1100 * time.Millisecond)
	hit, ttl := request("")
	require.True(t, hit)
	require.Greater(t, ttl, 59*time.Second)
}

func BenchmarkOperationProcessorFirstParse(b *testing.B) {
	caches := NewOperationCaches()
	b.Cleanup(caches.Close)
	opts := OperationProcessorOptions{Caches: caches, ParseKitPoolSize: 16}
	run := func() error {
		p, err := NewOperationProcessor(opts)
		if err != nil {
			return err
		}
		kit := NewOperationKit(p)
		defer kit.Free()
		kit.parsedOperation.Request.Query = "{ hello }"
		return kit.Parse()
	}
	for _, mode := range []string{"Serial", "Parallel"} {
		b.Run(mode, func(b *testing.B) {
			require.NoError(b, run())
			b.ReportAllocs()
			b.ResetTimer()
			if mode == "Parallel" {
				b.RunParallel(func(pb *testing.PB) {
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
