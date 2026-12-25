package core

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	rcontext "github.com/wundergraph/cosmo/router/internal/context"
	"github.com/wundergraph/cosmo/router/internal/retrytransport"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

// loggedMetrics writes down the measurements of subgraph requests.
type loggedMetrics struct {
	metric.Store
	mu  sync.Mutex
	log []string
}

func (m *loggedMetrics) add(name string, value int64, attributes attribute.Set) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.log = append(m.log, fmt.Sprintf("%s %d %s", name, value, attributes.Encoded(attribute.DefaultEncoder())))
}

func (m *loggedMetrics) MeasureInFlight(_ context.Context, _ []attribute.KeyValue, o otelmetric.AddOption) func() {
	set := otelmetric.NewAddConfig([]otelmetric.AddOption{o}).Attributes()
	m.add("in flight", 1, set)
	return func() { m.add("in flight", -1, set) }
}

func (m *loggedMetrics) MeasureRequestSize(_ context.Context, size int64, _ []attribute.KeyValue, o otelmetric.AddOption) {
	m.add("request size", size, otelmetric.NewAddConfig([]otelmetric.AddOption{o}).Attributes())
}

func (m *loggedMetrics) MeasureResponseSize(_ context.Context, size int64, _ []attribute.KeyValue, o otelmetric.AddOption) {
	m.add("response size", size, otelmetric.NewAddConfig([]otelmetric.AddOption{o}).Attributes())
}

type observedSpan struct {
	Name       string
	Kind       oteltrace.SpanKind
	Status     sdktrace.Status
	Attributes []string
}

type observedRequest struct {
	Path        string
	Traceparent bool // is the one of the span of the same position
	Test        []string
}

type observedFetch struct {
	Data, Err    string
	Status       int
	CallerTrace  []string
	RequestTrace []string
	Timed        bool
	Spans        []observedSpan
	Requests     []observedRequest
	Metrics      []string
}

