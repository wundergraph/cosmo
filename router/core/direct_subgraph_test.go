package core

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	breaker "github.com/cep21/circuit/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/internal/circuit"
	"github.com/wundergraph/cosmo/router/internal/docker"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/trace"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/encoding/protojson"
)

func directTestServer(t *testing.T) (*graphServer, *TransportOptions) {
	t.Helper()
	opts := DefaultSubgraphTransportOptions()
	opts.DialTimeout = 30 * time.Second
	opts.MaxIdleConns = 0
	opts.MaxConnsPerHost = 0
	base := newHTTPTransport(opts.TransportRequestOptions, nil, nil, "", nil)
	t.Cleanup(base.CloseIdleConnections)
	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
	s := &graphServer{
		Config: &Config{
			engineExecutionConfiguration: config.EngineExecutionConfiguration{EnableDirectHTTP1Subgraphs: true},
			traceConfig:                  trace.DefaultConfig("test"),
			metricConfig:                 metric.DefaultConfig("test"),
		},
		baseTransport:      base,
		subgraphTransports: make(map[string]*http.Transport),
	}
	return s, &TransportOptions{
		SubgraphTransportOptions: opts,
		MetricStore:              metric.NewNoopMetrics(),
		TracerProvider:           tp,
		Logger:                   zap.NewNop(),
	}
}

