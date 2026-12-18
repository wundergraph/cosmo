package core

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/apq"
)

func TestPreparedOperationBeforeCachedAPQRenewal(t *testing.T) {
	const single = "query Selected { __typename }"
	const multiple = "query First { __typename } " + single
	for _, tc := range []struct {
		name, persisted, prepared string
		count                     int
	}{
		{"single operation APQ following a multi-operation hit", single, multiple, 2},
		{"multi-operation APQ following a single operation hit", multiple, single, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newReplayServer(t, preparedSchema, true)
			h := server.h
			store, err := apq.NewMemoryStore(1<<20, time.Minute)
			require.NoError(t, err)
			client, err := persistedoperation.NewClient(&persistedoperation.Options{APQStore: store})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, client.Close()) })
			caches := h.operationProcessor.caches
			caches.PersistedOperation = newPreparedTestCache[NormalizationCacheEntry](t)
			processor, err := NewOperationProcessor(OperationProcessorOptions{
				Executor: h.executor, Caches: caches, ParseKitPoolSize: 1, IntrospectionEnabled: true,
				MaxOperationSizeInBytes: 1 << 20, PersistedOperationClient: client,
				EnablePersistedOperationsCache: true, AutomaticPersistedOperationCacheTtl: 60,
			})
			require.NoError(t, err)
			h.operationProcessor = processor
			run := func(body string) replayResult {
				t.Helper()
				got := server.replay(t, replayInput{subject: "user", client: "web", body: body})
				require.Empty(t, got.err)
				return got
			}
			body := fmt.Sprintf(`{"query":%q,"operationName":"Selected"}`, tc.prepared)
			run(body)
			run(body)
			p := preparedFor(t, h, replayInput{body: body})
			require.NotNil(t, p)
			require.Equal(t, tc.count, p.numOperations)

			hash := fmt.Sprintf("%x", sha256.Sum256([]byte(tc.persisted)))
			suffix := fmt.Sprintf(`"operationName":"Selected","extensions":{"persistedQuery":{"version":1,"sha256Hash":%q}}}`, hash)
			run(fmt.Sprintf(`{"query":%q,`, tc.persisted) + suffix)
			// A parse of the original document would populate the AST. On the
			// prepared hit only the selected metadata should be present.
			kit := processor.parseKits[0]
			require.Zero(t, kit.numOperations)
			require.Zero(t, kit.doc.Input.Length)
			require.Nil(t, kit.doc.Input.Variables)
			h.spanNameFormatter = func(r *http.Request) string {
				require.Equal(t, tc.count, kit.numOperations)
				require.Empty(t, kit.doc.RootNodes)
				return DefaultSpanNameFormatter(r)
			}
			run(body)
			h.spanNameFormatter = DefaultSpanNameFormatter

			// Use a much longer renewal interval so no sleep or clock precision
			// assumption is needed to tell a renewal from the original entry.
			processor.operationCache.automaticPersistedOperationCacheTtl = 3600
			got := run("{" + suffix)
			require.True(t, got.operation.PersistedOperationCacheHit)
			check := NewOperationKit(processor)
			defer check.Free()
			require.NoError(t, check.UnmarshalOperationFromBody([]byte("{"+suffix)))
			named := tc.persisted == multiple
			key := check.generatePersistedOperationCacheKey("web", nil, named)
			ttl, ok := caches.PersistedOperation.GetTTL(key)
			require.True(t, ok)
			require.Greater(t, ttl, time.Minute)
			_, ok = caches.PersistedOperation.GetTTL(check.generatePersistedOperationCacheKey("web", nil, !named))
			require.False(t, ok)
		})
	}
}

type variableEditingModule struct {
	seen      []string
	editBytes bool
}

func (m *variableEditingModule) Module() ModuleInfo {
	return ModuleInfo{ID: "variable-editor", New: func() Module { return m }}
}

