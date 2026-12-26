package core

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"time"

	"github.com/wundergraph/cosmo/router/internal/circuit"
	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/internal/traceclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	globalotel "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	semconv "go.opentelemetry.io/otel/semconv/v1.21.0"

	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/trace"

	otrace "go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/internal/docker"
	"github.com/wundergraph/cosmo/router/internal/retrytransport"
)

type (
	TransportPreHandler  func(req *http.Request, ctx RequestContext) (*http.Request, *http.Response)
	TransportPostHandler func(resp *http.Response, ctx RequestContext) *http.Response
)

type CustomTransport struct {
	roundTripper http.RoundTripper
	preHandlers  []TransportPreHandler
	postHandlers []TransportPostHandler
	metricStore  metric.Store
	logger       *zap.Logger
}

func NewCustomTransport(
	baseRoundTripper http.RoundTripper,
	retryOptions retrytransport.RetryOptions,
	metricStore metric.Store,
	connectionMetricStore metric.ConnectionMetricStore,
	breaker *circuit.Manager,
	enableTraceClient bool,
) *CustomTransport {
	ct := &CustomTransport{
		metricStore: metricStore,
	}

	// The round trip method is almost always called via the http.Client roundTripper interface
	// as a result we cannot pass in the request context logger directly, since this will break the interface
	// The roundTripper is also not in the core package so it does not have access to the
	// getRequestContext function since its private to only the core package
	// As a workaround we pass in a function that can be used to get the logger from within the round tripper
	getRequestContextLogger := func(req *http.Request) *zap.Logger {
		reqContext := getRequestContext(req.Context())
		return reqContext.Logger()
	}

	if enableTraceClient {
		getValuesFromRequest := func(ctx context.Context, req *http.Request) (*expr.Context, string) {
			reqContext := getRequestContext(ctx)
			if reqContext == nil {
				return &expr.Context{}, ""
			}

			var activeSubgraphName string
			if activeSubgraph := reqContext.ActiveSubgraph(req); activeSubgraph != nil {
				activeSubgraphName = activeSubgraph.Name
			}
			return &reqContext.expressionContext, activeSubgraphName
		}
		baseRoundTripper = traceclient.NewTraceInjectingRoundTripper(baseRoundTripper, connectionMetricStore, getValuesFromRequest)
	}

	if breaker.HasCircuits() {
		baseRoundTripper = circuit.NewCircuitTripper(baseRoundTripper, breaker, getRequestContextLogger)
	}

	if retryOptions.Enabled {
		ct.roundTripper = retrytransport.NewRetryHTTPTransport(baseRoundTripper, retryOptions, getRequestContextLogger)
	} else {
		ct.roundTripper = baseRoundTripper
	}

	return ct
}

// measureSubgraphMetrics returns a function that finishes the measurement. Without sent, another
// transport sends and measures the request instead.
func (ct *CustomTransport) measureSubgraphMetrics(req *http.Request) func(resp *http.Response, sent bool) {
	reqContext := getRequestContext(req.Context())
	activeSubgraph := reqContext.ActiveSubgraph(req)

	attributes := *reqContext.telemetry.AcquireAttributes()

	if activeSubgraph != nil {
		attributes = append(attributes,
			otel.WgSubgraphName.String(activeSubgraph.Name),
			otel.WgSubgraphID.String(activeSubgraph.Id),
		)
	}

	attributes = append(attributes, reqContext.telemetry.metricAttrs...)
	if reqContext.telemetry.metricAttributeExpressions != nil {
		additionalAttrs, err := reqContext.telemetry.metricAttributeExpressions.expressionsAttributes(&reqContext.expressionContext, expr.BucketDefault)
		if err != nil {
			ct.logger.Error("failed to resolve metric attribute expressions", zap.Error(err))
		}
		attributes = append(attributes, additionalAttrs...)
	}
	o := metric.AttributesOption(ct.metricStore, attributes)

	inFlightDone := ct.metricStore.MeasureInFlight(req.Context(), reqContext.telemetry.metricSliceAttrs, o)
	requestSize := req.ContentLength // A handler can replace the body.

	return func(resp *http.Response, sent bool) {
		defer reqContext.telemetry.ReleaseAttributes(&attributes)

		inFlightDone()
		if !sent {
			return
		}
		ct.metricStore.MeasureRequestSize(req.Context(), requestSize, reqContext.telemetry.metricSliceAttrs, o)

		if resp != nil {
			attributes = append(attributes, semconv.HTTPStatusCode(resp.StatusCode))
			o = metric.AttributesOption(ct.metricStore, attributes)

			ct.metricStore.MeasureResponseSize(req.Context(), resp.ContentLength, reqContext.telemetry.metricSliceAttrs, o)
		}
	}
}

