package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	cachedirective "github.com/pquerna/cachecontrol/cacheobject"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	rcontext "github.com/wundergraph/cosmo/router/internal/context"
	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/internal/requestlogger"
	"github.com/wundergraph/cosmo/router/pkg/config"
	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/trace/tracetest"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func setupTestContext(t *testing.T, tp *sdktrace.TracerProvider) (context.Context, *requestContext) {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	rc := buildRequestContext(requestContextOptions{r: req})
	rc.operation = &operationContext{}

	ctx := context.WithValue(req.Context(), rcontext.RequestContextKey, rc)

	tracer := tp.Tracer("test")
	ctx, _ = tracer.Start(ctx, "Engine - Fetch")
	ctx = context.WithValue(ctx, rcontext.EngineLoaderHooksContextKey, &engineLoaderHooksRequestContext{
		startTime: time.Now(),
	})

	return ctx, rc
}

func TestOnFinished_ClientDisconnect(t *testing.T) {
	t.Parallel()

	ds := resolve.DataSourceInfo{
		ID:   "subgraph-1",
		Name: "products",
	}

	t.Run("context.Canceled does not set span ERROR status", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

		store := &spyMetricStore{}
		hooks := NewEngineRequestHooks(store, nil, tp, nil, nil, nil, false, nil, false, nil)

		ctx, _ := setupTestContext(t, tp)

		hooks.OnFinished(ctx, ds, &resolve.ResponseInfo{
			Err: context.Canceled,
		})

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)

		// Span status should NOT be Error for client disconnects
		require.NotEqual(t, codes.Error, spans[0].Status().Code,
			"client disconnect should not set span status to Error")

		// The error should still be recorded as an event for observability
		require.Len(t, spans[0].Events(), 1, "context.Canceled should be recorded as a span event")

		// MeasureRequestError should NOT be called
		require.False(t, store.requestErrorCalled,
			"MeasureRequestError should not be called for client disconnects")
	})

	t.Run("real error sets span ERROR status", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

		store := &spyMetricStore{}
		hooks := NewEngineRequestHooks(store, nil, tp, nil, nil, nil, false, nil, false, nil)

		ctx, _ := setupTestContext(t, tp)

		hooks.OnFinished(ctx, ds, &resolve.ResponseInfo{
			Err: errors.New("connection refused"),
		})

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)

		// Span status should be Error for real errors
		require.Equal(t, codes.Error, spans[0].Status().Code,
			"real errors should set span status to Error")

		// MeasureRequestError should be called
		require.True(t, store.requestErrorCalled,
			"MeasureRequestError should be called for real errors")
	})

	t.Run("wrapped context.Canceled does not set span ERROR status", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

		store := &spyMetricStore{}
		hooks := NewEngineRequestHooks(store, nil, tp, nil, nil, nil, false, nil, false, nil)

		ctx, _ := setupTestContext(t, tp)

		// Simulate a wrapped context.Canceled error (as would happen through net/http)
		wrappedErr := fmt.Errorf("fetch failed: %w", context.Canceled)
		hooks.OnFinished(ctx, ds, &resolve.ResponseInfo{
			Err: wrappedErr,
		})

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)

		require.NotEqual(t, codes.Error, spans[0].Status().Code,
			"wrapped context.Canceled should not set span status to Error")
		require.False(t, store.requestErrorCalled,
			"MeasureRequestError should not be called for wrapped context.Canceled")
	})
}

