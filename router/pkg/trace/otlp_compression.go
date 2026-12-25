package trace

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/klauspost/compress/gzip"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
)

// otlpHTTPClientVariables configure the HTTP client that the exporter of OpenTelemetry creates.
var otlpHTTPClientVariables = []string{
	"OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE",
	"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE",
	"OTEL_EXPORTER_OTLP_CLIENT_KEY", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY",
	"OTEL_EXPORTER_OTLP_TIMEOUT", "OTEL_EXPORTER_OTLP_TRACES_TIMEOUT",
}

// otlpCompression returns the options for requests with gzip. The exporter of OpenTelemetry
// compresses with the default level of the standard library, which costs more processor time
// than everything else in an export. Our client compresses faster, but does not know the
// variables above.
func otlpCompression() []otlptracehttp.Option {
	for _, name := range otlpHTTPClientVariables {
		if os.Getenv(name) != "" {
			return []otlptracehttp.Option{otlptracehttp.WithCompression(otlptracehttp.GzipCompression)}
		}
	}
	return []otlptracehttp.Option{
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		// The timeout is the default of the exporter.
		otlptracehttp.WithHTTPClient(&http.Client{Transport: gzipTransport{otlpTransport}, Timeout: 10 * time.Second}),
	}
}

// otlpTransport has the settings of the exporter of OpenTelemetry. It is not http.DefaultTransport,
// because an application can replace that one.
var otlpTransport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          100,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: time.Second,
}

var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return w
}}

// gzipTransport compresses the bodies of requests.
type gzipTransport struct {
	next http.RoundTripper
}

func (t gzipTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body == nil {
		// The client follows a redirect with a GET.
		return t.next.RoundTrip(r)
	}
	defer r.Body.Close()
	b, err := gzipBody(r.Body)
	if err != nil {
		return nil, err
	}

	compressed := r.Clone(r.Context())
	compressed.Header.Set("Content-Encoding", "gzip")
	compressed.ContentLength = int64(len(b))
	compressed.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(b)), nil
	}
	compressed.Body, _ = compressed.GetBody()
	return t.next.RoundTrip(compressed)
}

func gzipBody(body io.Reader) ([]byte, error) {
	var b bytes.Buffer
	w := gzipWriters.Get().(*gzip.Writer)
	defer func() {
		// The pool must not keep the export alive.
		w.Reset(io.Discard)
		gzipWriters.Put(w)
	}()
	w.Reset(&b)
	if _, err := io.Copy(w, body); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