// RoundTrip of the engine upstream requests. The handler is called concurrently for each request.
// Be aware that multiple modules can be active at the same time. Must be concurrency safe.
func (ct *CustomTransport) RoundTrip(req *http.Request) (resp *http.Response, err error) {
	moduleContext := &moduleRequestContext{
		requestContext: getRequestContext(req.Context()),
		sendError:      nil,
	}

	done := ct.measureSubgraphMetrics(req)
	defer func() {
		done(resp, true)
	}()

	if ct.preHandlers != nil {
		for _, preHandler := range ct.preHandlers {
			r, resp := preHandler(req, moduleContext)
			// Non nil response means the handler decided to skip sending the request
			if resp != nil {
				return resp, nil
			}
			req = r
		}
	}

	resp, err = ct.roundTripper.RoundTrip(req)

	// Set the error on the request context so that it can be checked by the post handlers
	if err != nil {
		moduleContext.sendError = err
	}

	if ct.postHandlers != nil {
		for _, postHandler := range ct.postHandlers {
			newResp := postHandler(resp, moduleContext)
			// Abort with the first handler that returns a non-nil response
			if newResp != nil {
				return newResp, nil
			}
		}
	}

	if err != nil {
		return nil, err
	}

	return resp, err
}

// Only transports built by the graph server can opt in. Each mux retains its pools
// across reloads until the last server using that mux shuts it down.
type directTransports map[*http.Transport]*httpclient.DirectHTTP1Transport

func (s *graphServer) directSubgraphTransports(opts *TransportOptions, subgraphLogging bool) directTransports {
	if !s.engineExecutionConfiguration.EnableDirectHTTP1Subgraphs {
		return nil
	}

	// A later mux can have a router-wide blocker even if the default
	// transport already reported its own setting.
	const routerWide = "*"
	logFallback := func(key, setting string) {
		if _, logged := s.directFallbackLogged.LoadOrStore(key, true); logged {
			return
		}
		fields := []zap.Field{zap.String("setting", setting)}
		if key != routerWide {
			fields = append(fields, zap.String("subgraph", key))
		}
		opts.Logger.Info("Using standard HTTP transport for subgraph requests", fields...)
	}
	if opts.EnableTraceClient {
		logFallback(routerWide, s.traceClientSetting())
		return nil
	}
	opts.directNeedsObserver = s.observesSubgraphRequests(opts, subgraphLogging)
	if setting := s.directHTTP1Blocker(opts); setting != "" {
		opts.directNeedsMiddleware = true
		if _, logged := s.directFallbackLogged.LoadOrStore(routerWide, true); !logged {
			opts.Logger.Debug("Subgraph requests pass the HTTP middleware", zap.String("setting", setting))
		}
	}

	all := opts.SubgraphTransportOptions
	pools := make(directTransports)
	var retry func(req *http.Request) func(*http.Response, error) (time.Duration, bool)
	if opts.RetryOptions.Enabled {
		retry = func(req *http.Request) func(*http.Response, error) (time.Duration, bool) {
			return opts.RetryOptions.Start(req, getRequestContext(req.Context()).Logger())
		}
	}
	localhostFallback := opts.LocalhostFallbackInsideDocker
	add := func(name string, base *http.Transport, settings *TransportRequestOptions) {
		if setting := s.directTransportBlocker(name, base); setting != "" {
			logFallback(name, setting)
			return
		}
		idleTimeout := base.IdleConnTimeout
		if idleTimeout <= 0 {
			idleTimeout = math.MaxInt64 // No limit, like in net/http.
		}
		pools[base] = httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{
			Dialer:                &net.Dialer{Timeout: settings.DialTimeout, KeepAlive: settings.KeepAliveProbeInterval},
			IdleConnTimeout:       idleTimeout,
			ResponseHeaderTimeout: base.ResponseHeaderTimeout,
			MaxConnsPerHost:       base.MaxConnsPerHost,
			MaxIdleConns:          base.MaxIdleConns,
			MaxIdleConnsPerHost:   base.MaxIdleConnsPerHost,
			Retry:                 retry,
			Proxy:                 base.Proxy,
			LocalhostFallback:     localhostFallback,
			TLS:                   base.TLSClientConfig,
			TLSHandshakeTimeout:   base.TLSHandshakeTimeout,
		})
	}
	add("", s.baseTransport, all.TransportRequestOptions)
	for name, base := range s.subgraphTransports {
		settings := all.SubgraphMap[name]
		if settings == nil {
			// A TLS-only override inherits the default transport settings.
			settings = all.TransportRequestOptions
		}
		add(name, base, settings)
	}
	return pools
}

