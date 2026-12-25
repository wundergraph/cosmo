package trace

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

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
