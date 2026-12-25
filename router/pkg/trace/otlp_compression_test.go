package trace

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
)

type receivedExport struct {
	Method, Path, ContentType, ContentEncoding, Authorization string
	Body                                                      []byte
}

// exportTo exports the same spans to a server that fails the first request and redirects the second
// one, and returns all requests.
func exportTo(t *testing.T) []receivedExport {
	t.Helper()
	var received []receivedExport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			received = append(received, receivedExport{Method: r.Method, Path: r.URL.Path})
			return
		}
		body, err := gzip.NewReader(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		b, err := io.ReadAll(body)
		assert.NoError(t, err)
		received = append(received, receivedExport{r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Content-Encoding"), r.Header.Get("Authorization"), b})
		switch len(received) {
		case 1:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			http.Redirect(w, r, "/redirected", http.StatusSeeOther)
		}
	}))
	defer server.Close()

	exporter, err := createExporter(zap.NewNop(), &ExporterConfig{
		Exporter: otelconfig.ExporterOTLPHTTP, Endpoint: server.URL, HTTPPath: "/custom/traces", Headers: map[string]string{"Authorization": "Bearer token"},
	})
	require.NoError(t, err)
	require.NoError(t, exporter.ExportSpans(t.Context(), exporterSpans().Snapshots()))
	require.NoError(t, exporter.Shutdown(t.Context()))
	return received
}

func TestCompressedExportsAreTheSameAsThoseOfTheClientOfOpenTelemetry(t *testing.T) {
	for _, name := range otlpHTTPClientVariables {
		t.Setenv(name, "")
	}
	got := exportTo(t)
	require.Len(t, otlpCompression(), 2)

	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "10000")
	require.Len(t, otlpCompression(), 1)
	want := exportTo(t)

	require.Len(t, want, 3)
	assert.Equal(t, want, got)
}

func TestACompressedRequestIsOnlyReusedAfterAllReadersAreDone(t *testing.T) {
	compress := func(s string) *gzipBuffer {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost", strings.NewReader(s))
		require.NoError(t, err)
		b, err := gzipBody(r)
		require.NoError(t, err)
		return b
	}
	for len(gzipBuffers) > 0 {
		<-gzipBuffers
	}
	first := compress("first")
	want := bytes.Clone(first.Bytes())
	body, unread := first.body(), first.body()
	first.release()
	require.NoError(t, unread.Close())
	require.NoError(t, unread.Close(), "a body can be closed twice")

	second := compress("second")
	require.NotSame(t, first, second, "a body can still be read")
	got, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, want, got)

	require.NoError(t, body.Close())
	n, err := body.Read(make([]byte, 1))
	require.Zero(t, n)
	require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
	require.Same(t, first, compress("third"))
}

func TestExportsAreRightWhenRequestsAreCancelledAndRepeated(t *testing.T) {
	want := exportTo(t)[0].Body
	var exports, compared atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := exports.Add(1); n%3 == 1 {
			// Answers before it has read the body.
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		body, err := gzip.NewReader(r.Body)
		if err != nil {
			return // The client has cancelled the request.
		}
		if got, err := io.ReadAll(body); err == nil {
			assert.Equal(t, want, got)
			compared.Add(1)
		}
	}))
	defer server.Close()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			exporter, err := createExporter(zap.NewNop(), &ExporterConfig{Exporter: otelconfig.ExporterOTLPHTTP, Endpoint: server.URL})
			if !assert.NoError(t, err) {
				return
			}
			for i := range 50 {
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(i)*50*time.Microsecond)
				_ = exporter.ExportSpans(ctx, exporterSpans().Snapshots())
				cancel()
			}
			assert.NoError(t, exporter.ExportSpans(t.Context(), exporterSpans().Snapshots()))
		})
	}
	wg.Wait()
	require.GreaterOrEqual(t, compared.Load(), int32(4), "the last export of each exporter arrives")
}