func TestDirectHTTP1FromYAML(t *testing.T) {
	const yaml = `version: "1"
engine:
  enable_direct_http1_subgraphs: true
localhost_fallback_inside_docker: false
traffic_shaping:
  all:
    retry: { enabled: false }
    max_conns_per_host: 0
    max_idle_conns: 0
telemetry:
  tracing: { enabled: false }
  metrics:
    otlp: { enabled: false }
    prometheus: { enabled: false }
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	loaded, err := config.LoadConfig([]string{path})
	require.NoError(t, err)

	addresses := make(chan string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addresses <- r.RemoteAddr
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, `{"data":{"id":1}}`)
		assert.NoError(t, err)
	}))
	defer upstream.Close()

	var execution nodev1.RouterConfig
	require.NoError(t, protojson.Unmarshal(fmt.Appendf(nil, `{
	  "subgraphs": [{"id":"0","name":"products","routingUrl":%[1]q}],
	  "engineConfig": {
	    "graphqlSchema": "type Query { id: Int! }",
	    "stringStorage": {"products": "type Query { id: Int! }"},
	    "datasourceConfigurations": [{
	      "id":"0", "kind":"GRAPHQL", "rootNodes":[{"typeName":"Query","fieldNames":["id"]}],
	      "customGraphql": {
	        "fetch":{"url":{"staticVariableContent":%[1]q},"method":"POST"},
	        "subscription":{}, "federation":{}, "upstreamSchema":{"key":"products"}
	      }
	    }]
	  }
	}`, upstream.URL), &execution))
	execution.FeatureFlagConfigs = &nodev1.FeatureFlagRouterExecutionConfigs{
		ConfigByFeatureFlagName: map[string]*nodev1.FeatureFlagRouterExecutionConfig{
			"preview": {EngineConfig: execution.EngineConfig, Subgraphs: execution.Subgraphs},
		},
	}
	options := optionsFromResources(zap.NewNop(), &loaded.Config, nil)
	options = append(options, WithStaticExecutionConfig(&execution), WithListenerAddr("127.0.0.1:0"), WithDisableUsageTracking())
	r, err := NewRouter(t.Context(), options...)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	t.Cleanup(func() { require.NoError(t, r.Shutdown(context.Background())) })

	s := r.httpServer.state.Load().graphServer
	pool := s.graphMuxList[""].directTransports[s.baseTransport]
	require.NotNil(t, pool)
	preview := s.graphMuxList["preview"].directTransports[s.baseTransport]
	require.NotNil(t, preview)
	require.NotSame(t, pool, preview)
	fetch := func(flag string) string {
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ id }"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(featureFlagHeader, flag)
		w := httptest.NewRecorder()
		r.httpServer.httpServer.Handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, `{"data":{"id":1}}`, w.Body.String())
		require.Len(t, addresses, 1)
		return <-addresses
	}
	first := fetch("")
	other := fetch("preview")
	require.NotEqual(t, first, other)
	require.Equal(t, first, fetch(""))
	pool.CloseIdleConnections()
	require.NotEqual(t, first, fetch(""))
	require.Equal(t, other, fetch("preview"))
}

func TestDirectHTTP1DockerFallback(t *testing.T) {
	s, opts := directTestServer(t)
	for _, tc := range []struct {
		enabled, inside bool
		want            string
	}{
		{false, false, ""},
		{false, true, ""},
		{true, false, ""},
		{true, true, "localhost_fallback_inside_docker"},
	} {
		opts.LocalhostFallbackInsideDocker = tc.enabled
		require.Equal(t, tc.want, s.directHTTP1Blocker(opts, false, tc.inside))
	}
	core, logs := observer.New(zap.InfoLevel)
	opts.Logger = zap.New(core)
	opts.LocalhostFallbackInsideDocker = true
	pools := s.directSubgraphTransports(opts, false)
	if docker.Inside() {
		require.Nil(t, pools)
		requireDirectFallbackLog(t, logs, "*", "localhost_fallback_inside_docker")
	} else {
		require.NotNil(t, pools[s.baseTransport])
		require.Zero(t, logs.Len())
	}
}

func requireDirectFallbackLog(t *testing.T, logs *observer.ObservedLogs, name, setting string) {
	t.Helper()
	require.Equal(t, 1, logs.Len())
	entry := logs.All()[0]
	require.Equal(t, zap.InfoLevel, entry.Level)
	require.Equal(t, "Using standard HTTP transport for subgraph requests", entry.Message)
	want := map[string]any{"setting": setting}
	if name != "*" {
		want["subgraph"] = name
	}
	require.Equal(t, want, entry.ContextMap())
}

func TestDirectHTTP1Selection(t *testing.T) {
	manager, err := circuit.NewManager(circuit.CircuitBreakerConfig{})
	require.NoError(t, err)
	manager.AddCircuitBreaker("products", &breaker.Circuit{})
	for _, tc := range []struct {
		name, scope, setting string
		change               func(*graphServer, *TransportOptions)
	}{
		{"disabled", "*", "", func(s *graphServer, _ *TransportOptions) {
			s.engineExecutionConfiguration.EnableDirectHTTP1Subgraphs = false
		}},
		{"OTLP metrics", "*", "telemetry.metrics.otlp.enabled", func(s *graphServer, o *TransportOptions) {
			o.MetricStore = &spyMetricStore{}
			s.metricConfig.OpenTelemetry.Enabled = true
			s.metricConfig.Prometheus.Enabled = true
		}},
		{"Prometheus metrics", "*", "telemetry.metrics.prometheus.enabled", func(s *graphServer, o *TransportOptions) {
			o.MetricStore = &spyMetricStore{}
			s.metricConfig.Prometheus.Enabled = true
		}},
		{"custom metrics", "*", "custom metric store", func(_ *graphServer, o *TransportOptions) { o.MetricStore = &spyMetricStore{} }},
		{"tracing", "*", "telemetry.tracing.enabled", func(s *graphServer, _ *TransportOptions) { s.traceConfig.Enabled = true }},
		{"propagator", "*", "telemetry.tracing.propagation", func(_ *graphServer, o *TransportOptions) { o.TracePropagators = propagation.TraceContext{} }},
		{"OTLP connection statistics", "*", "telemetry.metrics.otlp.connection_stats", func(s *graphServer, o *TransportOptions) {
			o.EnableTraceClient = true
			s.metricConfig.OpenTelemetry.ConnectionStats = true
		}},
		{"Prometheus connection statistics", "*", "telemetry.metrics.prometheus.connection_stats", func(s *graphServer, o *TransportOptions) {
			o.EnableTraceClient = true
			s.metricConfig.Prometheus.ConnectionStats = true
		}},
		{"OTLP network metrics", "*", "telemetry.metrics.otlp.network.enabled", func(s *graphServer, o *TransportOptions) {
			o.EnableTraceClient = true
			s.metricConfig.OpenTelemetry.NetworkStats = true
		}},
		{"Prometheus network metrics", "*", "telemetry.metrics.prometheus.network.enabled", func(s *graphServer, o *TransportOptions) {
			o.EnableTraceClient = true
			s.metricConfig.Prometheus.NetworkStats = true
		}},
		{"trace expression", "*", "subgraph trace expressions", func(_ *graphServer, o *TransportOptions) { o.EnableTraceClient = true }},
		{"retries", "*", "traffic_shaping.all.retry.enabled", func(_ *graphServer, o *TransportOptions) { o.RetryOptions.Enabled = true }},
		{"circuit breaker", "*", "traffic_shaping.all.circuit_breaker.enabled", func(s *graphServer, o *TransportOptions) {
			o.CircuitBreaker = manager
			s.subgraphCircuitBreakerOptions = &SubgraphCircuitBreakerOptions{CircuitBreaker: circuit.CircuitBreakerConfig{Enabled: true}}
		}},
		{"subgraph circuit breaker", "*", "traffic_shaping.subgraphs.products.circuit_breaker.enabled", func(s *graphServer, o *TransportOptions) {
			o.CircuitBreaker = manager
			s.subgraphCircuitBreakerOptions = &SubgraphCircuitBreakerOptions{
				SubgraphMap: map[string]circuit.CircuitBreakerConfig{"absent": {Enabled: true}, "products": {Enabled: true}},
			}
		}},
		{"pre handler", "*", "module origin handlers", func(_ *graphServer, o *TransportOptions) { o.PreHandlers = []TransportPreHandler{nil} }},
		{"post handler", "*", "module origin handlers", func(_ *graphServer, o *TransportOptions) { o.PostHandlers = []TransportPostHandler{nil} }},
		{"proxy", "", "proxy", func(s *graphServer, _ *TransportOptions) { s.baseTransport.Proxy = http.ProxyFromEnvironment }},
		{"TLS", "", "tls.client.all", func(s *graphServer, _ *TransportOptions) { s.baseTransport.TLSClientConfig = &tls.Config{} }},
		{"dial timeout", "", "traffic_shaping.all.dial_timeout", func(_ *graphServer, o *TransportOptions) { o.SubgraphTransportOptions.DialTimeout = time.Second }},
		{"probe interval", "", "traffic_shaping.all.keep_alive_probe_interval", func(_ *graphServer, o *TransportOptions) {
			o.SubgraphTransportOptions.KeepAliveProbeInterval = time.Minute
		}},
		{"TLS handshake timeout for redirects", "", "traffic_shaping.all.tls_handshake_timeout", func(s *graphServer, _ *TransportOptions) { s.baseTransport.TLSHandshakeTimeout = time.Second }},
		{"shared connection limit", "", "traffic_shaping.all.max_conns_per_host", func(s *graphServer, _ *TransportOptions) { s.baseTransport.MaxConnsPerHost = 1 }},
		{"global idle limit", "", "traffic_shaping.all.max_idle_conns", func(s *graphServer, _ *TransportOptions) { s.baseTransport.MaxIdleConns = 1 }},
		{"unlimited idle timeout", "", "traffic_shaping.all.keep_alive_idle_timeout", func(s *graphServer, _ *TransportOptions) { s.baseTransport.IdleConnTimeout = 0 }},
		{"keep-alives disabled", "", "traffic_shaping.all.max_idle_conns_per_host", func(s *graphServer, _ *TransportOptions) { s.baseTransport.MaxIdleConnsPerHost = -1 }},
		{"idle limit exceeds engine capacity", "", "traffic_shaping.all.max_idle_conns_per_host", func(s *graphServer, _ *TransportOptions) { s.baseTransport.MaxIdleConnsPerHost = 129 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, opts := directTestServer(t)
			core, logs := observer.New(zap.InfoLevel)
			opts.Logger = zap.New(core)
			tc.change(s, opts)
			// A second mux on the same router must not duplicate the startup message.
			for range 2 {
				opts.directTransports = s.directSubgraphTransports(opts, false)
				require.Empty(t, opts.directTransports)
				require.IsType(t, &CustomTransport{}, NewTransport(opts).RoundTripper(s.baseTransport))
			}
			if tc.setting == "" {
				require.Zero(t, logs.Len())
			} else {
				requireDirectFallbackLog(t, logs, tc.scope, tc.setting)
			}
		})
	}
	t.Run("subgraph access logging", func(t *testing.T) {
		s, opts := directTestServer(t)
		core, logs := observer.New(zap.InfoLevel)
		opts.Logger = zap.New(core)
		opts.RetryOptions.Enabled = true
		s.baseTransport.MaxConnsPerHost = 1
		require.Nil(t, s.directSubgraphTransports(opts, true))
		requireDirectFallbackLog(t, logs, "*", "access_logs.subgraphs.enabled")
	})
	t.Run("global propagation", func(t *testing.T) {
		// The initial global propagator delegates to the first one installed.
		before := otel.GetTextMapPropagator()
		if len(before.Fields()) == 0 {
			otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
		}
		t.Cleanup(func() { otel.SetTextMapPropagator(before) })
		otel.SetTextMapPropagator(propagation.Baggage{})
		s, opts := directTestServer(t)
		core, logs := observer.New(zap.InfoLevel)
		opts.Logger = zap.New(core)
		require.Nil(t, s.directSubgraphTransports(opts, false))
		requireDirectFallbackLog(t, logs, "*", "global trace propagator")
	})
}

func TestDirectHTTP1RouterWideFallbackAfterTransportFallback(t *testing.T) {
	s, opts := directTestServer(t)
	core, logs := observer.New(zap.InfoLevel)
	opts.Logger = zap.New(core)
	s.baseTransport.MaxConnsPerHost = 1

	for range 2 {
		s.directSubgraphTransports(opts, false)
		s.directSubgraphTransports(opts, true)
	}

	entries := logs.All()
	require.Len(t, entries, 2)
	require.Equal(t, map[string]any{"setting": "traffic_shaping.all.max_conns_per_host", "subgraph": ""}, entries[0].ContextMap())
	require.Equal(t, map[string]any{"setting": "access_logs.subgraphs.enabled"}, entries[1].ContextMap())
}

func TestDirectHTTP1SubgraphConnectionLimit(t *testing.T) {
	for _, tc := range []struct {
		name, rule, setting string
	}{
		{"inherited", "{}", "traffic_shaping.all.max_conns_per_host"},
		{"overridden", "{max_conns_per_host: 10}", "traffic_shaping.subgraphs.products.max_conns_per_host"},
		{"explicitly set to the default", "{max_conns_per_host: 100}", "traffic_shaping.subgraphs.products.max_conns_per_host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			yaml := `version: "1"
traffic_shaping:
  all: {max_conns_per_host: 100}
  subgraphs:
    products: ` + tc.rule
			require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
			loaded, err := config.LoadConfig([]string{path})
			require.NoError(t, err)
			r, err := NewRouter(t.Context(), optionsFromResources(zap.NewNop(), &loaded.Config, nil)...)
			require.NoError(t, err)

			s, opts := directTestServer(t)
			core, logs := observer.New(zap.InfoLevel)
			opts.Logger = zap.New(core)
			opts.SubgraphTransportOptions = r.subgraphTransportOptions
			s.subgraphTransportRules = r.subgraphTransportRules
			s.baseTransport = newHTTPTransport(r.subgraphTransportOptions.TransportRequestOptions, nil, nil, "", nil)
			s.subgraphTransports["products"] = newHTTPTransport(r.subgraphTransportOptions.SubgraphMap["products"], nil, nil, "products", nil)
			for range 2 {
				require.Empty(t, s.directSubgraphTransports(opts, false))
			}
			require.Equal(t, 2, logs.Len())
			requireDirectFallbackLog(t, logs.FilterField(zap.String("subgraph", "products")), "products", tc.setting)
		})
	}
}

func TestDirectHTTP1PerSubgraph(t *testing.T) {
	s, opts := directTestServer(t)
	core, logs := observer.New(zap.InfoLevel)
	opts.Logger = zap.New(core)
	for _, name := range []string{"employees", "products"} {
		settings := *opts.SubgraphTransportOptions.TransportRequestOptions
		if name == "products" {
			settings.DialTimeout = time.Second
		}
		opts.SubgraphTransportOptions.SubgraphMap[name] = &settings
		s.subgraphTransports[name] = newHTTPTransport(&settings, nil, nil, name, nil)
	}
	opts.directTransports = s.directSubgraphTransports(opts, false)
	require.Len(t, opts.directTransports, 2)
	requireDirectFallbackLog(t, logs, "products", "traffic_shaping.subgraphs.products.dial_timeout")
	factory := NewTransport(opts)
	for _, base := range []*http.Transport{s.baseTransport, s.subgraphTransports["employees"]} {
		tr, ok := factory.RoundTripper(base).(*directSubgraphTransport)
		require.True(t, ok)
		require.IsType(t, &CustomTransport{}, tr.RoundTripper)
		require.Same(t, opts.directTransports[base], tr.DirectHTTP1Doer)
	}
	require.NotSame(t, opts.directTransports[s.baseTransport], opts.directTransports[s.subgraphTransports["employees"]])
	require.IsType(t, &CustomTransport{}, factory.RoundTripper(s.subgraphTransports["products"]))
	require.IsType(t, &CustomTransport{}, factory.RoundTripper(s.baseTransport.Clone()))
	require.IsType(t, &CustomTransport{}, factory.RoundTripper(struct{ http.RoundTripper }{s.baseTransport}))
}

func TestDirectHTTP1TLSOverride(t *testing.T) {
	s, opts := directTestServer(t)
	core, logs := observer.New(zap.InfoLevel)
	opts.Logger = zap.New(core)
	tlsBase := newHTTPTransport(opts.SubgraphTransportOptions.TransportRequestOptions, nil, nil, "users", &tls.Config{})
	s.tls.settings.Client.Subgraphs = map[string]config.HTTPTLSClientCertConfiguration{"users": {}}
	s.subgraphTransports["users"] = tlsBase
	pools := s.directSubgraphTransports(opts, false)
	require.NotNil(t, pools[s.baseTransport])
	require.Nil(t, pools[tlsBase])
	requireDirectFallbackLog(t, logs, "users", "tls.client.subgraphs.users")
}

func newDirectTestClient(t *testing.T, s *graphServer, opts *TransportOptions) (*http.Client, *graphMux) {
	t.Helper()
	opts.directTransports = s.directSubgraphTransports(opts, false)
	_, cancel := context.WithCancel(t.Context())
	mux := &graphMux{directTransports: opts.directTransports, caches: NewOperationCaches(), cancel: cancel, logger: zap.NewNop()}
	t.Cleanup(func() { require.NoError(t, mux.Shutdown(context.Background())) })
	client := &http.Client{Transport: NewTransport(opts).RoundTripper(s.baseTransport), Timeout: opts.SubgraphTransportOptions.RequestTimeout}
	require.IsType(t, &directSubgraphTransport{}, client.Transport)
	return client, mux
}

func TestDirectHTTP1Fallback(t *testing.T) {
	s, opts := directTestServer(t)
	client, _ := newDirectTestClient(t, s, opts)
	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, `{"query":"{a}"}`, string(body))
		assert.Equal(t, []string{"a", "b"}, r.Header.Values("X-Test"))
		_, err = io.WriteString(w, `{"data":{"a":1}}`)
		assert.NoError(t, err)
	}))
	defer upstream.Close()
	rc := newTestRequestContext(t)
	rc.subgraphResolver = NewSubgraphResolver(nil)
	ctx := withRequestContext(t.Context(), rc)
	var traced atomic.Int32
	for i, tc := range []struct {
		ctx     context.Context
		headers http.Header
		direct  bool
	}{
		{ctx, http.Header{}, true},
		{ctx, http.Header{"Connection": {"keep-alive"}}, false},
		{httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { traced.Add(1) }}), http.Header{}, false},
	} {
		tc.headers.Set("X-Test", "a")
		input := fmt.Appendf(nil, `{"url":%q,"method":"POST","header":{"X-Test":["b"]},"body":{"query":"{a}"}}`, upstream.URL)
		callCtx, resp := httpclient.InjectResponseContext(tc.ctx)
		data, err := httpclient.Do(client, callCtx, tc.headers, input)
		require.NoError(t, err)
		require.Equal(t, `{"data":{"a":1}}`, string(data))
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, tc.direct, resp.Request.Body == http.NoBody)
		// The caller map ends like the plain transport leaves it, so cache classification sees fetch headers.
		require.Equal(t, []string{"a", "b"}, tc.headers.Values("X-Test"))
		require.Equal(t, int32(i+1), attempts.Load())
	}
	require.Equal(t, int32(1), traced.Load())
}

func TestDirectHTTP1Timeouts(t *testing.T) {
	for _, headers := range []bool{false, true} {
		name := "response header timeout"
		if headers {
			name = "request timeout while reading the body"
		}
		t.Run(name, func(t *testing.T) {
			s, opts := directTestServer(t)
			s.baseTransport.ResponseHeaderTimeout = 200 * time.Millisecond
			opts.SubgraphTransportOptions.RequestTimeout = 5 * time.Second
			if headers {
				opts.SubgraphTransportOptions.RequestTimeout = 200 * time.Millisecond
				s.baseTransport.ResponseHeaderTimeout = 5 * time.Second
			}
			client, _ := newDirectTestClient(t, s, opts)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if headers {
					w.WriteHeader(http.StatusAccepted)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer upstream.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			ctx, resp := httpclient.InjectResponseContext(ctx)
			_, err := httpclient.Do(client, ctx, nil, fmt.Appendf(nil, `{"url":%q,"method":"GET"}`, upstream.URL))
			require.NoError(t, ctx.Err())
			if headers {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Equal(t, http.StatusAccepted, resp.StatusCode)
			} else {
				var timeout net.Error
				require.ErrorAs(t, err, &timeout)
				require.True(t, timeout.Timeout())
				require.NotErrorIs(t, err, context.DeadlineExceeded)
				require.Zero(t, resp.StatusCode)
			}
		})
	}
}

func TestDirectHTTP1IdleConnections(t *testing.T) {
	for _, tc := range []struct {
		name string
		idle time.Duration
	}{
		{"mux shutdown closes the remaining socket", time.Hour},
		{"the configured idle timeout closes the remaining socket", 200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, opts := directTestServer(t)
			s.baseTransport.IdleConnTimeout = tc.idle
			s.baseTransport.MaxIdleConnsPerHost = 1
			client, mux := newDirectTestClient(t, s, opts)
			ready := make(chan struct{}, 2)
			release := make(chan struct{})
			closed := make(chan struct{}, 2)
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ready <- struct{}{}
				select {
				case <-release:
					w.WriteHeader(http.StatusNoContent)
				case <-r.Context().Done():
				}
			}))
			upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					closed <- struct{}{}
				}
			}
			upstream.Start()
			defer upstream.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var group sync.WaitGroup
			for range 2 {
				group.Go(func() {
					_, err := httpclient.Do(client, ctx, nil, fmt.Appendf(nil, `{"url":%q,"method":"GET"}`, upstream.URL))
					assert.NoError(t, err)
				})
			}
			wait := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			wait(ready)
			wait(ready)
			close(release)
			group.Wait()
			wait(closed)
			if tc.idle == time.Hour {
				require.Empty(t, closed)
				require.NoError(t, mux.Shutdown(ctx))
			}
			wait(closed)
		})
	}
}

func TestDirectHTTP1InterruptedResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   error
	}{
		{"disconnect before headers", 0, io.EOF},
		{"disconnect while reading an error response", http.StatusBadGateway, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, opts := directTestServer(t)
			direct, _ := newDirectTestClient(t, s, opts)
			standard := &http.Client{Transport: s.baseTransport, Timeout: direct.Timeout}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, err := io.Copy(io.Discard, r.Body)
				assert.NoError(t, err)
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Length", "100")
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(tc.status)
				_, err = io.WriteString(w, "short")
				assert.NoError(t, err)
			}))
			defer server.Close()
			for i, client := range []*http.Client{standard, direct} {
				ctx, rc := httpclient.InjectResponseContext(t.Context())
				input := fmt.Appendf(nil, `{"url":%q,"method":"POST","body":{"query":"{a}"}}`, server.URL)
				data, err := httpclient.Do(client, ctx, nil, input)
				if i == 1 && tc.status == 0 {
					// http.ReadResponse reports unexpected EOF for an empty status line.
					require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				} else {
					require.ErrorIs(t, err, tc.want)
				}
				require.Nil(t, data)
				require.Equal(t, int32(i+1), calls.Load())
				require.Equal(t, tc.status, rc.StatusCode)
				require.Equal(t, server.URL, rc.Request.URL.String())
				if tc.status == 0 {
					require.Nil(t, rc.Response)
				} else {
					require.Equal(t, int64(100), rc.Response.ContentLength)
					require.Equal(t, "3", rc.Response.Header.Get("Retry-After"))
				}
			}
		})
	}
}
