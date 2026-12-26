package trace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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
	// SharedAttributes returns the attributes that follow those of the request.
	SharedAttributes func(r *http.Request) (*SharedAttributes, []attribute.KeyValue)
}

// NewTransport creates a span for each request that CommonRequestFilter accepts. It ends when the response body is read or
// closed. The spans are the same as those of otelhttp.NewTransport. That one sets their attributes
// in several steps, which each can copy all of them, and also records metrics that we drop.
func NewTransport(base http.RoundTripper, config TransportConfig) http.RoundTripper {
	return newTransport(base, config)
}

func newTransport(base http.RoundTripper, config TransportConfig) *transport {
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
	ctx, span := t.start(r)

	// A transport must not change the request of its caller.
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
		span.setError(err)
		span.End()
		return res, err
	}
	span.setResponse(res)
	res.Body = &spanBody{ReadCloser: res.Body, span: span}
	return res, nil
}

// clientSpan is the span of one request. It copies the attributes each time it gets some,
// so setError or setResponse sets all of them at the end.
type clientSpan struct {
	otrace.Span
	attributes *[]attribute.KeyValue
	shared     *SharedAttributes
	common     []attribute.KeyValue
	// sharedAt is the number of attributes before the shared ones.
	sharedAt     int
	requestProto string
}

func (t *transport) start(r *http.Request) (context.Context, clientSpan) {
	pooled := attributesPool.Get().(*[]attribute.KeyValue)
	attributes := requestAttributes(r, *pooled)
	if t.config.Attributes != nil {
		attributes = t.config.Attributes(r, attributes)
	}
	var shared *SharedAttributes
	var common []attribute.KeyValue
	sharedAt := len(attributes)
	if t.config.SharedAttributes != nil {
		shared, common = t.config.SharedAttributes(r)
	}
	if r.ContentLength > 0 {
		attributes = append(attributes, oldsemconv.HTTPRequestContentLength(int(r.ContentLength)))
	}
	*pooled = attributes
	ctx, span := t.tracer.Start(r.Context(), t.config.SpanName(r), otrace.WithSpanKind(otrace.SpanKindClient))
	return ctx, clientSpan{Span: span, attributes: pooled, shared: shared, common: common, sharedAt: sharedAt, requestProto: r.Proto}
}

func (s clientSpan) setAttributes(attributes []attribute.KeyValue) {
	s.SetAttributes(attributes[:s.sharedAt]...)
	if s.shared != nil {
		s.shared.SetOn(s.Span, s.common)
	}
	s.SetAttributes(attributes[s.sharedAt:]...)
	clear(attributes)
	*s.attributes = attributes[:0]
	attributesPool.Put(s.attributes)
}

func (s clientSpan) setError(err error) {
	// This keeps the status Ok of a client that disconnected.
	s.SetStatus(codes.Error, err.Error())
	s.setAttributes(append(*s.attributes, semconv.ErrorType(err)))
}

func (s clientSpan) setResponse(res *http.Response) {
	s.setAttributes(responseAttributes(res, s.requestProto, *s.attributes))
	switch code := res.StatusCode; {
	case code < 100 || code >= 600:
		s.SetStatus(codes.Error, fmt.Sprintf("Invalid HTTP status code %d", code))
	case code >= 400:
		s.SetStatus(codes.Error, "")
	}
}

func setBodyError(span otrace.Span, err error) {
	span.SetAttributes(semconv.ErrorType(err))
	span.SetStatus(codes.Error, err.Error())
}

// AttemptObserver creates the spans of NewTransport for requests that do not pass a round tripper.
type AttemptObserver struct{ t *transport }

func NewAttemptObserver(config TransportConfig) AttemptObserver {
	return AttemptObserver{t: newTransport(nil, config)}
}

// StartAttempt returns the request to send, which has the propagation headers. The returned function
// ends the span. An error with a response is an error of its body.
func (o AttemptObserver) StartAttempt(r *http.Request) (*http.Request, func(res *http.Response, err error)) {
	if !CommonRequestFilter(r) {
		start := time.Now()
		return r, func(res *http.Response, err error) {
			finishRoundTrip(r.Context(), start, res, err)
		}
	}
	ctx, span := o.t.start(r)
	sent := r.WithContext(ctx)
	// Inject replaces values, so both requests can share those that stay.
	sent.Header = maps.Clone(r.Header)
	if sent.Header == nil {
		sent.Header = make(http.Header)
	}
	o.t.config.Propagators.Inject(ctx, propagation.HeaderCarrier(sent.Header))
	start := time.Now()
	return sent, func(res *http.Response, err error) {
		finishRoundTrip(ctx, start, res, err)
		if res == nil {
			span.setError(err)
		} else {
			span.setResponse(res)
			if err != nil {
				setBodyError(span, err)
			}
		}
		span.End()
	}
}

// roundTrip sends the request and adds its duration to the timing of the fetch.
func (t *transport) roundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	res, err := t.rt.RoundTrip(r)
	finishRoundTrip(r.Context(), start, res, err)
	return res, err
}

func finishRoundTrip(ctx context.Context, start time.Time, res *http.Response, err error) {
	if fetchTiming, ok := ctx.Value(rcontext.FetchTimingKey).(*atomic.Int64); ok {
		fetchTiming.Add(int64(time.Since(start)))
	}
	if res == nil && errors.Is(err, context.Canceled) {
		// A client that disconnects is no error of the server. Nothing can replace the status Ok.
		otrace.SpanFromContext(ctx).SetStatus(codes.Ok, "client disconnected")
	}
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
		setBodyError(b.span, err)
	}
	return n, err
}

func (b *spanBody) Close() error {
	b.span.End()
	return b.ReadCloser.Close()
}