func (m *variableEditingModule) WrapSpanNameFormatter(next SpanNameFormatterFunc) SpanNameFormatterFunc {
	return func(r *http.Request) string {
		variables := getRequestContext(r.Context()).Operation().Variables()
		m.seen = append(m.seen, variables.String())
		if m.editBytes {
			variables.GetStringBytes("id")[0] = 'x'
		}
		variables.Set(nil, "id", astjson.MustParse("false"))
		variables.Del("text")
		return next(r)
	}
}

func TestPreparedOperationSpanFormatterEditsIDInPlace(t *testing.T) {
	cached, ordinary := newReplayServer(t, scalarSchema, true), newReplayServer(t, scalarSchema, false)
	var cachedModule, ordinaryModule variableEditingModule
	for server, module := range map[*replayServer]*variableEditingModule{cached: &cachedModule, ordinary: &ordinaryModule} {
		hook, ok := module.Module().New().(SpanNameFormatterProvider)
		require.True(t, ok)
		server.h.spanNameFormatter = hook.WrapSpanNameFormatter(DefaultSpanNameFormatter)
	}
	var inputs []string
	for i, id := range []string{"one", "one", "one", "two", "two", "one", "two"} {
		vars := fmt.Sprintf(`{"id":%q,"text":"original"}`, id)
		in := replayInput{subject: "user", body: operationBody(scalarQuery, vars)}
		if i == 2 {
			require.NotNil(t, preparedFor(t, cached.h, in))
			for _, k := range cached.h.operationProcessor.parseKits {
				k.parser = nil
			}
		}
		edit := i >= 2 && i < 5
		cachedModule.editBytes, ordinaryModule.editBytes = edit, edit
		got := cached.replay(t, in)
		require.Equal(t, ordinary.replay(t, in), got)
		require.Empty(t, got.err)
		inputs = append(inputs, vars)
		// Object edits don't rewrite the JSON. A string's backing bytes do.
		if edit {
			id = "x" + id[1:]
		}
		want := fmt.Sprintf(`{"id":%q,"text":"original"}`, id)
		var out struct {
			Variables     string
			VariablesHash uint64
		}
		require.NoError(t, json.Unmarshal([]byte(got.body), &out))
		require.Equal(t, want, out.Variables)
		require.Equal(t, xxhash.Sum64String(want), out.VariablesHash)
	}
	require.Equal(t, inputs, cachedModule.seen)
	require.Equal(t, inputs, ordinaryModule.seen)
}

func TestOperationKitReleasesUploadPaths(t *testing.T) {
	h := preparedHandler(t, replaySchema)
	p, err := NewOperationProcessor(OperationProcessorOptions{
		Executor: h.executor, Caches: h.operationProcessor.caches, ParseKitPoolSize: 1, IntrospectionEnabled: true,
	})
	require.NoError(t, err)
	const upload = `{"query":"mutation Add($file: Upload) { submit(file: $file) }","variables":{"file":null}}`
	for _, body := range []string{upload, smallProduct, upload} {
		o := NewOperationKit(p)
		require.NoError(t, o.UnmarshalOperationFromBody([]byte(body)))
		require.NoError(t, o.Parse())
		_, err = o.NormalizeOperation("", false)
		require.NoError(t, err)
		_, err = o.ValidateOperation()
		require.NoError(t, err)
		_, paths, err := o.NormalizeVariables()
		require.NoError(t, err)
		o.Free()
		p.caches.Wait()
		if body == upload {
			require.Len(t, paths, 1)
			require.Equal(t, "variables.file", paths[0].OriginalUploadPath)
		} else {
			require.Empty(t, paths)
		}
	}
	// A failed walk can leave partial mappings inside the normalizer.
	o := NewOperationKit(p)
	defer o.Free()
	require.NoError(t, o.UnmarshalOperationFromBody([]byte(upload)))
	require.NoError(t, o.Parse())
	_, err = o.NormalizeOperation("", false)
	require.NoError(t, err)
	normalizer := o.kit.variablesNormalizer
	o.kit.doc.Input.Variables = []byte("{")
	_, _, err = o.NormalizeVariables()
	require.Error(t, err)
	require.NotSame(t, normalizer, o.kit.variablesNormalizer)
}
