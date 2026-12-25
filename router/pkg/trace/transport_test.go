package trace

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/trace/tracetest"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.17.0"
	"go.opentelemetry.io/otel/trace"
)

func TestTransport(t *testing.T) {

	t.Run("create a span for every request", func(t *testing.T) {
		content := []byte("Hello, world!")

		exporter := tracetest.NewInMemoryExporter(t)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := w.Write(content); err != nil {
				t.Fatal(err)
			}
		}))
		defer ts.Close()

		tsURL := ts.URL + "/test"
		r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tsURL, nil)
		if err != nil {
			t.Fatal(err)
		}

		tp := sdktrace.NewTracerProvider(
			sdktrace.WithSyncer(exporter),
			sdktrace.WithSpanProcessor(&semconvProcessor{}),
		)

		tr := NewTransport(http.DefaultTransport, TransportConfig{
			TracerProvider: tp,
			Attributes: func(_ *http.Request, attributes []attribute.KeyValue) []attribute.KeyValue {
				return append(attributes, otel.WgComponentName.String("test"))
			},
		})

		c := http.Client{Transport: tr}
		res, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}

		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(body, content) {
			t.Fatalf("unexpected content: got %s, expected %s", body, content)
		}

		sn := exporter.GetSpans().Snapshots()
		assert.Len(t, sn, 1)
		assert.Equal(t, "HTTP GET", sn[0].Name())
		assert.Equal(t, trace.SpanKindClient, sn[0].SpanKind())
		assert.Equal(t, sdktrace.Status{Code: codes.Unset}, sn[0].Status())

		sa := attribute.NewSet(sn[0].Attributes()...)

		// Verify semconvProcessor remapped common attributes to old-style names
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPMethodKey.String("GET"))
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPFlavorKey.String("1.1"))
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPURL(tsURL))
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPStatusCode(200))
		assert.Contains(t, sn[0].Attributes(), otel.WgComponentName.String("test"))

		// Verify semconvProcessor remapped client-specific attributes
		assert.True(t, sa.HasValue(semconv.NetPeerNameKey), "server.address should be remapped to net.peer.name")
		assert.True(t, sa.HasValue(semconv.NetPeerPortKey), "server.port should be remapped to net.peer.port")

		// Verify that there are no new-semconv keys with no old equivalent
		for _, key := range []attribute.Key{"url.path", "client.address", "network.local.address", "network.local.port"} {
			assert.False(t, sa.HasValue(key), "dropped key %q should not be present", key)
		}
	})

	t.Run("set span status to error", func(t *testing.T) {
		content := []byte("Hello, world!")

		exporter := tracetest.NewInMemoryExporter(t)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			if _, err := w.Write(content); err != nil {
				t.Fatal(err)
			}
		}))
		defer ts.Close()

		tsURL := ts.URL + "/test"
		r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tsURL, nil)
		if err != nil {
			t.Fatal(err)
		}

		tp := sdktrace.NewTracerProvider(
			sdktrace.WithSyncer(exporter),
			sdktrace.WithSpanProcessor(&semconvProcessor{}),
		)

		tr := NewTransport(http.DefaultTransport, TransportConfig{
			TracerProvider: tp,
			Attributes: func(_ *http.Request, attributes []attribute.KeyValue) []attribute.KeyValue {
				return append(attributes, otel.WgComponentName.String("test"))
			},
		})

		c := http.Client{Transport: tr}
		res, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}

		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(body, content) {
			t.Fatalf("unexpected content: got %s, expected %s", body, content)
		}

		sn := exporter.GetSpans().Snapshots()
		assert.Len(t, sn, 1)
		assert.Equal(t, "HTTP GET", sn[0].Name())
		assert.Equal(t, trace.SpanKindClient, sn[0].SpanKind())
		assert.Equal(t, sdktrace.Status{Code: codes.Error}, sn[0].Status())

		sa := attribute.NewSet(sn[0].Attributes()...)

		// Verify semconvProcessor remapped common attributes to old-style names
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPMethodKey.String("GET"))
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPFlavorKey.String("1.1"))
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPURL(tsURL))
		assert.Contains(t, sn[0].Attributes(), semconv.HTTPStatusCode(http.StatusInternalServerError))
		assert.Contains(t, sn[0].Attributes(), otel.WgComponentName.String("test"))

		// Verify error.type is present for 5xx responses
		assert.True(t, sa.HasValue("error.type"))

		// Verify semconvProcessor remapped client-specific attributes
		assert.True(t, sa.HasValue(semconv.NetPeerNameKey), "server.address should be remapped to net.peer.name")
		assert.True(t, sa.HasValue(semconv.NetPeerPortKey), "server.port should be remapped to net.peer.port")

		// Verify that there are no new-semconv keys with no old equivalent
		for _, key := range []attribute.Key{"url.path", "client.address", "network.local.address", "network.local.port"} {
			assert.False(t, sa.HasValue(key), "dropped key %q should not be present", key)
		}
	})

	t.Run("context canceled does not set span status to error", func(t *testing.T) {
		exporter := tracetest.NewInMemoryExporter(t)

		// Slow server that takes longer than the client will wait
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(2 * time.Second)
			w.WriteHeader(http.StatusOK)
		}))
		defer ts.Close()

		// Use WithCancel to simulate a client disconnect (produces context.Canceled)
		ctx, cancel := context.WithCancel(context.Background())

		r, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/test", nil)
		require.NoError(t, err)

		tr := NewTransport(http.DefaultTransport, TransportConfig{
			TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter)),
			Attributes: func(_ *http.Request, attributes []attribute.KeyValue) []attribute.KeyValue {
				return append(attributes, otel.WgComponentName.String("test"))
			},
		})

		// Cancel the context after a short delay to simulate client disconnect
		time.AfterFunc(50*time.Millisecond, cancel)

		c := http.Client{Transport: tr}
		_, err = c.Do(r)
		require.Error(t, err)

		sn := exporter.GetSpans().Snapshots()
		require.Len(t, sn, 1)

		span := sn[0]

		require.Equal(t, "HTTP GET", span.Name())

		// The span should NOT be marked as Error for client disconnections.
		require.NotEqual(t, codes.Error, span.Status().Code,
			"context.Canceled should not produce an Error span status")
		require.Equal(t, codes.Ok, span.Status().Code,
			"context.Canceled should produce an Ok span status")
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// brokenBody fails after the first read.
type brokenBody struct{ reads int }