// observesSubgraphRequests returns true for spans, trace headers, metrics and the times of the access log.
func (s *graphServer) observesSubgraphRequests(opts *TransportOptions, subgraphLogging bool) bool {
	_, noop := opts.MetricStore.(*metric.NoopMetrics)
	return s.traceConfig.Enabled || opts.TracePropagators != nil || len(globalotel.GetTextMapPropagator().Fields()) != 0 ||
		!noop || subgraphLogging
}

func (s *graphServer) directHTTP1Blocker(opts *TransportOptions) string {
	switch {
	case opts.CircuitBreaker.HasCircuits():
		if cb := s.subgraphCircuitBreakerOptions; cb != nil && !cb.CircuitBreaker.Enabled {
			for _, name := range slices.Sorted(maps.Keys(cb.SubgraphMap)) {
				if opts.CircuitBreaker.GetCircuitBreaker(name) != nil {
					return "traffic_shaping.subgraphs." + name + ".circuit_breaker.enabled"
				}
			}
		}
		return "traffic_shaping.all.circuit_breaker.enabled"
	case len(opts.PreHandlers) != 0 || len(opts.PostHandlers) != 0:
		return "module origin handlers"
	}
	return ""
}

// traceClientSetting returns the setting that needs the connection events of net/http.
func (s *graphServer) traceClientSetting() string {
	switch {
	case s.metricConfig.OpenTelemetry.ConnectionStats:
		return "telemetry.metrics.otlp.connection_stats"
	case s.metricConfig.Prometheus.ConnectionStats:
		return "telemetry.metrics.prometheus.connection_stats"
	case s.metricConfig.OpenTelemetry.NetworkStats:
		return "telemetry.metrics.otlp.network.enabled"
	case s.metricConfig.Prometheus.NetworkStats:
		return "telemetry.metrics.prometheus.network.enabled"
	}
	return "subgraph trace expressions"
}

func (s *graphServer) directTransportBlocker(name string, base *http.Transport) string {
	// Only the answer of the environment function is known to depend on nothing but the URL.
	if base.Proxy != nil && reflect.ValueOf(base.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
		return "proxy"
	}
	if base.MaxIdleConnsPerHost >= 0 {
		return ""
	}
	rule, configured := s.subgraphTransportRules[name]
	if name == "" || (configured && rule.MaxIdleConnsPerHost == nil) {
		return "traffic_shaping.all.max_idle_conns_per_host"
	}
	return "traffic_shaping.subgraphs." + name + ".max_idle_conns_per_host"
}

