package graphqlmetrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	graphqlmetricsv1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1/graphqlmetricsv1connect"
	"github.com/wundergraph/cosmo/router/internal/exporter"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// newObservedExporter returns an exporter that sends every item to a collector with the given
// handler, and the logs it writes when the router log level is info.
func newObservedExporter(t *testing.T, collector http.HandlerFunc) (*GraphQLMetricsExporter, *observer.ObservedLogs) {
	t.Helper()

	server := httptest.NewServer(collector)
	t.Cleanup(server.Close)

	logCore, logs := observer.New(zapcore.InfoLevel)
	e, err := NewGraphQLMetricsExporter(
		zap.New(logCore),
		graphqlmetricsv1connect.NewGraphQLMetricsServiceClient(server.Client(), server.URL),
		"secret",
		&exporter.ExporterSettings{
			BatchSize:     1,
			QueueSize:     10,
			Interval:      time.Hour,
			ExportTimeout: 5 * time.Second,
			RetryOptions: exporter.RetryOptions{
				Enabled:     true,
				MaxDuration: 10 * time.Millisecond,
				Interval:    time.Millisecond,
				MaxRetry:    2,
			},
		},
	)
	require.NoError(t, err)
	return e, logs
}

func acceptBatch(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/proto")
}

// logMessages returns the messages at info level or above.
func logMessages(logs *observer.ObservedLogs) []string {
	messages := make([]string, 0, logs.Len())
	for _, entry := range logs.Filter(isAboveDebug).All() {
		messages = append(messages, entry.Message)
	}
	return messages
}

func isAboveDebug(entry observer.LoggedEntry) bool {
	return entry.Level > zapcore.DebugLevel
}

func TestGraphQLMetricsExporterLogs(t *testing.T) {
	t.Parallel()

	t.Run("debug messages are logged with the prefix when the router log level is info", func(t *testing.T) {
		t.Parallel()
		e, logs := newObservedExporter(t, acceptBatch)

		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, false))
		require.NoError(t, e.Shutdown(context.Background()))

		debugLogs := logs.FilterMessage("graphql_metrics: Successfully exported batch").All()
		require.NotEmpty(t, debugLogs)
		require.Equal(t, zapcore.DebugLevel, debugLogs[0].Level)
		for _, entry := range logs.All() {
			require.Contains(t, entry.Message, "graphql_metrics: ")
		}
	})

	t.Run("only the first batch accepted by the collector is logged at info level", func(t *testing.T) {
		t.Parallel()
		e, logs := newObservedExporter(t, acceptBatch)

		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, false))
		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, false))
		require.NoError(t, e.Shutdown(context.Background()))

		require.Equal(t, []string{"graphql_metrics: First GraphQL metrics batch accepted by the collector"}, logMessages(logs))
	})

	t.Run("every failed attempt is logged with its error when the collector is unavailable", func(t *testing.T) {
		t.Parallel()
		e, logs := newObservedExporter(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, false))
		require.NoError(t, e.Shutdown(context.Background()))

		require.Equal(t, []string{
			"graphql_metrics: Failed to export batch, retrying after backoff",
			"graphql_metrics: Failed to export batch, retrying after backoff",
			"graphql_metrics: Failed to export batch after all retries",
		}, logMessages(logs))
		for _, entry := range logs.Filter(isAboveDebug).All() {
			require.Contains(t, entry.ContextMap()["error"], "503")
		}
	})

	t.Run("a retried batch that the collector accepts is logged as recovered", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		e, logs := newObservedExporter(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			acceptBatch(w, r)
		})

		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, false))
		require.NoError(t, e.Shutdown(context.Background()))

		require.Equal(t, []string{
			"graphql_metrics: Failed to export batch, retrying after backoff",
			"graphql_metrics: First GraphQL metrics batch accepted by the collector",
			"graphql_metrics: Export succeeded after retry",
		}, logMessages(logs))
	})

	t.Run("a graph token rejected by the collector is logged as a non-retryable error", func(t *testing.T) {
		t.Parallel()
		e, logs := newObservedExporter(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})

		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, false))
		require.NoError(t, e.Shutdown(context.Background()))

		require.Equal(t, []string{"graphql_metrics: Failed to export batch with non-retryable error"}, logMessages(logs))
		require.Contains(t, logs.Filter(isAboveDebug).All()[0].ContextMap()["error"], "unauthenticated")
	})

	t.Run("a failed synchronous export is logged as an error", func(t *testing.T) {
		t.Parallel()
		e, logs := newObservedExporter(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, true))
		require.NoError(t, e.Shutdown(context.Background()))

		require.Equal(t, []string{"graphql_metrics: Failed to export item synchronously, dropping it"}, logMessages(logs))
	})

	t.Run("a shutdown that times out logs how many batches are lost", func(t *testing.T) {
		t.Parallel()
		received := make(chan struct{})
		release := make(chan struct{})
		e, logs := newObservedExporter(t, func(_ http.ResponseWriter, _ *http.Request) {
			close(received)
			<-release
		})
		defer close(release)

		require.True(t, e.RecordUsage(&graphqlmetricsv1.SchemaUsageInfo{}, false))
		<-received

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, e.Shutdown(ctx), context.Canceled)

		shutdownLogs := logs.FilterMessage("graphql_metrics: Shutdown cancelled by context, unsent items are lost").All()
		require.Len(t, shutdownLogs, 1)
		require.Equal(t, int64(1), shutdownLogs[0].ContextMap()["inflight_batches"])
	})
}