func TestRecordFetchError(t *testing.T) {
	t.Parallel()

	t.Run("sets span status to error and records error event", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		tracer := tp.Tracer("test")

		ctx, span := tracer.Start(context.Background(), "test-span")

		store := &spyMetricStore{}
		hooks := &engineLoaderHooks{metricStore: store}

		rc := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodPost, "/graphql", nil),
		})
		rc.operation = &operationContext{}

		fetchErr := errors.New("connection refused")
		metricAddOpt := otelmetric.WithAttributeSet(attribute.NewSet())

		hooks.recordFetchError(ctx, span, fetchErr, rc, nil, metricAddOpt, nil)
		span.End()

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)

		require.Equal(t, codes.Error, spans[0].Status().Code)
		require.Equal(t, "connection refused", spans[0].Status().Description)

		// Should have an exception event
		require.Len(t, spans[0].Events(), 1)
		require.Equal(t, "exception", spans[0].Events()[0].Name)

		require.True(t, store.requestErrorCalled)
	})

	t.Run("calls MeasureRequestError", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		tracer := tp.Tracer("test")

		_, span := tracer.Start(context.Background(), "test-span")
		defer span.End()

		store := &spyMetricStore{}
		hooks := &engineLoaderHooks{metricStore: store}

		rc := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodPost, "/graphql", nil),
		})
		rc.operation = &operationContext{}

		metricAddOpt := otelmetric.WithAttributeSet(attribute.NewSet())
		hooks.recordFetchError(context.Background(), span, errors.New("fail"), rc, nil, metricAddOpt, nil)

		require.True(t, store.requestErrorCalled, "should call MeasureRequestError")
	})

	t.Run("extracts downstream error codes from subgraph errors", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		tracer := tp.Tracer("test")

		ctx, span := tracer.Start(context.Background(), "test-span")

		store := &spyMetricStore{}
		hooks := &engineLoaderHooks{metricStore: store}

		rc := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodPost, "/graphql", nil),
		})
		rc.operation = &operationContext{}

		// Build a SubgraphError with downstream errors containing extension codes
		subErr := resolve.NewSubgraphError(resolve.DataSourceInfo{Name: "products"}, "query.products", "upstream error", 500)

		parser := astjson.Parser{}
		ext, _ := parser.Parse(`{"code":"PRODUCT_NOT_FOUND"}`)
		subErr.AppendDownstreamError(&resolve.GraphQLError{
			Message:    "product not found",
			Extensions: ext,
		})

		ext2, _ := parser.Parse(`{"code":"INVALID_INPUT"}`)
		subErr.AppendDownstreamError(&resolve.GraphQLError{
			Message:    "invalid input",
			Extensions: ext2,
		})

		// Wrap as a multi-error (how the engine returns subgraph errors)
		fetchErr := errors.Join(subErr)

		metricAddOpt := otelmetric.WithAttributeSet(attribute.NewSet())
		hooks.recordFetchError(ctx, span, fetchErr, rc, nil, metricAddOpt, nil)
		span.End()

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)

		// Should have: 1 exception event + 2 downstream error events
		require.Len(t, spans[0].Events(), 3)
		require.Equal(t, "exception", spans[0].Events()[0].Name)
		require.Equal(t, "Downstream error 1", spans[0].Events()[1].Name)
		require.Equal(t, "Downstream error 2", spans[0].Events()[2].Name)

		// Verify downstream error attributes
		event1Attrs := spans[0].Events()[1].Attributes
		require.Contains(t, event1Attrs, rotel.WgSubgraphErrorExtendedCode.String("PRODUCT_NOT_FOUND"))
		require.Contains(t, event1Attrs, rotel.WgSubgraphErrorMessage.String("product not found"))

		event2Attrs := spans[0].Events()[2].Attributes
		require.Contains(t, event2Attrs, rotel.WgSubgraphErrorExtendedCode.String("INVALID_INPUT"))
		require.Contains(t, event2Attrs, rotel.WgSubgraphErrorMessage.String("invalid input"))
	})

	t.Run("handles errors without downstream codes", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		tracer := tp.Tracer("test")

		ctx, span := tracer.Start(context.Background(), "test-span")

		store := &spyMetricStore{}
		hooks := &engineLoaderHooks{metricStore: store}

		rc := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodPost, "/graphql", nil),
		})
		rc.operation = &operationContext{}

		// SubgraphError with a downstream error that has no extension code
		subErr := resolve.NewSubgraphError(resolve.DataSourceInfo{Name: "products"}, "query.products", "upstream error", 500)
		subErr.AppendDownstreamError(&resolve.GraphQLError{
			Message: "something went wrong",
			// No Extensions
		})

		fetchErr := errors.Join(subErr)
		metricAddOpt := otelmetric.WithAttributeSet(attribute.NewSet())
		hooks.recordFetchError(ctx, span, fetchErr, rc, nil, metricAddOpt, nil)
		span.End()

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)

		// Only the exception event, no downstream error events (no codes to report)
		require.Len(t, spans[0].Events(), 1)
		require.Equal(t, "exception", spans[0].Events()[0].Name)

		require.True(t, store.requestErrorCalled)
	})

	t.Run("deduplicates and sorts error codes", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		tracer := tp.Tracer("test")

		ctx, span := tracer.Start(context.Background(), "test-span")

		store := &spyMetricStore{}
		hooks := &engineLoaderHooks{metricStore: store}

		rc := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodPost, "/graphql", nil),
		})
		rc.operation = &operationContext{}
		rc.telemetry.metricSetAttrs = map[string]string{
			ContextFieldGraphQLErrorCodes: "graphql.error.codes",
		}

		parser := astjson.Parser{}

		// Two subgraph errors with duplicate and unsorted codes
		subErr1 := resolve.NewSubgraphError(resolve.DataSourceInfo{Name: "products"}, "query.products", "err1", 500)
		ext1, _ := parser.Parse(`{"code":"ZEBRA_ERROR"}`)
		subErr1.AppendDownstreamError(&resolve.GraphQLError{Message: "z", Extensions: ext1})
		ext2, _ := parser.Parse(`{"code":"ALPHA_ERROR"}`)
		subErr1.AppendDownstreamError(&resolve.GraphQLError{Message: "a", Extensions: ext2})

		subErr2 := resolve.NewSubgraphError(resolve.DataSourceInfo{Name: "users"}, "query.users", "err2", 500)
		ext3, _ := parser.Parse(`{"code":"ALPHA_ERROR"}`) // duplicate
		subErr2.AppendDownstreamError(&resolve.GraphQLError{Message: "a2", Extensions: ext3})

		fetchErr := errors.Join(subErr1, subErr2)
		metricAddOpt := otelmetric.WithAttributeSet(attribute.NewSet())
		hooks.recordFetchError(ctx, span, fetchErr, rc, nil, metricAddOpt, nil)
		span.End()

		// Find the error codes attribute captured by the spy metric store
		var foundCodes []string
		for _, attr := range store.requestErrorSliceAttr {
			if string(attr.Key) == "graphql.error.codes" {
				foundCodes = attr.Value.AsStringSlice()
			}
		}

		require.Equal(t, []string{"ALPHA_ERROR", "ZEBRA_ERROR"}, foundCodes,
			"error codes should be deduplicated and sorted")
	})

	t.Run("preserves pre-populated slice attrs alongside error codes", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		tracer := tp.Tracer("test")

		ctx, span := tracer.Start(context.Background(), "test-span")

		store := &spyMetricStore{}
		hooks := &engineLoaderHooks{metricStore: store}

		rc := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodPost, "/graphql", nil),
		})
		rc.operation = &operationContext{}
		rc.telemetry.metricSetAttrs = map[string]string{
			ContextFieldGraphQLErrorCodes: "graphql.error.codes",
		}

		parser := astjson.Parser{}
		subErr := resolve.NewSubgraphError(resolve.DataSourceInfo{Name: "products"}, "query.products", "err", 500)
		ext, _ := parser.Parse(`{"code":"SOME_CODE"}`)
		subErr.AppendDownstreamError(&resolve.GraphQLError{Message: "m", Extensions: ext})

		fetchErr := errors.Join(subErr)
		metricAddOpt := otelmetric.WithAttributeSet(attribute.NewSet())

		// Simulate the caller pattern: pass a pre-populated slice (like AcquireAttributes + append base attrs)
		prePopulated := []attribute.KeyValue{
			attribute.String("existing.attr", "value"),
		}

		resultSlice, _ := hooks.recordFetchError(ctx, span, fetchErr, rc, nil, metricAddOpt, prePopulated)
		span.End()

		// The returned slice should contain both the pre-existing attr and the error codes
		var hasExisting, hasErrorCodes bool
		for _, attr := range resultSlice {
			if string(attr.Key) == "existing.attr" {
				hasExisting = true
			}
			if string(attr.Key) == "graphql.error.codes" {
				hasErrorCodes = true
			}
		}
		require.True(t, hasExisting, "pre-populated attrs should be preserved")
		require.True(t, hasErrorCodes, "error codes should be appended")
	})

	t.Run("plain error without multi-error wrapper", func(t *testing.T) {
		t.Parallel()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		tracer := tp.Tracer("test")

		ctx, span := tracer.Start(context.Background(), "test-span")

		store := &spyMetricStore{}
		hooks := &engineLoaderHooks{metricStore: store}

		rc := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodPost, "/graphql", nil),
		})
		rc.operation = &operationContext{}

		// A plain error (not a multi-error, not a SubgraphError)
		fetchErr := errors.New("dial tcp: connection refused")
		metricAddOpt := otelmetric.WithAttributeSet(attribute.NewSet())
		hooks.recordFetchError(ctx, span, fetchErr, rc, nil, metricAddOpt, nil)
		span.End()

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)

		require.Equal(t, codes.Error, spans[0].Status().Code)
		// Only the exception event, no downstream error events
		require.Len(t, spans[0].Events(), 1)
		require.True(t, store.requestErrorCalled)
	})
}