func (b *brokenBody) Close() error { return nil }
func (b *brokenBody) Read(p []byte) (int, error) {
	if b.reads++; b.reads > 1 {
		return 0, io.ErrUnexpectedEOF
	}
	return copy(p, "a"), nil
}

func TestTransportCreatesTheSameSpansAsOtelhttp(t *testing.T) {
	t.Parallel()

	respond := func(status int, proto string) roundTripperFunc {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Proto: proto, ContentLength: -1, Body: io.NopCloser(strings.NewReader("body"))}, nil
		}
	}
	fail := func(err error) roundTripperFunc {
		return func(*http.Request) (*http.Response, error) { return nil, err }
	}
	const url = "http://subgraph.example.com:4001/graphql"

	for name, tc := range map[string]struct {
		url  string
		base roundTripperFunc
	}{
		"success":                      {url, respond(200, "HTTP/1.1")},
		"default port":                 {"http://subgraph.example.com:80/graphql", respond(200, "HTTP/1.1")},
		"default port of HTTPS":        {"https://subgraph.example.com:443/graphql", respond(200, "HTTP/1.1")},
		"port 80 with HTTPS":           {"https://subgraph.example.com:80/graphql", respond(200, "HTTP/1.1")},
		"default port with a zero":     {"http://subgraph.example.com:080/graphql", respond(200, "HTTP/1.1")},
		"IPv6 address":                 {"http://[::1]:4001/graphql", respond(200, "HTTP/1.1")},
		"IPv6 address without port":    {"http://[::1]/graphql", respond(200, "HTTP/1.1")},
		"password in the URL":          {"http://user:secret@subgraph.example.com/graphql?a=b", respond(200, "HTTP/1.1")},
		"HTTP/2":                       {url, respond(200, "HTTP/2.0")},
		"redirect":                     {url, respond(302, "HTTP/1.1")},
		"client error":                 {url, respond(404, "HTTP/1.1")},
		"server error":                 {url, respond(503, "HTTP/1.1")},
		"invalid status":               {url, respond(42, "HTTP/1.1")},
		"status above the valid range": {url, respond(700, "HTTP/1.1")},
		"connection error":             {url, fail(&net.OpError{Op: "dial", Err: errors.New("refused")})},
		"wrapped error":                {url, fail(fmt.Errorf("wrapped: %w", io.ErrUnexpectedEOF))},
		"no response":                  {url, fail(nil)},
		"no body": {url, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 204, Proto: "HTTP/1.1"}, nil
		}},
		"missing body": {url, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ContentLength: 5}, nil
		}},
		"broken body": {url, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ContentLength: -1, Body: &brokenBody{}}, nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			type result struct {
				Name, Scope, Version string
				Kind                 trace.SpanKind
				Status               sdktrace.Status
				Attributes           map[attribute.Key]any
				Err, ReadErr         string
				ParentSent           bool
				Body                 string
			}
			run := func(transport func(base http.RoundTripper, provider trace.TracerProvider) http.RoundTripper) result {
				exporter := tracetest.NewInMemoryExporter(t)
				provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(&semconvProcessor{}), sdktrace.WithSyncer(exporter))
				r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tc.url, strings.NewReader("{}"))
				require.NoError(t, err)

				var out result
				var sentParent string
				res, err := transport(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					sentParent = r.Header.Get("traceparent")
					return tc.base(r)
				}), provider).RoundTrip(r)
				assert.Equal(t, http.Header{}, r.Header)
				if err != nil {
					out.Err = err.Error()
					assert.Nil(t, res)
				} else {
					body, readErr := io.ReadAll(res.Body)
					out.Body = string(body)
					if readErr != nil {
						out.ReadErr = readErr.Error()
					}
					require.NoError(t, res.Body.Close())
				}
				spans := exporter.GetSpans()
				require.Len(t, spans, 1)
				span := spans[0]
				out.Name, out.Kind, out.Status = span.Name, span.SpanKind, span.Status
				out.Scope, out.Version = span.InstrumentationScope.Name, span.InstrumentationScope.Version
				out.ParentSent = strings.Contains(sentParent, span.SpanContext.SpanID().String())
				out.Attributes = map[attribute.Key]any{}
				for _, a := range span.Attributes {
					out.Attributes[a.Key] = a.Value.AsInterface()
				}
				return out
			}

			want := run(func(base http.RoundTripper, provider trace.TracerProvider) http.RoundTripper {
				return otelhttp.NewTransport(base,
					otelhttp.WithTracerProvider(&FilteringTracerProvider{TracerProvider: provider}), otelhttp.WithPropagators(propagation.TraceContext{}))
			})
			// The router adds the lengths itself.
			want.Attributes["http.request_content_length"] = int64(2)
			assert.True(t, want.ParentSent)
			got := run(func(base http.RoundTripper, provider trace.TracerProvider) http.RoundTripper {
				return NewTransport(base, TransportConfig{TracerProvider: provider, Propagators: propagation.TraceContext{}})
			})
			assert.Equal(t, want, got)

			if name == "no response" || name == "missing body" || name == "no body" {
				return // Only a round tripper can break its contract.
			}
			got = run(func(base http.RoundTripper, provider trace.TracerProvider) http.RoundTripper {
				observer := NewAttemptObserver(TransportConfig{TracerProvider: provider, Propagators: propagation.TraceContext{}})
				return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					sent, finish := observer.StartAttempt(r)
					res, err := base.RoundTrip(sent) //nolint:bodyclose // The body is replaced by one in memory.
					if err != nil {
						finish(nil, err)
						return nil, err
					}
					body, err := io.ReadAll(res.Body)
					finish(res, err)
					res.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), errorReader{err}))
					return res, nil
				})
			})
			assert.Equal(t, want, got)
		})
	}
}

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, cmp.Or(r.err, io.EOF) }
