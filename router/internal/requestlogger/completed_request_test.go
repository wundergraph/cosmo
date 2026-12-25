package requestlogger

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestCompletedRequestFields(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core, logs := observer.New(zap.DebugLevel)
		var filtered [][]zap.Field
		handler := New(zap.New(core),
			WithDefaultOptions(),
			WithFields(zap.String("config_version", "test")),
			WithIgnoreQueryParamsList([]string{"secret"}),
			WithLogLevelHandler(func(*http.Request) zapcore.Level { return zap.WarnLevel }),
			WithFieldsHandler(func(_ *zap.Logger, _ []config.CustomAttribute, _ []ExpressionAttribute, caught any, r *http.Request, _ *http.Header, _ *expr.Context) []zap.Field {
				require.Nil(t, caught)
				return []zap.Field{zap.String("operation", r.Header.Get("Operation"))}
			}),
			WithFilter(func(r *http.Request, fields []zap.Field) bool {
				filtered = append(filtered, fields)
				return r.Header.Get("Operation") == "first"
			}),
		)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Method = http.MethodGet
			r.URL.Path = "/rewritten"
			r.URL.RawQuery = ""
			r.RemoteAddr = ""
			r.Header.Del("User-Agent")
			time.Sleep(3 * time.Millisecond)
			w.WriteHeader(http.StatusAccepted)
		}))

		var want [][]zap.Field
		for _, name := range []string{"first", "second"} {
			req := httptest.NewRequest(http.MethodPost, "/graphql?secret=hidden&keep=ok", nil)
			latency := 3 * time.Millisecond
			if name == "second" {
				// It waited until it could start.
				req = req.WithContext(otelhttp.ContextWithStartTime(req.Context(), time.Now().Add(-2*time.Millisecond)))
				latency = 5 * time.Millisecond
			}
			req.RemoteAddr = "127.0.0.1:8080"
			req.Header.Set("User-Agent", "test-client")
			req.Header.Set("Operation", name)
			want = append(want, []zap.Field{
				zap.String("method", "POST"),
				zap.String("path", "/graphql"),
				zap.String("query", "keep=ok"),
				zap.String("ip", "127.0.0.1:8080"),
				zap.String("user_agent", "test-client"),
				zap.String("config_version", "test"),
				zap.String("time", time.Now().UTC().Format(time.RFC3339)),
				zap.Duration("latency", latency),
				zap.Int("status", 202),
				zap.String("operation", name),
			})
			handler.ServeHTTP(httptest.NewRecorder(), req)
		}

		require.Equal(t, want, filtered)
		require.Equal(t, len(want[0]), cap(filtered[0]))
		require.Equal(t, 1, logs.Len())
		entry := logs.All()[0]
		require.Equal(t, zap.WarnLevel, entry.Level)
		require.Equal(t, "/graphql", entry.Message)
		require.Equal(t, append([]zap.Field{zap.String("log_type", "request")}, want[0]...), entry.Context)
	})
}

func TestFilterPanicPreservesCompletedRequestFields(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core, logs := observer.New(zap.DebugLevel)
		var observed []zap.Field
		handler := New(zap.New(core), WithFilter(func(_ *http.Request, fields []zap.Field) bool {
			observed = fields
			panic("filter failed")
		}))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
		}))

		req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		require.PanicsWithValue(t, "filter failed", func() {
			handler.ServeHTTP(httptest.NewRecorder(), req)
		})
		want := []zap.Field{
			zap.String("method", "POST"),
			zap.String("path", "/graphql"),
			zap.String("query", ""),
			zap.String("ip", req.RemoteAddr),
			zap.String("user_agent", ""),
			zap.Duration("latency", 0),
			zap.Int("status", 201),
		}
		require.Equal(t, want, observed)
		require.Equal(t, 1, logs.Len())
		entry := logs.All()[0]
		require.Equal(t, "[Recovery from panic]", entry.Message)
		recovery := append([]zap.Field{zap.String("log_type", "request")}, want...)
		recovery = append(recovery, zap.Int("status", 500), zap.Duration("latency", 0), zap.String("error", "filter failed"))
		require.Equal(t, recovery, entry.Context)
	})
}