// TestApplyResponseCacheLifetime pins how the life left on response cache entries reaches the
// Cache-Control merge.
func TestApplyResponseCacheLifetime(t *testing.T) {
	t.Parallel()

	type want struct {
		// raw is compared verbatim when set.
		raw     string
		maxAge  cachedirective.DeltaSeconds
		public  bool
		private bool
		noStore bool
		noCache bool
	}

	tests := []struct {
		name    string
		hit     bool          // served entirely from the cache
		partial bool          // sent without the entries the cache answered
		ttl     time.Duration // life left on the cached entries
		stored  time.Duration // life the response was stored with, zero when not stored
		origin  string        // Cache-Control the subgraph sent
		want    *want         // nil: no header must be set
	}{
		{
			name:   "a stored public miss reports the stored life to shared caches",
			stored: 30 * time.Second,
			origin: "public",
			want:   &want{raw: "s-maxage=30, public"},
		},
		{
			name:   "a stored miss caps a longer origin max-age",
			stored: 5 * time.Second,
			origin: "public, max-age=45",
			want:   &want{maxAge: 5, public: true},
		},
		{
			name:   "a stored miss does not add public",
			stored: 30 * time.Second,
			origin: "max-age=45",
			want:   &want{maxAge: 30},
		},
		{
			name:   "a stored miss without an origin header is not public",
			stored: 30 * time.Second,
			want:   &want{maxAge: 30},
		},
		{
			name:   "a stored miss keeps the origin's private",
			stored: 30 * time.Second,
			origin: "private",
			want:   &want{maxAge: 30, private: true},
		},
		{
			name:    "a partial hit that stored reports the shorter life",
			partial: true,
			ttl:     30 * time.Second,
			stored:  10 * time.Second,
			origin:  "public, max-age=10",
			want:    &want{maxAge: 10, public: true},
		},
		{
			name:   "a miss with an origin header leaves it alone",
			origin: "public, max-age=120",
			want:   &want{maxAge: 120, public: true},
		},
		{
			name: "a miss without an origin header sets nothing",
		},
		{
			name: "a full hit reports its life as Cache-Control",
			hit:  true,
			ttl:  30 * time.Second,
			want: &want{maxAge: 30, public: true},
		},
		{
			name: "a full hit with no life left is no-cache",
			hit:  true,
			want: &want{maxAge: -1, public: true, noCache: true},
		},
		{
			name:    "a partial hit caps a longer origin max-age",
			partial: true,
			ttl:     30 * time.Second,
			origin:  "public, max-age=120",
			want:    &want{maxAge: 30, public: true},
		},
		{
			name:    "a partial hit keeps a shorter origin max-age",
			partial: true,
			ttl:     30 * time.Second,
			origin:  "public, max-age=10",
			want:    &want{maxAge: 10, public: true},
		},
		{
			name:    "a partial hit keeps the origin's no-store",
			partial: true,
			ttl:     30 * time.Second,
			origin:  "no-store",
			want:    &want{maxAge: -1, noStore: true},
		},
		{
			name:    "a partial hit keeps the origin's private",
			partial: true,
			ttl:     30 * time.Second,
			origin:  "private, max-age=120",
			want:    &want{maxAge: 30, private: true},
		},
		{
			name:    "a partial hit without an origin header reports its life",
			partial: true,
			ttl:     30 * time.Second,
			want:    &want{maxAge: 30, public: true},
		},
		{
			name:    "a partial hit with no life left is no-cache",
			partial: true,
			origin:  "public, max-age=120",
			want:    &want{maxAge: -1, public: true, noCache: true},
		},
		{
			name:    "a partial hit with under a second left is no-cache",
			partial: true,
			ttl:     200 * time.Millisecond,
			origin:  "public, max-age=120",
			want:    &want{maxAge: -1, public: true, noCache: true},
		},
		{
			name:    "a partial hit leaves an unparsable origin header alone",
			partial: true,
			ttl:     30 * time.Second,
			origin:  "max-age=soon",
			want:    &want{raw: "max-age=soon"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			headers := make(http.Header)
			if tt.origin != "" {
				headers.Set(cacheControlKey, tt.origin)
			}

			applyResponseCacheLifetime(headers, &resolve.ResponseInfo{
				ResponseCacheHit: tt.hit,
				ResponseCacheTTL: tt.ttl,
				ResponseCache: resolve.ResponseCacheInfo{
					Status:        cacheStatusFor(tt.hit, tt.partial),
					StoreDecision: storeDecisionFor(tt.stored),
					StoredTTL:     tt.stored,
					// Public, client keeps the full shared life.
					ClientTTL: tt.ttl,
					Public:    tt.hit || tt.partial,
				},
			}, false)

			if tt.want == nil {
				require.Empty(t, headers.Values(cacheControlKey))
				return
			}
			require.Len(t, headers.Values(cacheControlKey), 1)
			if tt.want.raw != "" {
				require.Equal(t, tt.want.raw, headers.Get(cacheControlKey))
				return
			}
			got, err := cachedirective.ParseResponseCacheControl(headers.Get(cacheControlKey))
			require.NoError(t, err)
			require.Equal(t, tt.want.maxAge, got.MaxAge, "max-age")
			require.Equal(t, tt.want.public, got.Public, "public")
			require.Equal(t, tt.want.private, got.PrivatePresent, "private")
			require.Equal(t, tt.want.noStore, got.NoStore, "no-store")
			require.Equal(t, tt.want.noCache, got.NoCachePresent, "no-cache")
		})
	}
}