func TestDirectRequestsHaveTheSameTelemetryAsTheRoundTripperChain(t *testing.T) {
	compressed := func(cut int) string {
		var b strings.Builder
		w := gzip.NewWriter(&b)
		_, _ = io.WriteString(w, `{"data":{"a":1}}`)
		_ = w.Close()
		return b.String()[:b.Len()-cut]
	}
	respond := func(status int, body string, headers ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			for i := 0; i < len(headers); i += 2 {
				w.Header().Set(headers[i], headers[i+1])
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		method  string
		timeout time.Duration
		cancel  bool
		// A mutation has no retries. The chain also retries after the timeout of the fetch,
		// although that can't work, and the direct client does not.
		mutation bool
		closed   bool
		spans    int
	}{
		{name: "successful response", handler: respond(200, `{"data":{"a":1}}`), spans: 1},
		{name: "request with GET", method: http.MethodGet, handler: respond(200, `{"data":{"a":1}}`), spans: 1},
		{name: "empty response", handler: respond(200, ""), spans: 1},
		{name: "client error", handler: respond(404, "no"), spans: 1},
		{name: "server error with retries", handler: respond(503, "busy"), spans: 3},
		{name: "compressed response", handler: respond(200, compressed(0), "Content-Encoding", "gzip"), spans: 1},
		{name: "complete response that can not be decompressed", handler: respond(200, compressed(9), "Content-Encoding", "gzip"), spans: 1},
		{name: "truncated response", handler: respond(200, "short", "Content-Length", "100"), spans: 1},
		{name: "truncated compressed response", handler: respond(200, compressed(9), "Content-Encoding", "gzip", "Content-Length", "100"), spans: 1},
		{name: "disconnect before the response", handler: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, spans: 1},
		{name: "redirect", handler: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"a":1}}`)
		}, spans: 2},
		{name: "timeout", mutation: true, timeout: 100 * time.Millisecond, handler: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, spans: 1},
		{name: "canceled request", cancel: true, handler: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, spans: 1},
		{name: "refused connection", closed: true, spans: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []*http.Request
			var mu sync.Mutex
			arrived := make(chan struct{}, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				mu.Lock()
				requests = append(requests, r)
				mu.Unlock()
				arrived <- struct{}{}
				tc.handler(w, r)
			}))
			defer server.Close()
			if tc.closed {
				server.Close()
			}

			run := func(chain bool) observedFetch {
				requests = nil
				s, opts := directTestServer(t)
				exporter := tracetest.NewInMemoryExporter()
				provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
				metrics := &loggedMetrics{Store: metric.NewNoopMetrics()}
				opts.TracerProvider, opts.TracePropagators, opts.MetricStore = provider, propagation.TraceContext{}, metrics
				retries, err := ProcessRetryOptions(retrytransport.RetryOptions{Enabled: true, MaxRetryCount: 2, Interval: time.Millisecond, MaxDuration: time.Millisecond})
				require.NoError(t, err)
				opts.RetryOptions = *retries
				opts.SubgraphTransportOptions.RequestTimeout = 5 * time.Second
				if tc.timeout > 0 {
					opts.SubgraphTransportOptions.RequestTimeout = tc.timeout
				}
				opts.directTransports = s.directSubgraphTransports(opts, false)
				require.True(t, opts.directNeedsObserver)
				require.False(t, opts.directNeedsMiddleware)
				opts.directNeedsMiddleware = chain
				rt := NewTransport(opts).RoundTripper(s.baseTransport)
				_, direct := rt.(httpclient.DirectHTTP1Doer)
				require.Equal(t, !chain, direct)
				client := &http.Client{Transport: rt, Timeout: opts.SubgraphTransportOptions.RequestTimeout}

				u, err := url.Parse(server.URL + "/")
				require.NoError(t, err)
				rc := newTestRequestContext(t)
				rc.logger = zap.NewNop()
				rc.operation = &operationContext{name: "Test", opType: OperationTypeQuery}
				if tc.mutation {
					rc.operation.opType = OperationTypeMutation
				}
				rc.subgraphResolver = NewSubgraphResolver([]Subgraph{{Id: "0", Name: "products", Url: u, UrlString: u.String()}})
				rc.telemetry.traceEnabled, rc.telemetry.metricsEnabled = true, true
				rc.telemetry.traceAttrs = []attribute.KeyValue{attribute.String("trace", "a")}
				rc.telemetry.metricAttrs = []attribute.KeyValue{attribute.String("metric", "a")}
				ctx, cancel := context.WithCancel(withRequestContext(t.Context(), rc))
				defer cancel()
				var timing atomic.Int64
				ctx = context.WithValue(ctx, rcontext.FetchTimingKey, &timing)
				ctx, response := httpclient.InjectResponseContext(ctx)
				for len(arrived) > 0 {
					<-arrived
				}
				if tc.cancel {
					go func() {
						<-arrived
						cancel()
					}()
				}
				headers := http.Header{"X-Test": {"a"}, "Traceparent": {"of the client"}}
				method := tc.method
				if method == "" {
					method = http.MethodPost
				}
				input := fmt.Appendf(nil, `{"url":%q,"method":%q}`, u, method)
				if method == http.MethodPost {
					input = fmt.Appendf(nil, `{"url":%q,"method":"POST","body":{"query":"{a}"}}`, u)
				}
				data, err := httpclient.Do(client, ctx, headers, input)

				got := observedFetch{
					Data: string(data), Status: response.StatusCode, CallerTrace: headers["Traceparent"],
					RequestTrace: response.Request.Header["Traceparent"], Timed: timing.Load() > 0, Metrics: metrics.log,
				}
				if err != nil {
					got.Err = err.Error()
				}
				spans := exporter.GetSpans()
				require.NoError(t, provider.Shutdown(t.Context()))
				for _, span := range spans {
					observed := observedSpan{Name: span.Name, Kind: span.SpanKind, Status: span.Status}
					for _, kv := range span.Attributes {
						observed.Attributes = append(observed.Attributes, string(kv.Key)+"="+kv.Value.Emit())
					}
					slices.Sort(observed.Attributes)
					got.Spans = append(got.Spans, observed)
				}
				mu.Lock()
				defer mu.Unlock()
				for i, r := range requests {
					sc := spans[i].SpanContext
					got.Requests = append(got.Requests, observedRequest{
						Path: r.URL.Path, Test: r.Header["X-Test"],
						Traceparent: r.Header.Get("Traceparent") == fmt.Sprintf("00-%s-%s-01", sc.TraceID(), sc.SpanID()),
					})
				}
				return got
			}
			// Ports of connections differ between the runs.
			normalize := func(f observedFetch) observedFetch {
				ports := func(s string) string {
					if before, after, ok := strings.Cut(s, "read tcp "); ok {
						_, after, _ = strings.Cut(after, ": ")
						return before + "read: " + after
					}
					return s
				}
				// The direct client names the request also in an error of the body.
				f.Err = strings.TrimPrefix(ports(f.Err), fmt.Sprintf("Post %q: ", server.URL+"/"))
				f.Err = strings.TrimSuffix(f.Err, " (Client.Timeout exceeded while awaiting headers)")
				for i := range f.Spans {
					f.Spans[i].Status.Description = ports(f.Spans[i].Status.Description)
				}
				return f
			}
			want, got := normalize(run(true)), normalize(run(false))
			require.Len(t, want.Spans, tc.spans)
			require.True(t, want.Timed)
			require.NotEmpty(t, want.Metrics)
			for _, r := range want.Requests {
				require.True(t, r.Traceparent)
			}
			assert.Equal(t, want, got)
		})
	}
}
