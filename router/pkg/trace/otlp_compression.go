package trace

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/gzip"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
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
	if !compressesItself() {
		return []otlptracehttp.Option{otlptracehttp.WithCompression(otlptracehttp.GzipCompression)}
	}
	return []otlptracehttp.Option{
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		// The timeout is the default of the exporter.
		otlptracehttp.WithHTTPClient(&http.Client{Transport: gzipTransport{otlpTransport}, Timeout: 10 * time.Second}),
	}
}

func compressesItself() bool {
	return !slices.ContainsFunc(otlpHTTPClientVariables, func(name string) bool { return os.Getenv(name) != "" })
}

func newOTLPHTTPClient(options ...otlptracehttp.Option) otlptrace.Client {
	client := otlptracehttp.NewClient(append(otlpCompression(), options...)...)
	if compressesItself() {
		return encodedClient{client}
	}
	return client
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

// maxReusedExport limits the memory that is kept for the next export.
const maxReusedExport = 1 << 20

// encodedExport is the key of the context for spans that are already encoded.
type encodedExport struct{}

// encodedClient passes encoded spans to gzipTransport through the context. The client of OpenTelemetry
// would copy them into a new request first.
type encodedClient struct {
	otlptrace.Client
}

func (c encodedClient) UploadTraces(ctx context.Context, spans []*tracepb.ResourceSpans) error {
	if len(spans) == 1 && spans[0].Resource == nil && len(spans[0].ScopeSpans) == 0 {
		// The client has a limit for large requests.
		if b := spans[0].ProtoReflect().GetUnknown(); len(b) > 0 && len(b) <= maxReusedExport {
			ctx = context.WithValue(ctx, encodedExport{}, []byte(b))
			spans = []*tracepb.ResourceSpans{{}}
		}
	}
	return c.Client.UploadTraces(ctx, spans)
}

// The last writer and buffer are kept. The garbage collector would remove them from a sync.Pool
// between exports, and the writer has 1 MB.
var (
	gzipWriters = make(chan *gzip.Writer, 1)
	gzipBuffers = make(chan *gzipBuffer, 1)
)

// gzipBuffer has a compressed request. It is reused when nothing can read it any more.
type gzipBuffer struct {
	bytes.Buffer
	users atomic.Int32
}

func (b *gzipBuffer) release() {
	if b.users.Add(-1) > 0 || b.Cap() > maxReusedExport {
		return
	}
	b.Reset()
	select {
	case gzipBuffers <- b:
	default:
	}
}

func (b *gzipBuffer) body() io.ReadCloser {
	b.users.Add(1)
	return &gzipRequestBody{buffer: b, unread: b.Bytes()}
}

// gzipRequestBody can be read and closed at the same time, because a transport can end a request while
// it still sends the body.
type gzipRequestBody struct {
	mu     sync.Mutex
	buffer *gzipBuffer
	unread []byte
}

func (r *gzipRequestBody) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buffer == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	if len(r.unread) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.unread)
	r.unread = r.unread[n:]
	return n, nil
}

func (r *gzipRequestBody) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buffer != nil {
		r.buffer.release()
		r.buffer, r.unread = nil, nil
	}
	return nil
}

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
	b, err := gzipBody(r)
	if err != nil {
		return nil, err
	}
	defer b.release()

	compressed := r.Clone(r.Context())
	compressed.Header.Set("Content-Encoding", "gzip")
	compressed.ContentLength = int64(b.Len())
	compressed.GetBody = func() (io.ReadCloser, error) {
		return b.body(), nil
	}
	compressed.Body = b.body()
	// The response refers to the request, but the buffer can have another export by then.
	defer func() { compressed.GetBody = nil }()
	return t.next.RoundTrip(compressed)
}

// gzipBody returns the compressed body, which the caller has to release.
func gzipBody(r *http.Request) (*gzipBuffer, error) {
	var b *gzipBuffer
	select {
	case b = <-gzipBuffers:
	default:
		b = &gzipBuffer{}
	}
	b.users.Store(1)
	var w *gzip.Writer
	select {
	case w = <-gzipWriters:
	default:
		w, _ = gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	}
	defer func() {
		// The writer must not keep the export alive.
		w.Reset(io.Discard)
		select {
		case gzipWriters <- w:
		default:
		}
	}()
	w.Reset(b)
	var err error
	if encoded, ok := r.Context().Value(encodedExport{}).([]byte); ok {
		// ResourceSpans is the first field of the request.
		var length [16]byte
		_, _ = w.Write(protowire.AppendVarint(protowire.AppendTag(length[:0], 1, protowire.BytesType), uint64(len(encoded))))
		_, err = w.Write(encoded)
	} else {
		_, err = io.Copy(w, r.Body)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		b.release()
		return nil, err
	}
	return b, nil
}