// TestStoredResponseCacheLifetime pins the client Cache-Control of a stored
// miss, and of a hit on what it stored: lifetimes the subgraph gave are capped
// at what was stored, net of Age, and none it did not give are added.
func TestStoredResponseCacheLifetime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		origin   string
		age      string
		stored   time.Duration
		wantMiss string
		// wantHit is a hit on the entry right after; empty: same as wantMiss.
		wantHit    string
		client     time.Duration // the hit's client life
		sharedOnly bool          // the entry gave no max-age
	}{
		{name: "s-maxage alone stays shared", origin: "s-maxage=300", stored: 300 * time.Second, wantMiss: "s-maxage=300", sharedOnly: true},
		{name: "Age comes off s-maxage", origin: "s-maxage=300", age: "240", stored: 60 * time.Second, wantMiss: "s-maxage=60", sharedOnly: true},
		{name: "max-age alone stays max-age", origin: "max-age=300", stored: 300 * time.Second, client: 300 * time.Second, wantMiss: "max-age=300"},
		{name: "Age comes off max-age", origin: "max-age=300", age: "240", stored: 60 * time.Second, client: 60 * time.Second, wantMiss: "max-age=60"},
		{name: "max-age is capped at s-maxage", origin: "max-age=300, s-maxage=120", stored: 120 * time.Second, client: 120 * time.Second, wantMiss: "max-age=120, s-maxage=120", wantHit: "max-age=120"},
		{name: "a shorter max-age is kept", origin: "max-age=30, s-maxage=120", age: "20", stored: 100 * time.Second, client: 10 * time.Second, wantMiss: "max-age=10, s-maxage=100"},
		{name: "a public fallback is shared only", origin: "public", stored: 30 * time.Second, wantMiss: "s-maxage=30, public", wantHit: "s-maxage=30, public", sharedOnly: true},
		{name: "a private fallback is a max-age", origin: "private", stored: 30 * time.Second, client: 30 * time.Second, wantMiss: "max-age=30, private", wantHit: "max-age=30, private"},
		{name: "a fallback without public is a max-age", origin: "must-revalidate", stored: 30 * time.Second, client: 30 * time.Second, wantMiss: "max-age=30, must-revalidate", wantHit: "max-age=30"},
		{name: "field-specific no-cache keeps the lifetime", origin: `public, max-age=60, no-cache="Set-Cookie"`, stored: 60 * time.Second, client: 60 * time.Second, wantMiss: `max-age=60, no-cache="Set-Cookie", public`, wantHit: "max-age=60, public"},
		{name: "must-revalidate is kept", origin: "max-age=60, must-revalidate", stored: 60 * time.Second, client: 60 * time.Second, wantMiss: "max-age=60, must-revalidate", wantHit: "max-age=60"},
		{name: "a stale max-age under a live s-maxage is no-cache", origin: "max-age=10, s-maxage=600", age: "30", stored: 570 * time.Second, wantMiss: "no-cache", wantHit: "no-cache"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			miss := http.Header{}
			miss.Set(cacheControlKey, tt.origin)
			if tt.age != "" {
				miss.Set("Age", tt.age)
			}
			applyResponseCacheLifetime(miss, &resolve.ResponseInfo{ResponseCache: resolve.ResponseCacheInfo{
				Status:        resolve.ResponseCacheStatusMiss,
				StoreDecision: caching.StoreDecisionStored,
				StoredTTL:     tt.stored,
			}}, false)
			require.Equal(t, tt.wantMiss, miss.Get(cacheControlKey), "miss")
			require.Empty(t, miss.Get("Age"), "Age is netted out")

			o, err := cachedirective.ParseResponseCacheControl(tt.origin)
			require.NoError(t, err)
			hit := http.Header{}
			applyResponseCacheLifetime(hit, &resolve.ResponseInfo{
				ResponseCacheHit:     true,
				ResponseCacheTTL:     tt.stored,
				ResponseCachePrivate: o.PrivatePresent,
				ResponseCache: resolve.ResponseCacheInfo{
					Status:     resolve.ResponseCacheStatusHit,
					ClientTTL:  tt.client,
					Public:     o.Public,
					SharedOnly: tt.sharedOnly,
				},
			}, false)
			wantHit := tt.wantHit
			if wantHit == "" {
				wantHit = tt.wantMiss
			}
			require.Equal(t, wantHit, hit.Get(cacheControlKey), "hit")
		})
	}
}

