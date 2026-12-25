package trace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	oldsemconv "go.opentelemetry.io/otel/semconv/v1.21.0"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	otrace "go.opentelemetry.io/otel/trace"

	rcontext "github.com/wundergraph/cosmo/router/internal/context"
)

// TransportConfig configures the spans of NewTransport.
type TransportConfig struct {
	TracerProvider otrace.TracerProvider
	// Propagators defaults to the global one.
	Propagators propagation.TextMapPropagator
	// SpanName defaults to "HTTP " and the method.
	SpanName func(r *http.Request) string
	// Attributes appends to the attributes of the request.
	Attributes func(r *http.Request, attributes []attribute.KeyValue) []attribute.KeyValue
}

// NewTransport creates a span for each request that CommonRequestFilter accepts. It ends when the response body is read or
// closed. The spans are the same as those of otelhttp.NewTransport. That one sets their attributes
// in several steps, which each can copy all of them, and also records metrics that we drop.
func NewTransport(base http.RoundTripper, config TransportConfig) http.RoundTripper {
	if config.Propagators == nil {
		config.Propagators = otel.GetTextMapPropagator()
	}
	if config.SpanName == nil {
		config.SpanName = func(r *http.Request) string { return "HTTP " + r.Method }
	}
	return &transport{
		rt:     base,
		config: config,
		tracer: config.TracerProvider.Tracer(otelhttp.ScopeName, otrace.WithInstrumentationVersion(otelhttp.Version)),
	}
}

type transport struct {
	rt     http.RoundTripper
	config TransportConfig
	tracer otrace.Tracer
}

var attributesPool = sync.Pool{New: func() any { return new([]attribute.KeyValue) }}

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !CommonRequestFilter(r) {
		return t.roundTrip(r)
	}

	// The span copies the attributes each time it gets some, so set all of them at the end.
	pooled := attributesPool.Get().(*[]attribute.KeyValue)
	attributes := requestAttributes(r, *pooled)
	defer func() {
		clear(attributes)
		*pooled = attributes[:0]
		attributesPool.Put(pooled)
	}()
	if t.config.Attributes != nil {
		attributes = t.config.Attributes(r, attributes)
	}
	if r.ContentLength > 0 {
		attributes = append(attributes, oldsemconv.HTTPRequestContentLength(int(r.ContentLength)))
	}
	ctx, span := t.tracer.Start(r.Context(), t.config.SpanName(r), otrace.WithSpanKind(otrace.SpanKindClient))

	// A transport must not change the request of its caller.
	requestProto := r.Proto
	r = r.WithContext(ctx)
	u := *r.URL
	r.URL = &u
	r.Header = r.Header.Clone()
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	t.config.Propagators.Inject(ctx, propagation.HeaderCarrier(r.Header))

	res, err := t.roundTrip(r)
	if err == nil {
		if err = checkResponse(t.rt, res); err != nil {
			res = nil
		}
	}
	if err != nil {
		// This keeps the status Ok of a client that disconnected.
		span.SetStatus(codes.Error, err.Error())
		attributes = append(attributes, semconv.ErrorType(err))
		span.SetAttributes(attributes...)
		span.End()
		return res, err
	}

	attributes = responseAttributes(res, requestProto, attributes)
	span.SetAttributes(attributes...)
	switch code := res.StatusCode; {
	case code < 100 || code >= 600:
		span.SetStatus(codes.Error, fmt.Sprintf("Invalid HTTP status code %d", code))
	case code >= 400:
		span.SetStatus(codes.Error, "")
	}
	res.Body = &spanBody{ReadCloser: res.Body, span: span}
	return res, nil
}

// roundTrip sends the request and adds its duration to the timing of the fetch.
func (t *transport) roundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	res, err := t.rt.RoundTrip(r)
	if fetchTiming, ok := r.Context().Value(rcontext.FetchTimingKey).(*atomic.Int64); ok {
		fetchTiming.Add(int64(time.Since(start)))
	}
	if errors.Is(err, context.Canceled) {
		// A client that disconnects is no error of the server. Nothing can replace the status Ok.
		otrace.SpanFromContext(r.Context()).SetStatus(codes.Ok, "client disconnected")
	}
	return res, err
}

// checkResponse handles transports that break the contract of http.RoundTripper.
func checkResponse(rt http.RoundTripper, res *http.Response) error {
	if res == nil {
		return fmt.Errorf("http: RoundTripper implementation (%T) returned a nil *Response with a nil error", rt)
	}
	if res.Body == nil {
		if res.ContentLength > 0 {
			return fmt.Errorf("http: RoundTripper implementation (%T) returned a *Response with content length %d but a nil Body", rt, res.ContentLength)
		}
		res.Body = http.NoBody
	}
	return nil
}

func requestAttributes(r *http.Request, attributes []attribute.KeyValue) []attribute.KeyValue {
	u := *r.URL
	u.User = nil
	attributes = append(attributes,
		semconv.HTTPRequestMethodKey.String(r.Method),
		semconv.URLFull(u.String()),
		semconv.ServerAddress(u.Hostname()),
	)
	defaultPort := uint64(80)
	if u.Scheme == "https" {
		defaultPort = 443
	}
	if _, port, err := net.SplitHostPort(u.Host); err == nil {
		if n, err := strconv.ParseUint(port, 10, 16); err == nil && n > 0 && n != defaultPort {
			attributes = append(attributes, semconv.ServerPort(int(n)))
		}
	}
	return protocolAttributes(r.Proto, attributes)
}

func responseAttributes(res *http.Response, requestProto string, attributes []attribute.KeyValue) []attribute.KeyValue {
	if res.ContentLength > 0 {
		attributes = append(attributes, oldsemconv.HTTPResponseContentLength(int(res.ContentLength)))
	}
	if res.StatusCode > 0 {
		attributes = append(attributes, semconv.HTTPResponseStatusCode(res.StatusCode))
	}
	if res.StatusCode < 100 || res.StatusCode >= 400 {
		attributes = append(attributes, semconv.ErrorTypeKey.String(strconv.Itoa(res.StatusCode)))
	}
	if res.Proto != requestProto {
		// The connection can use another version than the request asked for.
		attributes = protocolAttributes(res.Proto, attributes)
	}
	return attributes
}

func protocolAttributes(proto string, attributes []attribute.KeyValue) []attribute.KeyValue {
	name, version, _ := strings.Cut(proto, "/")
	if name = strings.ToLower(name); name != "" && name != "http" {
		attributes = append(attributes, semconv.NetworkProtocolName(name))
	}
	if version != "" {
		attributes = append(attributes, semconv.NetworkProtocolVersion(version))
	}
	return attributes
}

// spanBody ends the span at the end of the response.
type spanBody struct {
	io.ReadCloser
	span otrace.Span
}

func (b *spanBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	switch err {
	case nil:
	case io.EOF:
		b.span.End()
	default:
		b.span.SetAttributes(semconv.ErrorType(err))
		b.span.SetStatus(codes.Error, err.Error())
	}
	return n, err
}

func (b *spanBody) Close() error {
	b.span.End()
	return b.ReadCloser.Close()
}