type TransportFactory struct {
	directTransports              directTransports
	directNeedsMiddleware         bool
	directNeedsObserver           bool
	preHandlers                   []TransportPreHandler
	postHandlers                  []TransportPostHandler
	retryOptions                  retrytransport.RetryOptions
	localhostFallbackInsideDocker bool
	metricStore                   metric.Store
	connectionMetricStore         metric.ConnectionMetricStore
	circuitBreaker                *circuit.Manager
	logger                        *zap.Logger
	tracerProvider                otrace.TracerProvider
	tracePropagators              propagation.TextMapPropagator
	spanNameFormatter             SpanNameFormatterFunc
	enableTraceClient             bool
}

var _ ApiTransportFactory = TransportFactory{}

type TransportOptions struct {
	directTransports              directTransports
	directNeedsMiddleware         bool
	directNeedsObserver           bool
	PreHandlers                   []TransportPreHandler
	PostHandlers                  []TransportPostHandler
	SubgraphTransportOptions      *SubgraphTransportOptions
	RetryOptions                  retrytransport.RetryOptions
	LocalhostFallbackInsideDocker bool
	MetricStore                   metric.Store
	ConnectionMetricStore         metric.ConnectionMetricStore
	CircuitBreaker                *circuit.Manager
	Logger                        *zap.Logger
	TracerProvider                *sdktrace.TracerProvider
	// tracerProvider is used instead of TracerProvider if it is set.
	tracerProvider    *trace.Provider
	TracePropagators  propagation.TextMapPropagator
	SpanNameFormatter SpanNameFormatterFunc
	EnableTraceClient bool
}

type SubscriptionClientOptions struct {
	PingInterval              time.Duration
	PingTimeout               time.Duration
	WriteTimeout              time.Duration
	AckTimeout                time.Duration
	ReadLimit                 int64
	DefaultErrorExtensionCode string
}

func NewTransport(opts *TransportOptions) *TransportFactory {
	var tracerProvider otrace.TracerProvider = opts.TracerProvider
	if opts.tracerProvider != nil {
		tracerProvider = opts.tracerProvider
	}
	spanNameFormatter := opts.SpanNameFormatter
	if spanNameFormatter == nil {
		spanNameFormatter = DefaultSpanNameFormatter
	}
	return &TransportFactory{
		directTransports:              opts.directTransports,
		directNeedsMiddleware:         opts.directNeedsMiddleware,
		directNeedsObserver:           opts.directNeedsObserver,
		preHandlers:                   opts.PreHandlers,
		postHandlers:                  opts.PostHandlers,
		retryOptions:                  opts.RetryOptions,
		localhostFallbackInsideDocker: opts.LocalhostFallbackInsideDocker && docker.Inside(),
		metricStore:                   opts.MetricStore,
		connectionMetricStore:         opts.ConnectionMetricStore,
		logger:                        opts.Logger,
		tracerProvider:                tracerProvider,
		tracePropagators:              opts.TracePropagators,
		spanNameFormatter:             spanNameFormatter,
		circuitBreaker:                opts.CircuitBreaker,
		enableTraceClient:             opts.EnableTraceClient,
	}
}