// TestOnFinished_ResponseCacheLifetime pins which response header rules get to
// see the TTL left on cached entries.
func TestOnFinished_ResponseCacheLifetime(t *testing.T) {
	t.Parallel()

	mostRestrictive := &config.ResponseHeaderRule{
		Operation: config.HeaderRuleOperationPropagate,
		Algorithm: config.ResponseHeaderRuleAlgorithmMostRestrictiveCacheControl,
	}
	named := &config.ResponseHeaderRule{
		Operation: config.HeaderRuleOperationPropagate,
		Named:     cacheControlKey,
		Algorithm: config.ResponseHeaderRuleAlgorithmFirstWrite,
	}

	tests := []struct {
		name  string
		rules *config.HeaderRules
		post  *PostResponseRules
		want  string // Cache-Control the client gets on a hit with 30s left
	}{
		{
			name:  "a most restrictive rule for all subgraphs reads the TTL",
			rules: &config.HeaderRules{All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{mostRestrictive}}},
			want:  "max-age=30, public",
		},
		{
			name: "a most restrictive rule for this subgraph reads the TTL",
			rules: &config.HeaderRules{Subgraphs: map[string]*config.GlobalHeaderRule{
				"employees": {Response: []*config.ResponseHeaderRule{mostRestrictive}},
			}},
			want: "max-age=30, public",
		},
		{
			name: "a most restrictive rule for another subgraph does not let a named rule see it",
			rules: &config.HeaderRules{
				All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{named}},
				Subgraphs: map[string]*config.GlobalHeaderRule{
					"products": {Response: []*config.ResponseHeaderRule{mostRestrictive}},
				},
			},
			want: "",
		},
		{
			name:  "a cache control policy reads the TTL",
			rules: &config.HeaderRules{},
			post:  CreateCacheControlPolicyHeaderRules(config.CacheControlPolicy{Enabled: true}),
			want:  "max-age=30, public",
		},
		{
			name:  "a named propagate rule alone does not see the TTL",
			rules: &config.HeaderRules{All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{named}}},
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			propagation, err := NewHeaderPropagation(t.Context(), zap.NewNop(), tt.rules, tt.post)
			require.NoError(t, err)

			tp := sdktrace.NewTracerProvider()
			hooks := NewEngineRequestHooks(&spyMetricStore{}, nil, tp, nil, nil, nil, false, propagation, false, nil)

			ctx, _ := setupTestContext(t, tp)
			client := &responseHeaderPropagation{header: make(http.Header), m: &sync.Mutex{}}
			ctx = context.WithValue(ctx, responseHeaderPropagationKey{}, client)

			hooks.OnFinished(ctx, resolve.DataSourceInfo{ID: "employees", Name: "employees"}, &resolve.ResponseInfo{
				StatusCode:       http.StatusOK,
				ResponseCacheHit: true,
				ResponseCacheTTL: 30 * time.Second,
				ResponseCache: resolve.ResponseCacheInfo{
					Status:    resolve.ResponseCacheStatusHit,
					ClientTTL: 30 * time.Second,
					Public:    true,
				},
			})

			require.Equal(t, tt.want, client.header.Get(cacheControlKey))
		})
	}
}

// storeDecisionFor is the store decision for a fetch stored with that lifetime.
func storeDecisionFor(stored time.Duration) caching.StoreDecision {
	if stored > 0 {
		return caching.StoreDecisionStored
	}
	return caching.StoreDecisionNone
}

// cacheStatusFor is the status the engine reports for a fetch.
func cacheStatusFor(hit, partial bool) resolve.ResponseCacheStatus {
	switch {
	case hit:
		return resolve.ResponseCacheStatusHit
	case partial:
		return resolve.ResponseCacheStatusPartialHit
	default:
		return resolve.ResponseCacheStatusMiss
	}
}

func TestFetchTypeNames(t *testing.T) {
	t.Parallel()

	require.Empty(t, fetchTypeNames(nil))
	require.Equal(t, "Employee", fetchTypeNames([]resolve.GraphCoordinate{
		{TypeName: "Employee", FieldName: "id"},
		{TypeName: "Employee", FieldName: "notes"},
	}))
	require.Equal(t, "Consultancy,Employee", fetchTypeNames([]resolve.GraphCoordinate{
		{TypeName: "Employee", FieldName: "id"},
		{TypeName: "Consultancy", FieldName: "lead"},
		{TypeName: "Employee", FieldName: "notes"},
	}))
}

