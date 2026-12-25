package trace

import (
	gocontext "context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/wundergraph/cosmo/router/internal/context"
	semconv "go.opentelemetry.io/otel/semconv/v1.21.0"
	otrace "go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

type TransportOption func(svr *transport)

// NewTransport wraps the provided http.RoundTripper. Internally it uses otelhttp.NewTransport to instrument the request.
func NewTransport(base http.RoundTripper, otelHttpOptions []otelhttp.Option, options ...TransportOption) http.RoundTripper {
	transport := &transport{
		rt: base,
	}

	for _, opt := range options {
		opt(transport)
	}

	otelHttpOptions = append(otelHttpOptions, otelhttp.WithFilter(CommonRequestFilter))

	return otelhttp.NewTransport(
		transport, otelHttpOptions...,
	)
}

type transport struct {
	rt      http.RoundTripper
	handler func(r *http.Request)
}

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {

	if t.handler != nil {
		t.handler(r)
	}

	startTime := time.Now()

	// The transport below may change the request.
	requestLength := r.ContentLength

	res, err := t.rt.RoundTrip(r)

	if value := r.Context().Value(context.FetchTimingKey); value != nil {
		if fetchTiming, ok := value.(*atomic.Int64); ok {
			fetchTiming.Add(int64(time.Since(startTime)))
		}
	}

	// otelhttp v0.67.0 no longer emits http.request_content_length and http.response_content_length
	// on client spans. Set them here for backward compatibility with downstream systems, and in one
	// call, because each call can copy all attributes of the span.
	lengths := make([]attribute.KeyValue, 0, 2)
	if requestLength > 0 {
		lengths = append(lengths, semconv.HTTPRequestContentLength(int(requestLength)))
	}
	if res != nil && res.ContentLength > 0 {
		lengths = append(lengths, semconv.HTTPResponseContentLength(int(res.ContentLength)))
	}
	otrace.SpanFromContext(r.Context()).SetAttributes(lengths...)

	// In case of a roundtrip error the span status is set to error by the otelhttp.RoundTrip function.
	// Also, status code >= 500 is considered an error.
	// Client disconnections (context.Canceled) are not server-side errors. Pre-set the span
	// status to Ok so that otelhttp cannot override it with Error (per OTel spec, Ok is final).
	if err != nil && errors.Is(err, gocontext.Canceled) {
		span := otrace.SpanFromContext(r.Context())
		span.SetStatus(codes.Ok, "client disconnected")
	}

	return res, err
}

// WithPreHandler allows to set a pre handler function that is called before the request is sent.
func WithPreHandler(handler func(r *http.Request)) TransportOption {
	return func(svr *transport) {
		svr.handler = handler
	}
}