func (t TransportFactory) RoundTripper(baseTransport http.RoundTripper) http.RoundTripper {
	base, _ := baseTransport.(*http.Transport)
	direct := t.directTransports[base]
	if direct != nil {
		baseTransport = direct.RoundTripper(base)
	}
	if t.localhostFallbackInsideDocker {
		baseTransport = docker.NewLocalhostFallbackRoundTripper(baseTransport)
	}

	traceConfig := trace.TransportConfig{
		TracerProvider: t.tracerProvider,
		Propagators:    t.tracePropagators,
		SpanName:       t.spanNameFormatter,
		Attributes: func(r *http.Request, attributes []attribute.KeyValue) []attribute.KeyValue {
			reqContext := getRequestContext(r.Context())
			attributes = append(attributes, otel.EngineTransportAttribute)
			if subgraph := reqContext.ActiveSubgraph(r); subgraph != nil {
				attributes = append(attributes, otel.WgSubgraphID.String(subgraph.Id), otel.WgSubgraphName.String(subgraph.Name))
			}
			return attributes
		},
		SharedAttributes: func(r *http.Request) (*trace.SharedAttributes, []attribute.KeyValue) {
			telemetry := getRequestContext(r.Context()).telemetry
			return &telemetry.sharedTraceAttrs, telemetry.traceAttrs
		},
	}
	tp := NewCustomTransport(
		trace.NewTransport(baseTransport, traceConfig),
		t.retryOptions,
		t.metricStore,
		t.connectionMetricStore,
		t.circuitBreaker,
		t.enableTraceClient,
	)

	tp.preHandlers = t.preHandlers
	tp.postHandlers = t.postHandlers
	tp.logger = t.logger

	if direct != nil && !t.directNeedsMiddleware {
		// Keep the full RoundTripper chain for requests the engine declines before sending.
		if t.directNeedsObserver {
			return direct.WithObservedFallback(tp, &subgraphObserver{AttemptObserver: trace.NewAttemptObserver(traceConfig), transport: tp})
		}
		return direct.WithFallback(tp)
	}
	return tp
}

// subgraphObserver measures the direct requests like the RoundTripper chain does it.
type subgraphObserver struct {
	trace.AttemptObserver
	transport *CustomTransport
}

func (o *subgraphObserver) StartFetch(req *http.Request) func(resp *http.Response, sent bool) {
	return o.transport.measureSubgraphMetrics(req)
}

func (t TransportFactory) DefaultHTTPProxyURL() *url.URL {
	return nil
}

// DefaultSpanNameFormatter is the built-in span name formatter.
func DefaultSpanNameFormatter(r *http.Request) string {
	requestContext := getRequestContext(r.Context())

	if requestContext != nil && requestContext.operation != nil {
		return GetSpanName(requestContext.operation.Name(), requestContext.operation.Type())
	}

	return fmt.Sprintf("%s %s", r.Method, r.URL.Path)
}

func GetSpanName(operationName string, operationType string) string {
	if operationName != "" {
		return fmt.Sprintf("%s %s", operationType, operationName)
	}
	return fmt.Sprintf("%s %s", operationType, "unnamed")
}

func CreateGRPCTraceGetter(
	telemetryAttributeExpressions *attributeExpressions,
	tracingAttributeExpressions *attributeExpressions,
	spanNameFormatter SpanNameFormatterFunc,
) func(context.Context) (string, otrace.SpanStartEventOption) {
	return func(ctx context.Context) (string, otrace.SpanStartEventOption) {
		reqCtx := getRequestContext(ctx)
		if reqCtx == nil {
			return "GRPC Plugin Client - Invoke", otrace.WithAttributes()
		}

		traceAttrs := *reqCtx.telemetry.AcquireAttributes()
		defer reqCtx.telemetry.ReleaseAttributes(&traceAttrs)

		attrs := make([]attribute.KeyValue, 0, len(reqCtx.telemetry.traceAttrs))

		attrs = append(attrs, traceAttrs...)
		attrs = append(attrs, reqCtx.telemetry.traceAttrs...)

		spanAttrFunc := func(telemetryValues ...attribute.KeyValue) {
			attrs = append(attrs, telemetryValues...)
		}

		addExpressions(AddExprOpts{
			logger:      reqCtx.logger,
			expressions: telemetryAttributeExpressions,
			key:         expr.BucketSubgraph,
			exprCtx:     &reqCtx.expressionContext,
			attrAddFunc: spanAttrFunc,
		})

		addExpressions(AddExprOpts{
			logger:      reqCtx.logger,
			expressions: tracingAttributeExpressions,
			key:         expr.BucketSubgraph,
			exprCtx:     &reqCtx.expressionContext,
			attrAddFunc: spanAttrFunc,
		})

		// Override http operation protocol with grpc
		attrs = append(attrs, otel.EngineTransportAttribute, otel.WgOperationProtocol.String(OperationProtocolGRPC.String()))

		spanName := spanNameFormatter(reqCtx.request)
		return spanName, otrace.WithAttributes(attrs...)
	}
}