func TestOnFinished_ResponseCacheStatus(t *testing.T) {
	t.Parallel()

	ds := resolve.DataSourceInfo{
		ID:   "subgraph-1",
		Name: "products",
	}

	// fetchSpanAttributes runs OnFinished once and hands back what the span carries.
	fetchSpanAttributes := func(t *testing.T, cacheEnabled bool, info *resolve.ResponseInfo) attribute.Set {
		t.Helper()

		exporter := tracetest.NewInMemoryExporter(t)
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

		hooks := NewEngineRequestHooks(&spyMetricStore{}, nil, tp, nil, nil, nil, false, nil, cacheEnabled, nil)

		ctx, _ := setupTestContext(t, tp)
		hooks.OnFinished(ctx, ds, info)

		spans := exporter.GetSpans().Snapshots()
		require.Len(t, spans, 1)
		return attribute.NewSet(spans[0].Attributes()...)
	}

	t.Run("a fetch answered from the cache is a hit", func(t *testing.T) {
		t.Parallel()

		attrs := fetchSpanAttributes(t, true, &resolve.ResponseInfo{
			StatusCode:       http.StatusOK,
			ResponseCacheHit: true,
			ResponseCacheTTL: time.Minute,
			ResponseCache: resolve.ResponseCacheInfo{
				Status: resolve.ResponseCacheStatusHit,
			},
		})
		status, ok := attrs.Value(rotel.WgResponseCacheStatus)
		require.True(t, ok)
		require.Equal(t, resolve.ResponseCacheStatusHit.String(), status.AsString())
	})

	t.Run("a hit with no life left is still a hit", func(t *testing.T) {
		t.Parallel()

		attrs := fetchSpanAttributes(t, true, &resolve.ResponseInfo{
			StatusCode:       http.StatusOK,
			ResponseCacheHit: true,
			ResponseCache: resolve.ResponseCacheInfo{
				Status: resolve.ResponseCacheStatusHit,
			},
		})
		status, ok := attrs.Value(rotel.WgResponseCacheStatus)
		require.True(t, ok)
		require.Equal(t, resolve.ResponseCacheStatusHit.String(), status.AsString())
	})

	t.Run("a fetch that went out with cached entries in it is a partial hit", func(t *testing.T) {
		t.Parallel()

		attrs := fetchSpanAttributes(t, true, &resolve.ResponseInfo{
			StatusCode:       http.StatusOK,
			ResponseCacheTTL: time.Minute,
			ResponseCache: resolve.ResponseCacheInfo{
				Status: resolve.ResponseCacheStatusPartialHit,
			},
		})
		status, ok := attrs.Value(rotel.WgResponseCacheStatus)
		require.True(t, ok)
		require.Equal(t, resolve.ResponseCacheStatusPartialHit.String(), status.AsString())
	})

	t.Run("a fetch the cache had nothing for is a miss", func(t *testing.T) {
		t.Parallel()

		attrs := fetchSpanAttributes(t, true, &resolve.ResponseInfo{
			StatusCode: http.StatusOK,
			ResponseCache: resolve.ResponseCacheInfo{
				Status:         resolve.ResponseCacheStatusMiss,
				StoreDecision:  caching.StoreDecisionNoStore,
				LookupDuration: 1500 * time.Microsecond,
			},
			RootFields: []resolve.GraphCoordinate{
				{TypeName: "Employee", FieldName: "id"},
				{TypeName: "Employee", FieldName: "currentMood"},
			},
		})
		status, ok := attrs.Value(rotel.WgResponseCacheStatus)
		require.True(t, ok)
		require.Equal(t, resolve.ResponseCacheStatusMiss.String(), status.AsString())

		decision, ok := attrs.Value(rotel.WgResponseCacheStoreDecision)
		require.True(t, ok)
		require.Equal(t, "no_store", decision.AsString())

		entityType, ok := attrs.Value(rotel.WgEntityType)
		require.True(t, ok)
		require.Equal(t, "Employee", entityType.AsString())

		lookup, ok := attrs.Value(rotel.WgResponseCacheLookupDurationMs)
		require.True(t, ok)
		require.InDelta(t, 1.5, lookup.AsFloat64(), 1e-9)
	})

	t.Run("a fetch the cache was never asked about is not cacheable", func(t *testing.T) {
		t.Parallel()

		attrs := fetchSpanAttributes(t, true, &resolve.ResponseInfo{
			StatusCode: http.StatusOK,
		})
		status, ok := attrs.Value(rotel.WgResponseCacheStatus)
		require.True(t, ok)
		require.Equal(t, resolve.ResponseCacheStatusNotCacheable.String(), status.AsString())

		_, ok = attrs.Value(rotel.WgResponseCacheStoreDecision)
		require.False(t, ok)
		_, ok = attrs.Value(rotel.WgResponseCacheLookupDurationMs)
		require.False(t, ok)
	})

	t.Run("nothing is attached when the cache is not enabled", func(t *testing.T) {
		t.Parallel()

		attrs := fetchSpanAttributes(t, false, &resolve.ResponseInfo{
			StatusCode: http.StatusOK,
		})
		_, ok := attrs.Value(rotel.WgResponseCacheStatus)
		require.False(t, ok, "without a cache every fetch would read as a miss")
	})

	t.Run("a partial hit with no life left is still a partial hit", func(t *testing.T) {
		t.Parallel()

		attrs := fetchSpanAttributes(t, true, &resolve.ResponseInfo{
			StatusCode:       http.StatusOK,
			ResponseCacheTTL: 0,
			ResponseCache: resolve.ResponseCacheInfo{
				Status: resolve.ResponseCacheStatusPartialHit,
			},
		})
		status, ok := attrs.Value(rotel.WgResponseCacheStatus)
		require.True(t, ok)
		require.Equal(t, resolve.ResponseCacheStatusPartialHit.String(), status.AsString())
	})

	t.Run("the access log of a hit carries the expression fields", func(t *testing.T) {
		t.Parallel()

		zCore, logs := observer.New(zapcore.InfoLevel)

		exprManager := expr.CreateNewExprManager()
		status, err := exprManager.CompileAnyExpression("subgraph.response.cache.status")
		require.NoError(t, err)
		decision, err := exprManager.CompileAnyExpression("subgraph.response.cache.storeDecision")
		require.NoError(t, err)

		accessLogger := requestlogger.NewSubgraphAccessLogger(zap.New(zCore), requestlogger.SubgraphOptions{
			FieldsHandler: SubgraphAccessLogsFieldHandler,
			ExprAttributes: []requestlogger.ExpressionAttribute{
				{Key: "cache_status", Expr: status},
				{Key: "store_decision", Expr: decision},
			},
		})

		tp := sdktrace.NewTracerProvider()
		hooks := NewEngineRequestHooks(&spyMetricStore{}, accessLogger, tp, nil, nil, nil, false, nil, true, nil)

		ctx, _ := setupTestContext(t, tp)
		// No request is sent for a hit.
		hooks.OnFinished(ctx, ds, &resolve.ResponseInfo{
			StatusCode:       http.StatusOK,
			ResponseCacheHit: true,
			ResponseCacheTTL: time.Minute,
			ResponseCache: resolve.ResponseCacheInfo{
				Status: resolve.ResponseCacheStatusHit,
			},
		})

		require.Equal(t, 1, logs.Len())
		fields := logs.All()[0].ContextMap()
		require.Equal(t, resolve.ResponseCacheStatusHit.String(), fields["cache_status"])
		require.Equal(t, "empty", fields["store_decision"], "nothing is decided for a hit")
		require.Equal(t, trace.SpanFromContext(ctx).SpanContext().TraceID().String(), fields["trace_id"])
		require.Contains(t, fields, "request_id")
	})
}

// onFinishedCacheControl runs fetches through OnFinished under a cache
// control policy and returns the client Cache-Control.
func onFinishedCacheControl(t *testing.T, policy config.CacheControlPolicy, publicMode publicMergeMode, fetches ...resolve.DataSourceInfo) func(...*resolve.ResponseInfo) string {
	return func(infos ...*resolve.ResponseInfo) string {
		propagation, err := NewHeaderPropagation(t.Context(), zap.NewNop(), &config.HeaderRules{}, CreateCacheControlPolicyHeaderRules(policy))
		require.NoError(t, err)
		propagation.missingNoStore = policy.MissingNoStore
		propagation.publicMode = publicMode

		tp := sdktrace.NewTracerProvider()
		hooks := NewEngineRequestHooks(&spyMetricStore{}, nil, tp, nil, nil, nil, false, propagation, false, nil)
		ctx, _ := setupTestContext(t, tp)
		client := &responseHeaderPropagation{header: make(http.Header), m: &sync.Mutex{}}
		ctx = context.WithValue(ctx, responseHeaderPropagationKey{}, client)
		for i, info := range infos {
			hooks.OnFinished(ctx, fetches[i], info)
		}
		return client.header.Get(cacheControlKey)
	}
}

func okResponse(cacheControl string) *resolve.ResponseInfo {
	headers := http.Header{}
	if cacheControl != "" {
		headers.Set(cacheControlKey, cacheControl)
	}
	return &resolve.ResponseInfo{StatusCode: http.StatusOK, ResponseHeaders: headers}
}

func TestOnFinished_MissingNoStore(t *testing.T) {
	t.Parallel()

	a := resolve.DataSourceInfo{ID: "a", Name: "a"}
	b := resolve.DataSourceInfo{ID: "b", Name: "b"}
	policy := config.CacheControlPolicy{Enabled: true, MissingNoStore: true}

	t.Run("a fetch without an HTTP response is skipped", func(t *testing.T) {
		t.Parallel()
		// gRPC and plugin fetches: status 0, no headers.
		got := onFinishedCacheControl(t, policy, publicRequiresAll, a, b)(okResponse("max-age=300, public"), &resolve.ResponseInfo{})
		require.Equal(t, "max-age=300, public", got)
	})

	t.Run("an HTTP fetch without headers is no-store", func(t *testing.T) {
		t.Parallel()
		got := onFinishedCacheControl(t, policy, publicRequiresAll, a, b)(okResponse("max-age=300, public"), okResponse(""))
		require.Equal(t, "no-store", got)
	})

	partialHit := func(cacheControl string) *resolve.ResponseInfo {
		info := okResponse(cacheControl)
		info.ResponseCacheTTL = 100 * time.Second
		info.ResponseCache = resolve.ResponseCacheInfo{Status: resolve.ResponseCacheStatusPartialHit, ClientTTL: 100 * time.Second, Public: true}
		return info
	}

	// The hit's lifetime must not hide that the origin sent nothing.
	for _, cacheControl := range []string{"", "foo"} {
		t.Run("a partial hit with a silent origin is no-store: "+cacheControl, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, "no-store", onFinishedCacheControl(t, policy, publicRequiresAll, b)(partialHit(cacheControl)))
		})
	}

	t.Run("a partial hit with an origin lifetime keeps it", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "max-age=60", onFinishedCacheControl(t, policy, publicRequiresAll, b)(partialHit("max-age=60")))
	})

	t.Run("a full hit has no origin to judge", func(t *testing.T) {
		t.Parallel()
		hit := &resolve.ResponseInfo{StatusCode: http.StatusOK, ResponseCacheTTL: 100 * time.Second,
			ResponseCache: resolve.ResponseCacheInfo{Status: resolve.ResponseCacheStatusHit, ClientTTL: 100 * time.Second, Public: true}}
		require.Equal(t, "max-age=100, public", onFinishedCacheControl(t, policy, publicRequiresAll, b)(hit))
	})
}

func TestOnFinished_MissingNoStoreSetRule(t *testing.T) {
	t.Parallel()

	b := resolve.DataSourceInfo{ID: "b", Name: "b"}
	run := func(t *testing.T, name, value string) string {
		rules := &config.HeaderRules{Subgraphs: map[string]*config.GlobalHeaderRule{"b": {Response: []*config.ResponseHeaderRule{
			{Operation: config.HeaderRuleOperationSet, Name: name, Value: value},
		}}}}
		propagation, err := NewHeaderPropagation(t.Context(), zap.NewNop(), rules,
			CreateCacheControlPolicyHeaderRules(config.CacheControlPolicy{Enabled: true}))
		require.NoError(t, err)
		propagation.missingNoStore = true

		tp := sdktrace.NewTracerProvider()
		hooks := NewEngineRequestHooks(&spyMetricStore{}, nil, tp, nil, nil, nil, false, propagation, false, nil)
		ctx, _ := setupTestContext(t, tp)
		client := &responseHeaderPropagation{header: make(http.Header), m: &sync.Mutex{}}
		ctx = context.WithValue(ctx, responseHeaderPropagationKey{}, client)
		hooks.OnFinished(ctx, b, okResponse(""))
		return client.header.Get(cacheControlKey)
	}

	t.Run("a set Cache-Control speaks for the subgraph", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "max-age=60, public", run(t, "cache-control", "max-age=60, public"))
	})

	t.Run("a set with only unknown directives is still silent", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "no-store", run(t, "Cache-Control", "foo"))
	})

	t.Run("a set of another header is still silent", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "no-store", run(t, "X-Other", "1"))
	})
}

func TestOnFinished_MissingNoStoreDefaults(t *testing.T) {
	t.Parallel()

	a := resolve.DataSourceInfo{ID: "a", Name: "a"}
	b := resolve.DataSourceInfo{ID: "b", Name: "b"}
	run := func(t *testing.T, rules *config.HeaderRules, policy config.CacheControlPolicy) string {
		propagation, err := NewHeaderPropagation(t.Context(), zap.NewNop(), rules, CreateCacheControlPolicyHeaderRules(policy))
		require.NoError(t, err)
		propagation.missingNoStore = true

		tp := sdktrace.NewTracerProvider()
		hooks := NewEngineRequestHooks(&spyMetricStore{}, nil, tp, nil, nil, nil, false, propagation, false, nil)
		ctx, _ := setupTestContext(t, tp)
		client := &responseHeaderPropagation{header: make(http.Header), m: &sync.Mutex{}}
		ctx = context.WithValue(ctx, responseHeaderPropagationKey{}, client)
		hooks.OnFinished(ctx, a, okResponse("max-age=300, public"))
		hooks.OnFinished(ctx, b, okResponse(""))
		return client.header.Get(cacheControlKey)
	}

	t.Run("a matching rule's default is never applied", func(t *testing.T) {
		t.Parallel()
		rules := &config.HeaderRules{All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{{
			Operation: config.HeaderRuleOperationPropagate,
			Matching:  "^Cache-Control$",
			Algorithm: config.ResponseHeaderRuleAlgorithmMostRestrictiveCacheControl,
			Default:   "max-age=60",
		}}}}
		require.Equal(t, "no-store", run(t, rules, config.CacheControlPolicy{}))
	})

	t.Run("a default without caching directives does not stand in", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "no-store", run(t, &config.HeaderRules{}, config.CacheControlPolicy{Enabled: true, Value: "foo"}))
	})

	t.Run("a default with caching directives stands in", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "max-age=60", run(t, &config.HeaderRules{}, config.CacheControlPolicy{Enabled: true, Value: "max-age=60"}))
	})
}

func TestOnFinished_AnyPublicPerFetch(t *testing.T) {
	t.Parallel()

	a := resolve.DataSourceInfo{ID: "a", Name: "a"}
	b := resolve.DataSourceInfo{ID: "b", Name: "b"}
	policy := config.CacheControlPolicy{
		Enabled:   true,
		Value:     "max-age=600, public",
		Subgraphs: []config.SubgraphCacheControlRule{{Name: "b", Value: "max-age=60"}},
	}

	t.Run("a subgraph value without public withholds it from its own fetch", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "max-age=60", onFinishedCacheControl(t, policy, publicRequiresAny, b)(okResponse("")))
	})

	t.Run("another public fetch still grants it", func(t *testing.T) {
		t.Parallel()
		got := onFinishedCacheControl(t, policy, publicRequiresAny, a, b)(okResponse("max-age=300, public"), okResponse(""))
		require.Equal(t, "max-age=60, public", got)
	})

	t.Run("without any public every fetch must grant it", func(t *testing.T) {
		t.Parallel()
		got := onFinishedCacheControl(t, policy, publicRequiresAll, a, b)(okResponse("max-age=300, public"), okResponse(""))
		require.Equal(t, "max-age=60", got)
	})
}

func TestPartResponseInfo(t *testing.T) {
	t.Parallel()
	info := &resolve.ResponseInfo{ResponseCache: resolve.ResponseCacheInfo{
		StoreDecision: caching.StoreDecisionStored,
		StoredTTL:     20 * time.Second,
		Parts: []resolve.ResponseCachePart{
			{StoreDecision: caching.StoreDecisionStored, StoredTTL: time.Minute},
			{StoreDecision: caching.StoreDecisionNoStore},
		},
	}}

	first := partResponseInfo(info, 0)
	require.Equal(t, caching.StoreDecisionStored, first.ResponseCache.StoreDecision)
	require.Equal(t, time.Minute, first.ResponseCache.StoredTTL, "a part is capped at what it alone was stored for")

	second := partResponseInfo(info, 1)
	require.Equal(t, caching.StoreDecisionNoStore, second.ResponseCache.StoreDecision)
	require.Zero(t, second.ResponseCache.StoredTTL)

	require.Equal(t, 20*time.Second, info.ResponseCache.StoredTTL, "the fetch's own info is unchanged")
	require.Same(t, info, partResponseInfo(info, 2), "beyond the parts, the fetch's own")
}

func TestApplyResponseCacheLifetimeAnyPublic(t *testing.T) {
	t.Parallel()
	info := &resolve.ResponseInfo{
		ResponseCacheHit: true,
		ResponseCacheTTL: time.Minute,
		ResponseCache: resolve.ResponseCacheInfo{
			Status:    resolve.ResponseCacheStatusHit,
			ClientTTL: time.Minute,
			AnyPublic: true,
		},
	}
	anyPublic := http.Header{}
	applyResponseCacheLifetime(anyPublic, info, true)
	require.Contains(t, anyPublic.Get(cacheControlKey), "public", "with any-public, a hit of an entry where some response was public is public")

	everyPublic := http.Header{}
	applyResponseCacheLifetime(everyPublic, info, false)
	require.NotContains(t, everyPublic.Get(cacheControlKey), "public", "otherwise every response must have been")
}
