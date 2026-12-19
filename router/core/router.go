package core

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/mitchellh/mapstructure"
	"github.com/nats-io/nuid"
	"github.com/wundergraph/cosmo/router/pkg/profile/pyroscope"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1/graphqlmetricsv1connect"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/internal/circuit"
	"github.com/wundergraph/cosmo/router/internal/debug"
	"github.com/wundergraph/cosmo/router/internal/docker"
	"github.com/wundergraph/cosmo/router/internal/exporter"
	"github.com/wundergraph/cosmo/router/internal/graphiql"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
	"github.com/wundergraph/cosmo/router/internal/operationmanifest"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/apq"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/operationstorage/cdn"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/operationstorage/fs"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/operationstorage/s3"
	rd "github.com/wundergraph/cosmo/router/internal/rediscloser"
	"github.com/wundergraph/cosmo/router/internal/retrytransport"
	"github.com/wundergraph/cosmo/router/internal/stringsx"
	"github.com/wundergraph/cosmo/router/internal/track"
	"github.com/wundergraph/cosmo/router/internal/versioninfo"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/connectrpc"
	"github.com/wundergraph/cosmo/router/pkg/controlplane/configpoller"
	"github.com/wundergraph/cosmo/router/pkg/controlplane/selfregister"
	"github.com/wundergraph/cosmo/router/pkg/cors"
	"github.com/wundergraph/cosmo/router/pkg/execution_config"
	"github.com/wundergraph/cosmo/router/pkg/health"
	"github.com/wundergraph/cosmo/router/pkg/mcpserver"
	rmetric "github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
	"github.com/wundergraph/cosmo/router/pkg/responsecaching"
	inmemorycache "github.com/wundergraph/cosmo/router/pkg/responsecaching/cache/in_memory"
	rediscache "github.com/wundergraph/cosmo/router/pkg/responsecaching/cache/redis"
	"github.com/wundergraph/cosmo/router/pkg/responsecaching/invalidation"
	"github.com/wundergraph/cosmo/router/pkg/statistics"
	rtrace "github.com/wundergraph/cosmo/router/pkg/trace"
	"github.com/wundergraph/cosmo/router/pkg/trace/attributeprocessor"
	"github.com/wundergraph/cosmo/router/pkg/watcher"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/netpoll"
)

type IPAnonymizationMethod string

const (
	Hash   IPAnonymizationMethod = "hash"
	Redact IPAnonymizationMethod = "redact"
)

var CompressibleContentTypes = []string{
	"text/html",
	"text/css",
	"text/plain",
	"text/javascript",
	"application/javascript",
	"application/x-javascript",
	"application/json",
	"application/atom+xml",
	"application/rss+xml",
	"image/svg+xml",
	"application/graphql",
	"application/graphql-response+json",
	"application/graphql+json",
}

type (
	// Router is the main application instance.
	Router struct {
		Config
		httpServer            *server
		modules               []Module
		EngineStats           statistics.EngineStatistics
		playgroundHandler     func(http.Handler) http.Handler
		proxy                 ProxyFunc
		disableUsageTracking  bool
		usage                 UsageTracker
		headerPropagation     *HeaderPropagation
		reloadPersistentState *ReloadPersistentState
		connectionMetricsLock sync.Mutex
		connectionMetrics     *rmetric.ConnectionMetrics
		traceDialer           *TraceDialer
	}

	UsageTracker interface {
		Close()
		TrackUptime(ctx context.Context)
		TrackRouterConfigUsage(usage map[string]any)
		TrackExecutionConfigUsage(usage map[string]any)
	}

	TransportRequestOptions struct {
		RequestTimeout         time.Duration
		ResponseHeaderTimeout  time.Duration
		ExpectContinueTimeout  time.Duration
		KeepAliveIdleTimeout   time.Duration
		DialTimeout            time.Duration
		TLSHandshakeTimeout    time.Duration
		KeepAliveProbeInterval time.Duration

		MaxConnsPerHost     int
		MaxIdleConns        int
		MaxIdleConnsPerHost int
	}

	SubgraphTransportOptions struct {
		*TransportRequestOptions
		SubgraphMap map[string]*TransportRequestOptions
	}

	GraphQLMetricsConfig struct {
		Enabled           bool
		CollectorEndpoint string
	}

	BatchingConfig struct {
		Enabled               bool
		MaxConcurrentRoutines int
		MaxEntriesPerBatch    int
		OmitExtensions        bool
	}

	IPAnonymizationConfig struct {
		Enabled bool
		Method  IPAnonymizationMethod
	}

	TlsConfig struct {
		settings config.TLSConfiguration

		// compiledServerConfig resembles a tls.Config created out of the "settings" field.
		// It's used for the routers http server.
		// It's created once during bootstrap and reused during server swap.
		compiledServerConfig *tls.Config

		// certs holds every certificate loaded from the settings so they can be reloaded from disk.
		certs certReloaders

		// Watched client TLS configs are shared across graph servers.
		// Without watching, each graph server reloads its own TLS files.
		defaultClientTLS     *tls.Config
		perSubgraphTLS       map[string]*tls.Config
		defaultGRPCClientTLS *tls.Config
		perSubgraphGRPCTLS   map[string]*tls.Config
	}

	RouterConfigPollerConfig struct {
		config.ExecutionConfig
		PollInterval      time.Duration
		PollJitter        time.Duration
		GraphSignKey      string
		SplitConfigPoller config.SplitConfigPollerRules
	}

	ExecutionConfig struct {
		Watch         bool
		WatchInterval time.Duration
		Path          string
	}

	ManifestConfig struct {
		Path                    string
		SkipMissingFeatureFlags bool
		IgnoredFeatureFlags     []string
		Watch                   bool
		WatchInterval           time.Duration
	}

	AccessLogsConfig struct {
		Filter                string
		SubgraphFilter        string
		Attributes            []config.CustomAttribute
		Logger                *zap.Logger
		SubgraphEnabled       bool
		SubgraphAttributes    []config.CustomAttribute
		IgnoreQueryParamsList []string
	}

	// Option defines the method to customize server.
	Option func(svr *Router)
)

type SubgraphCircuitBreakerOptions struct {
	CircuitBreaker circuit.CircuitBreakerConfig
	SubgraphMap    map[string]circuit.CircuitBreakerConfig
}

func (r *SubgraphCircuitBreakerOptions) IsEnabled() bool {
	if r == nil {
		return false
	}
	return r.CircuitBreaker.Enabled || len(r.SubgraphMap) > 0
}

// NewRouter creates a new Router instance. Router.Start() must be called to start the server.
// Alternatively, use Router.NewServer() to create a new server instance without starting it.
func NewRouter(ctx context.Context, opts ...Option) (*Router, error) {
	r := &Router{
		EngineStats: statistics.NewNoopEngineStats(),
	}

	for _, opt := range opts {
		opt(r)
	}

	if r.logger == nil {
		r.logger = zap.NewNop()
	}

	// Default value for graphql path
	if r.graphqlPath == "" {
		r.graphqlPath = "/graphql"
	}

	if r.graphqlWebURL == "" {
		r.graphqlWebURL = r.graphqlPath
	}

	// this is set via the deprecated method
	if !r.playground {
		r.playgroundConfig.Enabled = r.playground
		r.logger.Warn("The playground_enabled option is deprecated. Use the /playground/enabled option in the config instead.")
	}
	if r.playgroundPath != "" && r.playgroundPath != "/" {
		r.playgroundConfig.Path = r.playgroundPath
		r.logger.Warn("The playground_path option is deprecated. Use the /playground/path option in the config instead.")
	}

	if r.playgroundConfig.Path == "" {
		r.playgroundConfig.Path = "/"
	}

	if r.backwardsCompatibility.VariablesValidation.AllowInt64Values {
		r.logger.Warn("allow_int64_values is enabled: variables of type Int accept values outside the signed 32-bit range required by the GraphQL specification")
	}

	// handle introspection config deprecation
	// if either the old deprecated or the new config is set to false, introspection is disabled
	if !r.introspection {
		r.introspectionConfig.Enabled = r.introspection
		r.logger.Warn("The introspection_enabled option is deprecated. Use the /introspection/enabled option in the config instead.")
	} else if !r.introspectionConfig.Enabled {
		r.introspection = r.introspectionConfig.Enabled
	}

	if r.instanceID == "" {
		r.instanceID = nuid.Next()
	}

	r.processStartTime = time.Now()

	// Create noop tracer and meter to avoid nil pointer panics and to avoid checking for nil everywhere

	r.tracerProvider = sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	r.otlpMeterProvider = sdkmetric.NewMeterProvider()
	r.promMeterProvider = sdkmetric.NewMeterProvider()

	// Default values for trace and metric config

	if r.traceConfig == nil {
		r.traceConfig = rtrace.DefaultConfig(Version)
	}

	if r.metricConfig == nil {
		r.metricConfig = rmetric.DefaultConfig(Version)
	}

	if r.subscriptionHooks.onReceiveEvents.maxConcurrentHandlers == 0 {
		r.subscriptionHooks.onReceiveEvents.maxConcurrentHandlers = 100
	}

	if r.subscriptionHooks.onReceiveEvents.timeout == 0 {
		r.subscriptionHooks.onReceiveEvents.timeout = 5 * time.Second
	}

	if r.subscriptionHooks.beforeEventsDispatch.timeout == 0 {
		r.subscriptionHooks.beforeEventsDispatch.timeout = 5 * time.Second
	}

	if r.corsOptions == nil {
		r.corsOptions = CorsDefaultOptions()
	}
	if r.corsOptions.Enabled {
		if err := r.corsOptions.Validate(); err != nil {
			return nil, fmt.Errorf("invalid CORS configuration: %w", err)
		}
	}

	if r.subgraphTransportOptions == nil {
		r.subgraphTransportOptions = DefaultSubgraphTransportOptions()
	}

	if r.graphqlMetricsConfig == nil {
		r.graphqlMetricsConfig = DefaultGraphQLMetricsConfig()
	}

	if r.routerTrafficConfig == nil {
		r.routerTrafficConfig = DefaultRouterTrafficConfig()
	}

	if r.fileUploadConfig == nil {
		r.fileUploadConfig = DefaultFileUploadConfig()
	}

	if r.accessController != nil {
		if len(r.accessController.authenticators) == 0 && r.accessController.authenticationRequired {
			r.logger.Warn("authentication is required but no authenticators are configured")
		}
	}

	if r.ipAnonymization == nil {
		r.ipAnonymization = &IPAnonymizationConfig{
			Enabled: true,
			Method:  Redact,
		}
	}

	// Default values for health check paths

	if r.healthCheckPath == "" {
		r.healthCheckPath = "/health"
	}
	if r.readinessCheckPath == "" {
		r.readinessCheckPath = "/health/ready"
	}
	if r.livenessCheckPath == "" {
		r.livenessCheckPath = "/health/live"
	}

	postRules := CreateCacheControlPolicyHeaderRules(r.cacheControlPolicy)
	var err error
	r.headerPropagation, err = NewHeaderPropagation(ctx, r.logger, r.headerRules, postRules)
	if err != nil {
		return nil, err
	}
	// Covers headers and cache_control_policy rules alike.
	if r.headerPropagation != nil {
		if r.apolloRouterCompatibilityFlags.CacheControlAnyPublic.Enabled {
			r.headerPropagation.publicMode = publicRequiresAny
		}
		r.headerPropagation.missingNoStore = r.cacheControlPolicy.MissingNoStore
	}

	defaultCorsHeaders := []string{
		// Common headers
		"authorization",
		"origin",
		"content-length",
		"content-type",
		// Semi standard client info headers
		"graphql-client-name",
		"graphql-client-version",
		// Apollo client info headers
		"apollographql-client-name",
		"apollographql-client-version",
		// Required for WunderGraph ART
		"x-wg-trace",
		"x-wg-disable-tracing",
		"x-wg-token",
		"x-wg-skip-loader",
		"x-wg-include-query-plan",
		// Required for Trace Context propagation
		"traceparent",
		"tracestate",
		// Required for feature flags
		"x-feature-flag",
	}

	if r.clientHeader.Name != "" {
		defaultCorsHeaders = append(defaultCorsHeaders, r.clientHeader.Name)
	}
	if r.clientHeader.Version != "" {
		defaultCorsHeaders = append(defaultCorsHeaders, r.clientHeader.Version)
	}

	defaultMethods := []string{
		"HEAD", "GET", "POST",
	}
	r.corsOptions.AllowHeaders = stringsx.RemoveDuplicates(append(r.corsOptions.AllowHeaders, defaultCorsHeaders...))
	r.corsOptions.AllowMethods = stringsx.RemoveDuplicates(append(r.corsOptions.AllowMethods, defaultMethods...))
	r.corsOptions.ExposeHeaders = stringsx.RemoveDuplicates(r.corsOptions.ExposeHeaders)

	if r.tls.settings.Server.Enabled {
		r.baseURL = fmt.Sprintf("https://%s", r.listenAddr)
		r.tls.compiledServerConfig, err = r.serverTLSConfig()
		if err != nil {
			return nil, fmt.Errorf("failed to construct tls config: %w", err)
		}
	} else {
		r.baseURL = fmt.Sprintf("http://%s", r.listenAddr)
	}

	if r.tls.settings.Watch {
		r.tls.defaultClientTLS, r.tls.perSubgraphTLS, err = buildSubgraphHTTPTLSConfigs(&r.tls.certs, r.logger, &r.tls.settings.Client)
		if err != nil {
			return nil, fmt.Errorf("could not build subgraph client TLS config: %w", err)
		}

		r.tls.defaultGRPCClientTLS, r.tls.perSubgraphGRPCTLS, err = buildSubgraphGRPCTLSConfigs(&r.tls.certs, r.logger, &r.tls.settings.ClientGRPC)
		if err != nil {
			return nil, fmt.Errorf("could not build gRPC subgraph client TLS config: %w", err)
		}
	}

	graphqlEndpointURL, err := url.JoinPath(r.baseURL, r.graphqlPath)
	if err != nil {
		return nil, fmt.Errorf("failed to construct graphql endpoint url: %w", err)
	}
	r.graphqlEndpointURL = graphqlEndpointURL

	if r.traceConfig.Enabled {
		if len(r.traceConfig.Propagators) > 0 {
			propagators, err := rtrace.BuildPropagators(r.traceConfig.Propagators...)
			if err != nil {
				r.logger.Error("creating propagators", zap.Error(err))
				return nil, err
			}

			r.tracePropagators = propagators
		}

		// Add default tracing exporter if needed
		if len(r.traceConfig.Exporters) == 0 && r.traceConfig.TestMemoryExporter == nil {
			if endpoint := otelconfig.DefaultEndpoint(); endpoint != "" {
				r.logger.Debug("Using default trace exporter", zap.String("endpoint", endpoint))
				r.traceConfig.Exporters = append(r.traceConfig.Exporters, &rtrace.ExporterConfig{
					Endpoint: endpoint,
					Exporter: otelconfig.ExporterOTLPHTTP,
					HTTPPath: "/v1/traces",
					Headers:  otelconfig.DefaultEndpointHeaders(r.graphApiToken),
				})
			}
		}

	}

	// Add default metric exporter if none are configured
	if r.metricConfig.OpenTelemetry.Enabled && len(r.metricConfig.OpenTelemetry.Exporters) == 0 && r.metricConfig.OpenTelemetry.TestReader == nil {
		if endpoint := otelconfig.DefaultEndpoint(); endpoint != "" {
			r.logger.Debug("Using default metrics exporter", zap.String("endpoint", endpoint))
			r.metricConfig.OpenTelemetry.Exporters = append(r.metricConfig.OpenTelemetry.Exporters, &rmetric.OpenTelemetryExporter{
				Endpoint: endpoint,
				Exporter: otelconfig.ExporterOTLPHTTP,
				HTTPPath: "/v1/metrics",
				Headers:  otelconfig.DefaultEndpointHeaders(r.graphApiToken),
			})
		}
	}

	var disabledFeatures []string

	// The user might want to start the server with a static config
	// Disable all features that requires a valid graph token and inform the user
	if r.graphApiToken == "" {
		r.graphqlMetricsConfig.Enabled = false

		disabledFeatures = append(disabledFeatures, "Schema Usage Tracking", "Persistent operations")

		if !r.developmentMode {
			disabledFeatures = append(disabledFeatures, "Advanced Request Tracing")
		}

		if r.traceConfig.Enabled {
			defaultExporter := rtrace.DefaultExporter(r.traceConfig)
			if defaultExporter != nil {
				disabledFeatures = append(disabledFeatures, "Cosmo Cloud Tracing")
				defaultExporter.Disabled = true
			}
		}
		if r.metricConfig.OpenTelemetry.Enabled {
			defaultExporter := rmetric.GetDefaultExporter(r.metricConfig)
			if defaultExporter != nil {
				disabledFeatures = append(disabledFeatures, "Cosmo Cloud Metrics")
				defaultExporter.Disabled = true
			}
		}

		r.logger.Warn(
			"No graph token provided. The following Cosmo Cloud features are disabled. Not recommended for Production.",
			zap.Strings("features", disabledFeatures),
		)
	}

	if r.persistedOperationsConfig.Safelist.Enabled && r.automaticPersistedQueriesConfig.Enabled {
		return nil, errors.New("automatic persisted queries and safelist cannot be enabled at the same time (as APQ would permit queries that are not in the safelist)")
	}

	if r.securityConfiguration.BlockPersistedOperations.Enabled &&
		r.securityConfiguration.BlockNonPersistedOperations.Enabled {

		// Both have no condition, unusable state
		if r.securityConfiguration.BlockPersistedOperations.Condition == "" &&
			r.securityConfiguration.BlockNonPersistedOperations.Condition == "" {
			return nil, errors.New("persisted and non-persisted operations are both unconditionally blocked")
		}

		// One or both have a condition, could be intentional for edge cases
		r.logger.Warn("The security configuration fields 'block_persisted_operations' and 'block_non_persisted_operations' are both enabled. Take care to ensure this is intentional.")
	}

	if r.persistedOperationsConfig.Safelist.Enabled && r.securityConfiguration.BlockPersistedOperations.Enabled {
		// Both have no condition, unusable state
		if r.securityConfiguration.BlockPersistedOperations.Condition == "" {
			return nil, errors.New("safelist cannot be enabled while persisted operations are unconditionally blocked")
		}

		// Has a condition, could be intentional for edge cases
		r.logger.Warn("The security configuration field 'block_persisted_operations' is enabled alongside the persisted operations safelist. Take care to ensure this is intentional. Misconfiguration will result in safelisted queries being blocked.")
	}

	if r.engineExecutionConfiguration.EnableExecutionPlanCacheResponseHeader {
		r.logger.Warn("The engine execution configuration field 'enable_execution_plan_cache_response_header' is deprecated, and will be removed. Use 'enable_cache_response_headers' instead.")
		r.engineExecutionConfiguration.Debug.EnableCacheResponseHeaders = true
	}
	if r.engineExecutionConfiguration.Debug.EnablePersistedOperationsCacheResponseHeader {
		r.logger.Warn("The engine execution configuration field 'enable_persisted_operations_cache_response_header' is deprecated, and will be removed. Use 'enable_cache_response_headers' instead.")
		r.engineExecutionConfiguration.Debug.EnableCacheResponseHeaders = true
	}
	if r.engineExecutionConfiguration.Debug.EnableNormalizationCacheResponseHeader {
		r.logger.Warn("The engine execution configuration field 'enable_normalization_cache_response_header' is deprecated, and will be removed. Use 'enable_cache_response_headers' instead.")
		r.engineExecutionConfiguration.Debug.EnableCacheResponseHeaders = true
	}

	if r.securityConfiguration.DepthLimit != nil {
		r.logger.Warn("The security configuration field 'depth_limit' is deprecated, and will be removed. Use 'security.complexity_limits.depth' instead.")

		if r.securityConfiguration.ComplexityCalculationCache == nil {
			r.securityConfiguration.ComplexityCalculationCache = &config.ComplexityCalculationCache{
				Enabled:   true,
				CacheSize: r.securityConfiguration.DepthLimit.CacheSize,
			}
		}

		if r.securityConfiguration.ComplexityLimits == nil {
			r.securityConfiguration.ComplexityLimits = &config.ComplexityLimits{
				Mode: config.ComplexityLimitsModeEnforce,
			}
		}
		if r.securityConfiguration.ComplexityLimits.Depth == nil {
			r.securityConfiguration.ComplexityLimits.Depth = &config.ComplexityLimit{
				Enabled:                   r.securityConfiguration.DepthLimit.Enabled,
				Limit:                     r.securityConfiguration.DepthLimit.Limit,
				IgnorePersistedOperations: r.securityConfiguration.DepthLimit.IgnorePersistedOperations,
			}
		} else {
			r.logger.Warn("Ignoring deprecated security configuration field 'depth_limit', in favor of the `security.complexity_limits.depth` configuration")
		}
	}

	if r.developmentMode {
		r.logger.Warn("Development mode enabled. This should only be used for testing purposes")
	}

	if r.healthcheck == nil {
		r.healthcheck = health.New(&health.Options{
			Logger: r.logger,
		})
	}

	for _, source := range r.eventsConfig.Providers.Nats {
		r.logger.Info("Nats Event source enabled", zap.String("provider_id", source.ID))
	}
	for _, source := range r.eventsConfig.Providers.Kafka {
		r.logger.Info("Kafka Event source enabled", zap.String("provider_id", source.ID), zap.Strings("brokers", source.Brokers))
	}

	if r.engineExecutionConfiguration.EnableNetPoll {
		if err := netpoll.Supported(); err != nil {
			// Disable netPoll if it's not supported. This flag is used everywhere to decide whether to use netPoll or not.
			r.engineExecutionConfiguration.EnableNetPoll = false

			if errors.Is(err, netpoll.ErrUnsupported) {
				r.logger.Warn(
					"Net poller is only available on Linux and macOS. Falling back to goroutine-based WebSocket connection handling.",
					zap.Error(err),
				)
			} else {
				r.logger.Warn(
					"Net poller is not functional in this environment. Ensure that the system supports epoll/kqueue and that necessary syscall permissions are granted. Falling back to goroutine-based WebSocket connection handling.",
					zap.Error(err),
				)
			}
		} else {
			r.logger.Warn("Manual WebSocket netpoll is enabled and can introduce head-of-line blocking across connections. Use with care.")
		}
	}

	if r.hostName == "" {
		r.hostName, err = os.Hostname()
		if err != nil {
			r.logger.Warn("Failed to get hostname", zap.Error(err))
		}
	}

	return r, nil
}

// serverTLSConfig creates a new tls.Config from r.tls.Server.Settings.
// It's meant to be used as the routers http server tls configuration.
// If TLS is not configured it returns nil.
// If settings are invalid or a config can't be created it returns an error.
// The certificate is served through a callback so a reload applies to new
// connections without restarting the listener. The client CA is loaded once.
func (r *Router) serverTLSConfig() (*tls.Config, error) {
	serverTLS := r.tls.settings.Server

	if !serverTLS.Enabled {
		return nil, nil
	}

	if serverTLS.CertFile == "" {
		return nil, errors.New("tls cert file not provided")
	}

	if serverTLS.KeyFile == "" {
		return nil, errors.New("tls key file not provided")
	}

	certs, err := r.tls.certs.add(serverTLS.CertFile, serverTLS.KeyFile)
	if err != nil {
		return nil, err
	}

	cfg := &tls.Config{
		GetCertificate: certs.getCertificate,
	}

	if serverTLS.ClientAuth.CertFile != "" {
		cfg.ClientCAs, err = loadCertPool(serverTLS.ClientAuth.CertFile)
		if err != nil {
			return nil, fmt.Errorf("failed to load tls.server.client_auth.cert_file: %w", err)
		}

		if serverTLS.ClientAuth.Required {
			cfg.ClientAuth = tls.RequireAndVerifyClientCert
		} else {
			cfg.ClientAuth = tls.VerifyClientCertIfGiven
		}

		r.logger.Debug("Client auth enabled", zap.String("mode", cfg.ClientAuth.String()))
	}

	return cfg, nil
}

// watchTLSCertificates reloads certificates from disk when tls.watch is enabled.
func (r *Router) watchTLSCertificates(ctx context.Context) error {
	if !r.tls.settings.Watch {
		return nil
	}

	return r.tls.certs.watch(ctx, r.logger, r.tls.settings.WatchInterval)
}

// newGraphServer creates a new server.
func (r *Router) newServer(ctx context.Context, response *routerconfig.Response) error {
	server, err := newGraphServer(ctx, r, response, r.proxy)
	if err != nil {
		r.logger.Error("Failed to create graph server. Keeping the old server", zap.Error(err))
		return err
	}

	r.httpServer.SwapGraphServer(ctx, server)

	// Cleanup any unused feature flags in case a feature flag was removed
	r.reloadPersistentState.CleanupFeatureFlags(response.Config)

	return nil
}

// startManifestPollers starts the PQL and MCP manifest pollers in background goroutines
// if configured.
func (r *Router) startManifestPollers(ctx context.Context) {
	if r.pqlPoller != nil {
		go r.pqlPoller.Poll(ctx)
	}
	for _, poller := range r.mcpManifestPollers {
		go poller.Poll(ctx)
	}
}

func (r *Router) listenAndServe() error {
	go func() {
		// Mark the server as not ready when the server is stopped
		defer r.httpServer.healthcheck.SetReady(false)

		// This is a blocking call
		if err := r.httpServer.listenAndServe(); err != nil {
			r.logger.Error("Failed to start new server", zap.Error(err))
		}
	}()

	return nil
}

func (r *Router) initModules(ctx context.Context) error {
	var spanNameFormatterChain []func(SpanNameFormatterFunc) SpanNameFormatterFunc

	moduleList := make([]ModuleInfo, 0, len(modules)+len(r.customModules))

	for _, module := range modules {
		moduleList = append(moduleList, module)
	}

	for _, module := range r.customModules {
		moduleList = append(moduleList, module.Module())
	}

	moduleList = sortModules(moduleList)

	for _, moduleInfo := range moduleList {
		now := time.Now()

		moduleInstance := moduleInfo.New()

		mc := &ModuleContext{
			Context:                 ctx,
			Module:                  moduleInstance,
			Logger:                  r.logger.With(zap.String("module", string(moduleInfo.ID))),
			PrometheusMeterProvider: r.promMeterProvider,
			OTLPMeterProvider:       r.otlpMeterProvider,
		}

		moduleConfig, ok := r.modulesConfig[string(moduleInfo.ID)]
		if ok {
			if err := mapstructure.Decode(moduleConfig, &moduleInstance); err != nil {
				return fmt.Errorf("failed to decode module config from module %s: %w", moduleInfo.ID, err)
			}
		} else {
			r.logger.Debug("No config found for module", zap.String("id", string(moduleInfo.ID)))
		}

		if fn, ok := moduleInstance.(Provisioner); ok {
			if err := fn.Provision(mc); err != nil {
				return fmt.Errorf("failed to provision module '%s': %w", moduleInfo.ID, err)
			}
		}

		if fn, ok := moduleInstance.(RouterMiddlewareHandler); ok {
			r.routerMiddlewares = append(r.routerMiddlewares, func(handler http.Handler) http.Handler {
				return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					reqContext := getRequestContext(request.Context())
					// Ensure we work with latest request in the chain to work with the right context
					reqContext.request = request
					// Propagate the writer so that when a module calls
					// ctx.ResponseWriter() it receives the writer from the
					// current middleware layer (e.g. a buffered writer from an
					// outer module), not the one set by the pre-handler.
					reqContext.responseWriter = writer
					fn.Middleware(reqContext, handler)
				})
			})
		}

		if fn, ok := moduleInstance.(RouterOnRequestHandler); ok {
			r.routerOnRequestHandlers = append(r.routerOnRequestHandlers, func(handler http.Handler) http.Handler {
				return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					reqContext := getRequestContext(request.Context())
					// Ensure we work with latest request in the chain to work with the right context
					reqContext.request = request
					// Propagate the writer so that when a module calls
					// ctx.ResponseWriter() it receives the writer from the
					// current middleware layer, not the one set by the pre-handler.
					reqContext.responseWriter = writer
					fn.RouterOnRequest(reqContext, handler)
				})
			})
		}

		if handler, ok := moduleInstance.(EnginePreOriginHandler); ok {
			r.preOriginHandlers = append(r.preOriginHandlers, handler.OnOriginRequest)
		}

		if handler, ok := moduleInstance.(EnginePostOriginHandler); ok {
			r.postOriginHandlers = append(r.postOriginHandlers, handler.OnOriginResponse)
		}

		if handler, ok := moduleInstance.(TracePropagationProvider); ok {
			modulePropagators := handler.TracePropagators()
			if len(modulePropagators) > 0 {
				r.tracePropagators = append(r.tracePropagators, modulePropagators...)
			}
		}

		if provider, ok := moduleInstance.(SpanNameFormatterProvider); ok {
			spanNameFormatterChain = append(spanNameFormatterChain, provider.WrapSpanNameFormatter)
		}

		if handler, ok := moduleInstance.(SubscriptionOnStartHandler); ok {
			r.subscriptionHooks.onStart.handlers = append(r.subscriptionHooks.onStart.handlers, handler.SubscriptionOnStart)
		}

		if handler, ok := moduleInstance.(SubscriptionOnEndHandler); ok {
			r.subscriptionHooks.onEnd.handlers = append(r.subscriptionHooks.onEnd.handlers, handler.SubscriptionOnEnd)
		}

		if handler, ok := moduleInstance.(StreamPublishEventHandler); ok {
			r.subscriptionHooks.onPublishEvents.handlers = append(r.subscriptionHooks.onPublishEvents.handlers, handler.OnPublishEvents)
		}

		if handler, ok := moduleInstance.(StreamReceiveEventHandler); ok {
			r.subscriptionHooks.onReceiveEvents.handlers = append(r.subscriptionHooks.onReceiveEvents.handlers, handler.OnReceiveEvents)
		}

		if handler, ok := moduleInstance.(StreamBeforeEventsDispatchHandler); ok {
			r.subscriptionHooks.beforeEventsDispatch.handlers = append(r.subscriptionHooks.beforeEventsDispatch.handlers, handler.BeforeEventsDispatch)
		}

		if handler, ok := moduleInstance.(SubscriptionOnCreateHandler); ok {
			r.subscriptionHooks.onCreate.handlers = append(r.subscriptionHooks.onCreate.handlers, handler.SubscriptionOnCreate)
		}

		r.modules = append(r.modules, moduleInstance)

		r.logger.Info(
			"Module registered",
			zap.String("id", string(moduleInfo.ID)),
			zap.String("duration", time.Since(now).String()),
		)
	}

	// Fold module-provided span name formatter wrappers over the default
	// implementation. Wrappers were collected in module Priority order
	// (sortModules); folding right-to-left ensures the lowest-priority
	// wrapper sits outermost and the default sits at the bottom.
	formatter := SpanNameFormatterFunc(DefaultSpanNameFormatter)
	for _, wrap := range slices.Backward(spanNameFormatterChain) {
		formatter = wrap(formatter)
	}
	r.spanNameFormatter = formatter

	return nil
}

func (r *Router) BaseURL() string {
	return r.baseURL
}

// NewServer prepares a new server instance but does not start it. The method should only be used when you want to bootstrap
// the server manually otherwise you can use Router.Start(). You're responsible for setting health checks status to ready with Server.HealthChecks().
// The server can be shutdown with Router.Shutdown(). Use core.WithExecutionConfig to pass the initial config otherwise the Router will
// try to fetch the config from the control plane. You can swap the router config by using Router.newGraphServer().
func (r *Router) NewServer(ctx context.Context) (Server, error) {
	if r.shutdown.Load() {
		return nil, errors.New("router is shutdown. Create a new instance with router.NewRouter()")
	}

	if err := r.bootstrap(ctx); err != nil {
		return nil, fmt.Errorf("failed to bootstrap application: %w", err)
	}

	var err error
	r.httpServer, err = newServer(&httpServerOptions{
		addr:               r.listenAddr,
		logger:             r.logger,
		tlsServerConfig:    r.tls.compiledServerConfig,
		healthcheck:        r.healthcheck,
		baseURL:            r.baseURL,
		maxHeaderBytes:     int(r.routerTrafficConfig.MaxHeaderBytes.Uint64()),
		readTimeout:        r.routerTrafficConfig.RequestReadTimeout,
		readHeaderTimeout:  r.routerTrafficConfig.RequestHeaderReadTimeout,
		idleTimeout:        r.routerTrafficConfig.IdleTimeout,
		writeTimeout:       r.routerTrafficConfig.WriteTimeout,
		livenessCheckPath:  r.livenessCheckPath,
		readinessCheckPath: r.readinessCheckPath,
		healthCheckPath:    r.healthCheckPath,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create server: %w", err)
	}

	if err := r.watchTLSCertificates(ctx); err != nil {
		return nil, err
	}

	r.configureUsageTracking(ctx)

	if r.reloadPersistentState == nil {
		r.reloadPersistentState = NewReloadPersistentState(r.logger)
	}

	r.reloadPersistentState.UpdateReloadPersistentState(&r.Config)

	// Start the server with the static config without polling
	if r.staticExecutionConfig != nil {
		r.logger.Info("Static execution config provided. Polling is disabled. Updating execution config is only possible by providing a config.")
		return r.httpServer, r.newServer(ctx, &routerconfig.Response{Config: r.staticExecutionConfig})
	}

	// when no static config is provided and no poller is configured, we can't start the server
	if r.configPoller == nil {
		return nil, errors.New("config fetcher not provided. Please provide a static execution config instead")
	}

	cfg, err := r.configPoller.GetRouterConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get initial execution config: %w", err)
	}

	if err := r.newServer(ctx, cfg); err != nil {
		r.logger.Error("Failed to start server with initial config", zap.Error(err))
		return nil, err
	}

	return r.httpServer, nil
}

// bootstrap initializes the Router. It is called by Start() and NewServer().
// It should only be called once for a Router instance.
func (r *Router) bootstrap(ctx context.Context) error {
	if !r.bootstrapped.CompareAndSwap(false, true) {
		return fmt.Errorf("router is already bootstrapped")
	}

	// Build the provider registry early so that MCP, ConnectRPC, and buildClients
	// can all use it for storage provider lookups.
	registry, err := NewProviderRegistry(r.storageProviders)
	if err != nil {
		return err
	}
	r.providerRegistry = registry

	cosmoCloudTracingEnabled := r.traceConfig.Enabled && rtrace.DefaultExporter(r.traceConfig) != nil
	artInProductionEnabled := r.engineExecutionConfiguration.EnableRequestTracing && !r.developmentMode
	needsRegistration := cosmoCloudTracingEnabled || artInProductionEnabled

	if needsRegistration && r.selfRegister != nil {

		r.logger.Info("Registering router with control plane because you opted in to send telemetry to Cosmo Cloud or advanced request tracing (ART) in production")

		ri, registerErr := r.selfRegister.Register(ctx)
		if registerErr != nil {
			r.logger.Warn("Failed to register router on the control plane. If this warning persists, please contact support.")
		} else {
			r.registrationInfo = ri

			// Only ensure sampling rate if the user exports traces to Cosmo Cloud
			if cosmoCloudTracingEnabled {
				applyCosmoCloudTraceSamplingLimit(r.logger, r.traceConfig, float64(r.registrationInfo.AccountLimits.TraceSamplingRate))
			}
		}
	}

	if err := r.setupTelemetry(ctx); err != nil {
		return err
	}

	if r.rateLimit != nil && r.rateLimit.Enabled {
		var err error
		r.redisClient, err = rd.NewRedisCloser(&rd.RedisCloserOptions{
			URLs:           r.rateLimit.Storage.URLs,
			ClusterEnabled: r.rateLimit.Storage.ClusterEnabled,
			Logger:         r.logger,
		})
		if err != nil {
			return fmt.Errorf("failed to create redis client: %w", err)
		}
	}

	if err := r.setupResponseCache(ctx); err != nil {
		return err
	}

	if err := r.startMCPServer(ctx); err != nil {
		return err
	}

	if r.connectRPC.Enabled {
		r.logger.Debug("ConnectRPC configuration",
			zap.Bool("enabled", r.connectRPC.Enabled),
			zap.String("storage_provider_id", r.connectRPC.Storage.ProviderID),
			zap.String("listen_addr", r.connectRPC.Server.ListenAddr),
			zap.String("graphql_endpoint", r.connectRPC.GraphQLEndpoint))

		// Resolve the services provider to get the services directory
		servicesProvider, ok := r.providerRegistry.FileSystem(r.connectRPC.Storage.ProviderID)
		if !ok {
			return fmt.Errorf("services storage provider with id '%s' for connect_rpc not found", r.connectRPC.Storage.ProviderID)
		}
		servicesDir := servicesProvider.Path
		r.logger.Debug("Resolved services provider",
			zap.String("provider_id", servicesProvider.ID),
			zap.String("path", servicesDir))

		// Discover services using convention-based approach
		discoveredServices, err := connectrpc.DiscoverServices(connectrpc.ServiceDiscoveryConfig{
			ServicesDir: servicesDir,
			Logger:      r.logger,
		})
		if err != nil {
			return fmt.Errorf("failed to discover ConnectRPC services: %w", err)
		}

		connectGraphQLEndpoint := r.graphqlEndpointURL
		if r.connectRPC.GraphQLEndpoint != "" {
			connectGraphQLEndpoint = r.connectRPC.GraphQLEndpoint
		}

		// Initialize the ConnectRPC server with the services directory
		serverConfig := connectrpc.ServerConfig{
			ServicesDir:     servicesDir,
			ListenAddr:      r.connectRPC.Server.ListenAddr,
			GraphQLEndpoint: connectGraphQLEndpoint,
			Logger:          r.logger,
			CorsConfig:      r.corsOptions,
		}

		crpcServer, err := connectrpc.NewServer(serverConfig)
		if err != nil {
			r.logger.Error("Failed to create ConnectRPC server", zap.Error(err))
			return fmt.Errorf("failed to create connect_rpc server: %w", err)
		}

		err = crpcServer.Start()
		if err != nil {
			r.logger.Error("Failed to start ConnectRPC server", zap.Error(err))
			// Cleanup the server if Start() fails to prevent resource leaks
			if stopErr := crpcServer.Stop(ctx); stopErr != nil {
				r.logger.Warn("Failed to stop ConnectRPC server during error cleanup", zap.Error(stopErr))
			}
			return fmt.Errorf("failed to start ConnectRPC server: %w", err)
		}

		// Single consolidated INFO log for ConnectRPC startup
		r.logger.Info("ConnectRPC server ready",
			zap.String("listen_addr", r.connectRPC.Server.ListenAddr),
			zap.Int("services", len(discoveredServices)),
			zap.Int("operations", crpcServer.GetOperationCount()))

		r.connectRPCServer = crpcServer
	}

	if _, isNoop := r.EngineStats.(*statistics.NoopEngineStats); isNoop {
		if r.metricConfig.OpenTelemetry.EngineStats.Enabled() ||
			r.metricConfig.OpenTelemetry.ResolverStats ||
			r.metricConfig.Prometheus.EngineStats.Enabled() ||
			r.metricConfig.Prometheus.ResolverStats ||
			r.engineExecutionConfiguration.Debug.ReportWebSocketConnections {
			r.EngineStats = statistics.NewEngineStats(ctx, r.logger, r.engineExecutionConfiguration.Debug.ReportWebSocketConnections)
		}
	}

	if r.engineExecutionConfiguration.Debug.ReportMemoryUsage {
		debug.ReportMemoryUsage(ctx, r.logger)
	}

	if r.playgroundConfig.Enabled {
		playgroundUrl, err := url.JoinPath(r.baseURL, r.playgroundConfig.Path)
		if err != nil {
			return fmt.Errorf("failed to join playground url: %w", err)
		}
		r.logger.Info("Serving GraphQL playground", zap.String("url", playgroundUrl))
		r.playgroundHandler = graphiql.NewPlayground(&graphiql.PlaygroundOptions{
			Html:             graphiql.PlaygroundHTML(),
			GraphqlURL:       r.graphqlWebURL,
			PlaygroundPath:   r.playgroundConfig.Path,
			ConcurrencyLimit: int64(r.playgroundConfig.ConcurrencyLimit),
		})
	}

	if r.executionConfig != nil && r.executionConfig.Path != "" {
		executionConfig, err := execution_config.FromFile(r.executionConfig.Path)
		if err != nil {
			return fmt.Errorf("failed to read execution config: %w", err)
		}

		r.staticExecutionConfig = executionConfig
	}

	if r.manifestConfig != nil && r.manifestConfig.Path != "" {
		executionConfig, err := routerconfig.AssembleStaticExecutionConfigFromManifest(
			r.manifestConfig.Path,
			routerconfig.AssembleConfigRules{
				SkipMissingFeatureFlags: r.manifestConfig.SkipMissingFeatureFlags,
				IgnoredFeatureFlags:     r.manifestConfig.IgnoredFeatureFlags,
			},
		)
		if err != nil {
			return fmt.Errorf("failed to assemble static execution config from manifest: %w", err)
		}

		r.staticExecutionConfig = executionConfig
	}

	if err := r.buildClients(ctx); err != nil {
		return err
	}

	// Modules are only initialized once and not on every config change
	if err := r.initModules(ctx); err != nil {
		return fmt.Errorf("failed to init user modules: %w", err)
	}

	if r.traceConfig.Enabled && len(r.tracePropagators) > 0 {
		r.compositePropagator = propagation.NewCompositeTextMapPropagator(r.tracePropagators...)

		// Don't set it globally when we use the router in tests.
		// In practice, setting it globally only makes sense for module development.
		if r.traceConfig.TestMemoryExporter == nil {
			otel.SetTextMapPropagator(r.compositePropagator)
		}
	}

	return nil
}

func (r *Router) setupTelemetry(ctx context.Context) error {
	// Install the shared error handler for either signal, but don't change it in tests.
	if (r.traceConfig.Enabled || r.metricConfig.OpenTelemetry.Enabled) &&
		r.traceConfig.TestMemoryExporter == nil && r.metricConfig.OpenTelemetry.TestReader == nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(rtrace.NewOtelErrorHandler(r.logger)))
	}

	if r.traceConfig.Enabled {
		tp, err := rtrace.NewTracerProvider(ctx, &rtrace.ProviderConfig{
			Logger:            r.logger,
			Config:            r.traceConfig,
			ServiceInstanceID: r.instanceID,
			IPAnonymization: &attributeprocessor.IPAnonymizationConfig{
				Enabled: r.ipAnonymization.Enabled,
				Method:  attributeprocessor.IPAnonymizationMethod(r.ipAnonymization.Method),
			},
			SanitizeUTF8:   r.traceConfig.SanitizeUTF8,
			MemoryExporter: r.traceConfig.TestMemoryExporter,
		})
		if err != nil {
			return fmt.Errorf("failed to start trace agent: %w", err)
		}
		r.tracerProvider = tp
	}

	// Prometheus metrics rely on OTLP metrics
	if r.metricConfig.IsEnabled() {
		if r.metricConfig.Prometheus.Enabled {
			mp, registry, err := rmetric.NewPrometheusMeterProvider(ctx, r.metricConfig, r.instanceID)
			if err != nil {
				return fmt.Errorf("failed to create Prometheus exporter: %w", err)
			}
			r.promMeterProvider = mp

			r.prometheusServer = rmetric.NewPrometheusServer(r.logger, r.metricConfig.Prometheus.ListenAddr, r.metricConfig.Prometheus.Path, registry)
			go func() {
				if err := r.prometheusServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					r.logger.Error("Failed to start Prometheus server", zap.Error(err))
				}
			}()
		}

		if r.metricConfig.OpenTelemetry.Enabled {
			mp, err := rmetric.NewOtlpMeterProvider(ctx, r.logger, r.metricConfig, r.instanceID)
			if err != nil {
				return fmt.Errorf("failed to start OTLP metrics meter provider: %w", err)
			}
			r.otlpMeterProvider = mp
		}

	}

	if r.graphqlMetricsConfig.Enabled {
		client := graphqlmetricsv1connect.NewGraphQLMetricsServiceClient(
			http.DefaultClient,
			r.graphqlMetricsConfig.CollectorEndpoint,
			connect.WithSendGzip(),
		)
		ge, err := graphqlmetrics.NewGraphQLMetricsExporter(
			r.logger,
			client,
			r.graphApiToken,
			exporter.NewDefaultExporterSettings(),
		)
		if err != nil {
			return fmt.Errorf("failed to validate graphql metrics exporter: %w", err)
		}
		r.gqlMetricsExporter = ge

		r.logger.Info("GraphQL schema coverage metrics enabled")
	}

	// Create Prometheus metrics exporter for schema field usage
	// Note: This is separate from the Prometheus meter provider which handles OTEL metrics
	// This exporter is specifically for schema field usage tracking via the Prometheus sink
	if r.metricConfig.Prometheus.PromSchemaFieldUsage.Enabled {
		// The metric store will be passed in later when building the graph mux
		// because each mux has its own metric store
		// We'll create the exporter when building the mux in buildGraphMux
		r.logger.Info(
			"Prometheus schema field usage metrics enabled",
			zap.Bool("include_operation_sha", r.metricConfig.Prometheus.PromSchemaFieldUsage.IncludeOperationSha),
		)
	}

	if r.pyroscopeConfig != nil && r.pyroscopeConfig.Enabled {
		if r.pyroscopeConfig.Tags == nil {
			r.pyroscopeConfig.Tags = make(map[string]string)
		}

		// Add default tags to the config
		maps.Copy(r.pyroscopeConfig.Tags, pyroscope.RouterVersionTags(versioninfo.New(Version, Commit, Date)))

		if r.hostName != "" {
			r.pyroscopeConfig.Tags["hostname"] = r.hostName
		}

		if len(r.customModules) > 0 {
			r.pyroscopeConfig.Tags["router_custom_modules"] = "true"
		}

		profiler, err := pyroscope.NewProfiler(r.logger, r.pyroscopeConfig)
		if err != nil {
			return fmt.Errorf("failed to create pyroscope profiler: %w", err)
		}

		r.pyroscopeProfiler = profiler

		r.logger.Info("Pyroscope profiling enabled", zap.String("server_address", r.pyroscopeConfig.ServerAddress))
	}

	return nil
}

// setupResponseCache builds the response cache when it is enabled. The storage
// provider decides what it is built on: a redis instance declared under
// storage_providers.redis and shared with every other replica, or a cache held
// in this process alone.
func (r *Router) setupResponseCache(ctx context.Context) error {
	if r.responseCacheConfig == nil || !r.responseCacheConfig.Enabled {
		return nil
	}

	if err := validateResponseCacheSubgraphs(r.responseCacheConfig, r.logger); err != nil {
		return err
	}
	if err := validateResponseCacheTagHeader(r.responseCacheConfig.TagHeader); err != nil {
		return err
	}
	var err error
	switch provider := r.responseCacheConfig.Storage.Provider; provider {
	case "", config.ResponseCacheStorageProviderRedis:
		err = r.setupRedisResponseCache(ctx)
	case config.ResponseCacheStorageProviderMemory:
		err = r.setupInMemoryResponseCache()
	default:
		err = fmt.Errorf(
			"response cache storage provider %q is not supported, use %q or %q",
			provider,
			config.ResponseCacheStorageProviderRedis,
			config.ResponseCacheStorageProviderMemory,
		)
	}
	if err != nil {
		return err
	}

	// Before the invalidation server, which is to be measured as well.
	if err = r.instrumentResponseCache(); err != nil {
		if closeErr := r.responseCache.Close(); closeErr != nil {
			r.logger.Error("failed to close response cache after metrics setup failed", zap.Error(closeErr))
		}
		r.responseCache = nil
		return err
	}

	if err = r.startResponseCacheInvalidationServer(ctx); err != nil {
		if closeErr := r.responseCache.Close(); closeErr != nil {
			r.logger.Error("failed to close response cache after invalidation server setup failed", zap.Error(closeErr))
		}
		r.responseCache = nil
		return err
	}

	return nil
}

func (r *Router) responseCacheMetricsEnabled() bool {
	return r.metricConfig != nil && (r.metricConfig.OpenTelemetry.ResponseCache || r.metricConfig.Prometheus.ResponseCache)
}

// instrumentResponseCache measures the calls to the response cache when its metrics are enabled.
func (r *Router) instrumentResponseCache() error {
	if !r.responseCacheMetricsEnabled() {
		return nil
	}

	provider := r.responseCacheConfig.Storage.Provider
	if provider == "" {
		provider = config.ResponseCacheStorageProviderRedis
	}

	store, err := rmetric.NewResponseCacheMetricStore(
		r.logger,
		nil,
		r.otlpMeterProvider,
		r.promMeterProvider,
		r.metricConfig,
		string(provider),
	)
	if err != nil {
		return fmt.Errorf("failed to create response cache metrics: %w", err)
	}

	r.responseCacheMetrics = store
	r.responseCache = responsecaching.NewInstrumentedStore(r.responseCache, store)

	return nil
}

// startResponseCacheInvalidationServer listens for invalidation requests.
func (r *Router) startResponseCacheInvalidationServer(ctx context.Context) error {
	if r.responseCache == nil || !r.responseCacheConfig.Invalidation.Endpoint.Enabled {
		return nil
	}

	svr, err := invalidation.NewServer(r.logger, r.responseCacheConfig.Invalidation, r.responseCache, r.corsOptions)
	if err != nil {
		return fmt.Errorf("failed to create response cache invalidation server: %w", err)
	}

	lc := &net.ListenConfig{}
	listener, err := lc.Listen(ctx, "tcp", svr.Addr)
	if err != nil {
		return fmt.Errorf("failed to bind response cache invalidation server to %s: %w", svr.Addr, err)
	}
	r.responseCacheInvalidationServer = svr

	go func() {
		if err := svr.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.logger.Error("Failed to start response cache invalidation server", zap.Error(err))
		}
	}()

	return nil
}

// setupInMemoryResponseCache builds a response cache held in this process. Nothing
// is shared with any other replica and nothing survives a restart, which is the
// whole difference from the redis backed one.
func (r *Router) setupInMemoryResponseCache() error {
	// The size is the adapter's to accept or refuse, bounds included, so it is
	// passed on as it is rather than checked twice here against a second copy of
	// the same limit.
	cache, err := inmemorycache.NewInMemoryCache(r.responseCacheConfig.Storage.MaxEntries)
	if err != nil {
		return fmt.Errorf("failed to create response cache: %w", err)
	}

	// Owned from here on by r.responseCache, which Shutdown closes.
	r.responseCache = cache

	r.logger.Info(
		"Response cache enabled",
		zap.Durationp("fallback_ttl", r.responseCacheConfig.All.FallbackTTL),
		zap.Int("subgraph_overrides", len(r.responseCacheConfig.Subgraphs)),
		zap.String("storage_provider", string(config.ResponseCacheStorageProviderMemory)),
		zap.Int64("max_entries", r.responseCacheConfig.Storage.MaxEntries),
	)

	return nil
}

// setupRedisResponseCache builds a response cache on a redis instance declared
// under storage_providers.redis.
func (r *Router) setupRedisResponseCache(ctx context.Context) error {
	providerID := r.responseCacheConfig.Storage.ProviderID
	if providerID == "" {
		return fmt.Errorf(
			"response cache is enabled with the %q storage provider but no storage provider_id is configured; configure one, or set the storage provider to %q to cache in this router's memory instead",
			config.ResponseCacheStorageProviderRedis,
			config.ResponseCacheStorageProviderMemory,
		)
	}

	provider, ok := r.providerRegistry.Redis(providerID)
	if !ok {
		return fmt.Errorf("response cache references unknown redis storage provider %q", providerID)
	}

	opts := &rd.RedisCloserOptions{
		URLs:           provider.URLs,
		ClusterEnabled: provider.ClusterEnabled,
		Logger:         r.logger,
	}

	connected := true
	if r.responseCacheConfig.Storage.RequiredToStart {
		client, err := rd.NewRedisCloser(opts)
		if err != nil {
			return fmt.Errorf("failed to create redis client for response cache: %w", err)
		}

		cache, err := rediscache.NewRedisCache(ctx, client, r.responseCacheConfig.KeyPrefix)
		if err != nil {
			// Ownership of the client only passes to the cache once there is a cache,
			// so on this path it is still ours and has to be closed here or it leaks
			// along with its connection pool.
			if closeErr := client.Close(); closeErr != nil {
				r.logger.Error("failed to close redis client after response cache setup failed", zap.Error(closeErr))
			}
			return fmt.Errorf("failed to create response cache: %w", err)
		}

		// The cache owns the client from here on and closes it with itself, and
		// Shutdown closes the cache.
		r.responseCache = cache
	} else {
		store, err := r.deferRedisResponseCache(ctx, opts)
		if err != nil {
			return err
		}
		r.responseCache = store

		select {
		case <-store.Connected():
		default:
			connected = false
		}
	}

	r.logger.Info(
		"Response cache enabled",
		zap.Durationp("fallback_ttl", r.responseCacheConfig.All.FallbackTTL),
		zap.Int("subgraph_overrides", len(r.responseCacheConfig.Subgraphs)),
		zap.String("storage_provider", string(config.ResponseCacheStorageProviderRedis)),
		zap.String("key_prefix", r.responseCacheConfig.KeyPrefix),
		zap.String("storage_provider_id", providerID),
		zap.Bool("connected", connected),
	)

	return nil
}

// deferRedisResponseCache builds a response cache that does not need redis to
// be reachable. It waits for the first attempt to connect for as long as one
// attempt may take, then lets the router start and goes on trying in the
// background. A configuration that can never connect still fails.
func (r *Router) deferRedisResponseCache(ctx context.Context, opts *rd.RedisCloserOptions) (*responsecaching.DeferredStore, error) {
	// Building a client from a cancelled context parses the urls and gives up
	// before connecting, which is what tells a configuration that is wrong from a
	// redis that is not there.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	checked := *opts
	checked.Context = cancelled
	client, err := rd.NewRedisCloser(&checked)
	if client == nil {
		return nil, fmt.Errorf("failed to create redis client for response cache: %w", err)
	}
	if closeErr := client.Close(); closeErr != nil {
		r.logger.Error("failed to close redis client after checking the response cache configuration", zap.Error(closeErr))
	}

	prefix := r.responseCacheConfig.KeyPrefix
	store := responsecaching.NewDeferredStore(r.logger, func(ctx context.Context) (responsecaching.Store, error) {
		attempt := *opts
		attempt.Context = ctx
		client, err := rd.NewRedisCloser(&attempt)
		if err != nil {
			if client != nil {
				_ = client.Close()
			}
			return nil, err
		}

		cache, err := rediscache.NewRedisCache(ctx, client, prefix)
		if err != nil {
			_ = client.Close()
			return nil, err
		}
		return cache, nil
	})

	select {
	case <-store.FirstAttempt():
	case <-ctx.Done():
	}
	select {
	case <-store.Connected():
	default:
		r.logger.Error(
			"Response cache could not connect to redis, serving from the subgraphs until it does",
			zap.String("storage_provider_id", r.responseCacheConfig.Storage.ProviderID),
		)
	}

	return store, nil
}

// startMCPServer initializes and starts the MCP servers if enabled. All servers
// share one listener. Each server has its own path.
func (r *Router) startMCPServer(ctx context.Context) error {
	if !r.mcp.Enabled {
		return nil
	}

	var corsCfg cors.Config
	if r.corsOptions != nil {
		corsCfg = *r.corsOptions
	}
	host := mcpserver.NewHost(r.mcp.Server.ListenAddr, corsCfg, r.logger)

	// Build and mount all servers before the listener starts, so that an
	// invalid config stops the router before it serves a request.
	servers := r.mcp.ServersByPath()
	if len(servers) == 0 {
		return errors.New("mcp.servers_only is set, but mcp.servers has no entries")
	}
	for _, path := range slices.Sorted(maps.Keys(servers)) {
		mcpss, err := r.buildMCPServer(ctx, path, servers[path])
		if err != nil {
			// Stop the background work of the servers that are already built.
			// The listener is not started, so Stop cannot fail.
			_ = host.Stop(ctx)
			return fmt.Errorf("mcp server on path %q: %w", path, err)
		}
		host.Mount(mcpss)
	}

	host.Start()

	r.mcpHost = host
	return nil
}

// buildMCPServer creates the MCP server on path with its own operations.
func (r *Router) buildMCPServer(ctx context.Context, path string, cfg config.MCPConfiguration) (*mcpserver.GraphQLSchemaServer, error) {
	logger := r.logger.With(
		zap.String("mcp_path", path),
		zap.String("storage_provider_id", cfg.Storage.ProviderID),
	)

	var operationsDir string
	var manifestStore *operationmanifest.Store

	if cfg.Storage.ObjectPath != "" {
		var err error
		manifestStore, err = r.buildMCPManifestStore(ctx, cfg.Storage, logger)
		if err != nil {
			return nil, err
		}
	} else if cfg.Storage.ProviderID != "" {
		// If storage provider ID is set, resolve it to a directory path
		provider, ok := r.providerRegistry.FileSystem(cfg.Storage.ProviderID)
		if !ok {
			return nil, fmt.Errorf("storage provider with id '%s' for mcp server not found", cfg.Storage.ProviderID)
		}
		logger.Debug("Found file_system storage provider for MCP",
			zap.String("id", provider.ID),
			zap.String("path", provider.Path))
		operationsDir = provider.Path
	}

	// Initialize the MCP server with the resolved operations directory
	mcpOpts := []func(*mcpserver.Options){
		mcpserver.WithGraphName(cfg.GraphName),
		mcpserver.WithPath(path),
		mcpserver.WithOperationsDir(operationsDir),
		mcpserver.WithLogger(logger),
		mcpserver.WithExcludeMutations(cfg.ExcludeMutations),
		mcpserver.WithEnableArbitraryOperations(cfg.EnableArbitraryOperations),
		mcpserver.WithExposeSchema(cfg.ExposeSchema),
		mcpserver.WithOmitToolNamePrefix(cfg.OmitToolNamePrefix),
		mcpserver.WithOmitToolTitlePrefix(cfg.OmitToolTitlePrefix),
		mcpserver.WithOutputSchemaEnabled(cfg.OutputSchema.Enabled),
		mcpserver.WithStateless(cfg.Session.Stateless),
		mcpserver.WithInstructions(cfg.Server.Discover.Instructions),
		mcpserver.WithServerVersion(cmp.Or(cfg.Server.Version, Version)),
		mcpserver.WithServerTitle(cfg.Server.Title),
		mcpserver.WithServerDescription(cfg.Server.Description),
	}
	if r.promptToQueryClient != nil {
		mcpOpts = append(mcpOpts, mcpserver.WithPromptToQueryClient(r.promptToQueryClient))
	}

	if manifestStore != nil {
		mcpOpts = append(mcpOpts, mcpserver.WithManifestOperations(manifestStore.AllOperations))
	}

	// Add OAuth configuration if enabled
	if cfg.OAuth.Enabled {
		mcpOpts = append(mcpOpts, mcpserver.WithOAuth(&cfg.OAuth))

		if cfg.Server.BaseURL != "" {
			mcpOpts = append(mcpOpts, mcpserver.WithServerBaseURL(cfg.Server.BaseURL))
		}
	}

	if cfg.ResourceDocumentation != "" {
		mcpOpts = append(mcpOpts, mcpserver.WithResourceDocumentation(cfg.ResourceDocumentation))
	}

	mcpss, err := mcpserver.NewGraphQLSchemaServer(
		ctx,
		cmp.Or(cfg.RouterURL, r.graphqlEndpointURL),
		mcpOpts...,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp server: %w", err)
	}

	if manifestStore != nil {
		// Rebuild the tools when the poller loads a new manifest. The loop ends
		// when the server is closed, also when a later server fails to build.
		serverCtx := mcpss.Context()
		manifestUpdates := manifestStore.Subscribe(serverCtx)
		go func() {
			for {
				select {
				case <-serverCtx.Done():
					return
				case <-manifestUpdates:
					mcpss.ManifestUpdated()
				}
			}
		}()
	}

	return mcpss, nil
}

// buildMCPManifestStore fetches the MCP operation manifest of one server from its storage
// provider and sets up the poller that reloads it.
func (r *Router) buildMCPManifestStore(ctx context.Context, cfg config.MCPStorageConfig, logger *zap.Logger) (*operationmanifest.Store, error) {
	var loader operationmanifest.Loader
	var err error
	if provider, ok := r.providerRegistry.FileSystem(cfg.ProviderID); ok {
		loader = operationmanifest.NewFileLoader(provider.Path, cfg.ObjectPath)
	} else if provider, ok := r.providerRegistry.S3(cfg.ProviderID); ok {
		loader, err = operationmanifest.NewS3Loader(provider, cfg.ObjectPath)
	} else {
		return nil, fmt.Errorf("storage provider %q for mcp manifest not found or not a file_system or s3 provider", cfg.ProviderID)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp manifest loader: %w", err)
	}

	store := operationmanifest.NewStore(logger)
	poller := operationmanifest.NewPoller(
		loader,
		store,
		cfg.PollInterval,
		cfg.PollInterval/2,
		logger,
	)

	if err := poller.FetchInitial(ctx); err != nil {
		return nil, fmt.Errorf("failed to fetch initial mcp manifest from storage provider %q: %w", cfg.ProviderID, err)
	}

	logger.Info(
		"Loaded MCP manifest from storage provider",
		zap.String("provider_id", cfg.ProviderID),
		zap.String("object_path", cfg.ObjectPath),
		zap.String("revision", store.Revision()),
		zap.Int("operation_count", store.OperationCount()),
	)

	r.mcpManifestPollers = append(r.mcpManifestPollers, poller)
	return store, nil
}

// buildClients initializes the storage clients for persisted operations and router config.
func (r *Router) buildClients(ctx context.Context) error {
	registry := r.providerRegistry

	pClient, err := r.buildPersistedOpsClient(registry)
	if err != nil {
		return err
	}

	apqStore, err := r.buildAPQStore(registry)
	if err != nil {
		return err
	}

	pqlStore, err := r.buildManifestStore(ctx, registry)
	if err != nil {
		return err
	}

	if pqlStore != nil {
		// Manifest is authoritative — individual operation fetches are not needed.
		pClient = nil
	}

	if pClient != nil || apqStore != nil || pqlStore != nil {
		// For backwards compatibility with cdn config field
		cacheSize := r.persistedOperationsConfig.Cache.Size.Uint64()
		if cacheSize <= 0 {
			cacheSize = r.cdnConfig.CacheSize.Uint64()
		}

		if r.backwardsCompatibility.PersistedOperations.AllowMismatchedSHA256IDs {
			r.logger.Warn("allow_mismatched_sha256_ids is enabled: requests for persisted operations whose SHA256 ID doesn't match their body may run a different operation")
		}

		c, err := persistedoperation.NewClient(&persistedoperation.Options{
			CacheSize:      cacheSize,
			Logger:         r.logger,
			ProviderClient: pClient,
			APQStore:       apqStore,
			PQLStore:       pqlStore,

			AllowMismatchedSHA256IDs: r.backwardsCompatibility.PersistedOperations.AllowMismatchedSHA256IDs,
		})
		if err != nil {
			return err
		}

		r.persistedOperationClient = c
	}

	return r.buildConfigPoller(registry)
}

// buildPersistedOpsClient creates the storage client for persisted operations.
func (r *Router) buildPersistedOpsClient(registry *ProviderRegistry) (persistedoperation.StorageClient, error) {
	if r.persistedOperationsConfig.Disabled {
		return nil, nil
	}

	providerID := r.persistedOperationsConfig.Storage.ProviderID

	if provider, ok := registry.CDN(providerID); ok {
		if r.graphApiToken == "" {
			return nil, errors.New("graph token is required to fetch persisted operations from CDN")
		}

		c, err := cdn.NewClient(provider.URL, r.graphApiToken, cdn.Options{
			Logger: r.logger,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create CDN client: %w", err)
		}

		r.logger.Info(
			"Use CDN as storage provider for persisted operations",
			zap.String("provider_id", provider.ID),
		)
		return c, nil
	}

	if provider, ok := registry.S3(providerID); ok {
		c, err := s3.NewClient(provider.Endpoint, &s3.Options{
			AccessKeyID:      provider.AccessKey,
			SecretAccessKey:  provider.SecretKey,
			Region:           provider.Region,
			UseSSL:           provider.Secure,
			BucketName:       provider.Bucket,
			ObjectPathPrefix: r.persistedOperationsConfig.Storage.ObjectPrefix,
			TraceProvider:    r.tracerProvider,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create S3 client: %w", err)
		}

		r.logger.Info(
			"Use S3 as storage provider for persisted operations",
			zap.String("provider_id", provider.ID),
		)
		return c, nil
	}

	if provider, ok := registry.FileSystem(providerID); ok {
		c, err := fs.NewClient(provider.Path, &fs.Options{
			ObjectPathPrefix: r.persistedOperationsConfig.Storage.ObjectPrefix,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create filesystem client: %w", err)
		}

		r.logger.Info(
			"Use file system as storage provider for persisted operations",
			zap.String("provider_id", provider.ID),
		)
		return c, nil
	}

	if r.graphApiToken != "" {
		if providerID != "" {
			return nil, fmt.Errorf("unknown storage provider id '%s' for persisted operations", providerID)
		}

		c, err := cdn.NewClient(r.cdnConfig.URL, r.graphApiToken, cdn.Options{
			Logger: r.logger,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create CDN client: %w", err)
		}

		r.logger.Debug(
			"Default to Cosmo CDN as persisted operations provider",
			zap.String("url", r.cdnConfig.URL),
		)
		return c, nil
	}

	return nil, nil
}

// buildAPQStore creates the automatic persisted queries store.
func (r *Router) buildAPQStore(registry *ProviderRegistry) (apq.Store, error) {
	if !r.automaticPersistedQueriesConfig.Enabled {
		return nil, nil
	}

	ttl := time.Duration(r.automaticPersistedQueriesConfig.Cache.TTL) * time.Second
	if provider, ok := registry.Redis(r.automaticPersistedQueriesConfig.Storage.ProviderID); ok {
		store, err := apq.NewRedisStore(&apq.RedisOptions{
			Logger:        r.logger,
			StorageConfig: &provider,
			Prefix:        r.automaticPersistedQueriesConfig.Storage.ObjectPrefix,
			TTL:           ttl,
		})
		if err != nil {
			return nil, err
		}
		r.logger.Info(
			"Use redis as storage provider for automatic persisted operations",
			zap.String("provider_id", provider.ID),
		)
		return store, nil
	}

	return apq.NewMemoryStore(
		int64(r.automaticPersistedQueriesConfig.Cache.Size.Uint64()),
		ttl,
	)
}

// buildManifestStore sets up the PQL manifest store and its background poller.
func (r *Router) buildManifestStore(ctx context.Context, registry *ProviderRegistry) (*operationmanifest.Store, error) {
	if !r.persistedOperationsConfig.Manifest.Enabled || r.persistedOperationsConfig.Disabled {
		return nil, nil
	}

	storageProviderID := r.persistedOperationsConfig.Storage.ProviderID

	objectPath := path.Join(r.persistedOperationsConfig.Storage.ObjectPrefix, r.persistedOperationsConfig.Manifest.FileName)

	// With no storage provider, fetch the manifest from the Cosmo CDN.
	var loader operationmanifest.Loader
	var err error
	if storageProviderID == "" {
		if r.graphApiToken == "" {
			return nil, errors.New("graph token is required for PQL manifest")
		}
		loader, err = operationmanifest.NewCDNLoader(r.cdnConfig.URL, r.graphApiToken, r.logger)
	} else if provider, ok := registry.CDN(storageProviderID); ok {
		loader, err = operationmanifest.NewCDNLoader(provider.URL, r.graphApiToken, r.logger)
	} else if provider, ok := registry.S3(storageProviderID); ok {
		loader, err = operationmanifest.NewS3Loader(provider, objectPath)
	} else if provider, ok := registry.FileSystem(storageProviderID); ok {
		loader = operationmanifest.NewFileLoader(provider.Path, objectPath)
	} else {
		return nil, fmt.Errorf("unknown storage provider id %q for PQL manifest", storageProviderID)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create PQL manifest loader: %w", err)
	}

	pqlStore := operationmanifest.NewStore(r.logger)
	poller := operationmanifest.NewPoller(
		loader,
		pqlStore,
		r.persistedOperationsConfig.Manifest.PollInterval,
		r.persistedOperationsConfig.Manifest.PollJitter,
		r.logger,
	)

	if err := poller.FetchInitial(ctx); err != nil {
		return nil, fmt.Errorf("failed to fetch initial PQL manifest: %w", err)
	}

	r.logger.Info(
		"Loaded PQL manifest",
		zap.String("provider_id", storageProviderID),
		zap.String("revision", pqlStore.Revision()),
		zap.Int("operation_count", pqlStore.OperationCount()),
	)

	r.pqlPoller = poller
	return pqlStore, nil
}

// buildConfigPoller initializes the execution config poller.
func (r *Router) buildConfigPoller(registry *ProviderRegistry) error {
	configPoller, err := InitializeConfigPoller(r, registry)
	if err != nil {
		return err
	}
	if configPoller != nil {
		r.configPoller = *configPoller
	}
	return nil
}

// Start starts the router. It does block until the router has been initialized. After that the server is listening
// on a separate goroutine. The server can be shutdown with Router.Shutdown(). Not safe for concurrent use.
// During initialization, the router will register itself with the control plane and poll the config from the CDN
// if the user opted in to connect to Cosmo Cloud.
func (r *Router) Start(ctx context.Context) error {
	if r.shutdown.Load() {
		return fmt.Errorf("router is shutdown. Create a new instance with router.NewRouter()")
	}

	if err := r.bootstrap(ctx); err != nil {
		return fmt.Errorf("failed to bootstrap router: %w", err)
	}

	r.configureUsageTracking(ctx)

	r.trackRouterConfigUsage()

	var err error
	r.httpServer, err = newServer(&httpServerOptions{
		addr:               r.listenAddr,
		logger:             r.logger,
		tlsServerConfig:    r.tls.compiledServerConfig,
		healthcheck:        r.healthcheck,
		baseURL:            r.baseURL,
		maxHeaderBytes:     int(r.routerTrafficConfig.MaxHeaderBytes.Uint64()),
		readTimeout:        r.routerTrafficConfig.RequestReadTimeout,
		readHeaderTimeout:  r.routerTrafficConfig.RequestHeaderReadTimeout,
		idleTimeout:        r.routerTrafficConfig.IdleTimeout,
		writeTimeout:       r.routerTrafficConfig.WriteTimeout,
		livenessCheckPath:  r.livenessCheckPath,
		readinessCheckPath: r.readinessCheckPath,
		healthCheckPath:    r.healthCheckPath,
	})
	if err != nil {
		return fmt.Errorf("failed to create server: %w", err)
	}

	if err := r.watchTLSCertificates(ctx); err != nil {
		return err
	}

	if r.reloadPersistentState == nil {
		// This is only applicable for tests since we do not call here via the supervisor
		r.reloadPersistentState = NewReloadPersistentState(r.logger)
	}

	r.reloadPersistentState.UpdateReloadPersistentState(&r.Config)

	if r.engineExecutionConfiguration.EnableRequestTracing {
		if r.developmentMode && r.graphApiToken == "" {
			r.logger.Warn("Advanced Request Tracing (ART) is enabled in development mode but requires a graph token to work in production. For more information see https://cosmo-docs.wundergraph.com/router/advanced-request-tracing-art")
		}
		if r.engineExecutionConfiguration.ForceUnauthenticatedRequestTracing {
			r.logger.Warn("Advanced Request Tracing (ART) is enabled for unauthenticated requests. This exposes internal subgraph URLs, request and response payloads, propagated headers, and query plans to any client that can reach the router. For more information see https://cosmo-docs.wundergraph.com/router/advanced-request-tracing-art")
		}
	}

	// Start the server with the static config without polling
	if r.staticExecutionConfig != nil {
		return r.startWithStaticExecutionConfig(ctx)
	}

	// when no static config is provided and no poller is configured, we can't start the server
	if r.configPoller == nil {
		return fmt.Errorf("execution config fetcher not provided. Please provide a static execution config instead")
	}

	cfg, err := r.configPoller.GetRouterConfig(ctx)
	if err != nil {
		return fmt.Errorf("failed to get initial execution config: %w", err)
	}

	r.trackExecutionConfigUsage(cfg.Config, false)

	if err := r.listenAndServe(); err != nil {
		r.logger.Error("Failed to start server with initial config", zap.Error(err))
		return err
	}

	if err := r.newServer(ctx, cfg); err != nil {
		return err
	}

	r.startManifestPollers(ctx)

	if r.playgroundConfig.Enabled {
		r.logger.Info(
			"GraphQL endpoint",
			zap.String("method", http.MethodPost),
			zap.String("url", r.graphqlEndpointURL),
		)
	}

	/**
	 * Server logging after features has been initialized / disabled
	 */

	if r.localhostFallbackInsideDocker && docker.Inside() {
		r.logger.Info("localhost fallback enabled, connections that fail to connect to localhost will be retried using host.docker.internal")
	}

	if r.redisClient != nil {
		r.logger.Info(
			"Rate limiting enabled",
			zap.Int("rate", r.rateLimit.SimpleStrategy.Rate),
			zap.Int("burst", r.rateLimit.SimpleStrategy.Burst),
			zap.Duration("duration", r.rateLimit.SimpleStrategy.Period),
			zap.Bool("rejectExceeding", r.rateLimit.SimpleStrategy.RejectExceedingRequests),
		)
	}

	r.configPoller.Subscribe(ctx, func(response *routerconfig.Response) error {
		if r.shutdown.Load() {
			r.logger.Warn("Router is in shutdown state. Skipping config update")
			return nil
		}

		r.trackExecutionConfigUsage(response.Config, false)

		if err := r.newServer(ctx, response); err != nil {
			return err
		}

		return nil
	})

	// Mark the server as ready
	r.httpServer.healthcheck.SetReady(true)

	r.logger.Info(
		"Server initialized and ready to serve requests",
		zap.String("listen_addr", r.listenAddr),
		zap.Bool("playground", r.playgroundConfig.Enabled),
		zap.Bool("introspection", r.introspection),
		zap.String("config_version", cfg.Config.GetVersion()),
	)

	return nil
}

func (r *Router) startWithStaticExecutionConfig(ctx context.Context) error {
	r.trackExecutionConfigUsage(r.staticExecutionConfig, true)

	if err := r.listenAndServe(); err != nil {
		return err
	}

	if err := r.newServer(ctx, &routerconfig.Response{Config: r.staticExecutionConfig}); err != nil {
		return err
	}

	r.startManifestPollers(ctx)

	var (
		w          watcher.WatcherFunc
		watcherErr error
		ll         *zap.Logger
		path       string
	)

	if r.executionConfig != nil && r.executionConfig.Watch {
		ll = r.logger.With(zap.String("watcher_label", "execution_config"))
		path = r.executionConfig.Path

		if w, watcherErr = r.buildExecutionConfigWatcher(ctx, ll); watcherErr != nil {
			return fmt.Errorf("failed to create execution config watcher: %w", watcherErr)
		}
	}

	if r.manifestConfig != nil && r.manifestConfig.Watch {
		ll = r.logger.With(zap.String("watcher_label", "manifest_config"))
		path = r.manifestConfig.Path

		if w, watcherErr = r.buildManifestConfigWatcher(ctx, ll); watcherErr != nil {
			return fmt.Errorf("failed to create manifest config watcher: %w", watcherErr)
		}
	}

	r.httpServer.healthcheck.SetReady(true)

	r.logger.Info(
		"Server initialized and ready to serve requests",
		zap.String("listen_addr", r.listenAddr),
		zap.Bool("playground", r.playgroundConfig.Enabled),
		zap.Bool("introspection", r.introspection),
		zap.String("config_version", r.staticExecutionConfig.Version),
	)

	if w != nil {
		go func() {
			if err := w(ctx); err != nil {
				if !errors.Is(err, context.Canceled) {
					ll.Error("Error watching execution config", zap.Error(err))
				} else {
					ll.Debug("Watcher context cancelled, shutting down")
				}
			}
		}()

		r.logger.Info(
			"Watching config file for changes. Router will hot-reload automatically without downtime",
			zap.String("path", path),
		)

		return nil
	}

	r.logger.Info("Static execution config provided. Polling and watching is disabled. Updating execution config is only possible by restarting the router")

	return nil
}

func (r *Router) buildExecutionConfigWatcher(ctx context.Context, ll *zap.Logger) (watcher.WatcherFunc, error) {
	w, err := watcher.New(watcher.Options{
		Logger:   ll,
		Paths:    []string{r.executionConfig.Path},
		Interval: r.executionConfig.WatchInterval,
		Callback: func() {
			if r.shutdown.Load() {
				ll.Warn("Router is in shutdown state. Skipping config update")
				return
			}

			data, err := os.ReadFile(r.executionConfig.Path)
			if err != nil {
				ll.Error("Failed to read config file", zap.Error(err))
				return
			}

			ll.Info("Config file changed. Updating server with new config", zap.String("path", r.executionConfig.Path))

			cfg, err := execution_config.UnmarshalConfig(data)
			if err != nil {
				ll.Error("Failed to unmarshal config file", zap.Error(err))
				return
			}

			if err := r.newServer(ctx, &routerconfig.Response{Config: cfg}); err != nil {
				ll.Error("Failed to update server with new config", zap.Error(err))
				return
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create watcher: %w", err)
	}

	return w, nil
}

func (r *Router) buildManifestConfigWatcher(ctx context.Context, ll *zap.Logger) (watcher.WatcherFunc, error) {
	w, err := watcher.New(watcher.Options{
		Logger:   ll,
		Paths:    []string{filepath.Join(r.manifestConfig.Path, "mapper.json")},
		Interval: r.manifestConfig.WatchInterval,
		Callback: func() {
			if r.shutdown.Load() {
				ll.Warn("Router is in shutdown state. Skipping config update")
				return
			}

			cfg, err := routerconfig.AssembleStaticExecutionConfigFromManifest(
				r.manifestConfig.Path, routerconfig.AssembleConfigRules{
					SkipMissingFeatureFlags: r.manifestConfig.SkipMissingFeatureFlags,
					IgnoredFeatureFlags:     r.manifestConfig.IgnoredFeatureFlags,
				},
			)
			if err != nil {
				ll.Error("Failed to assemble static execution config from manifest", zap.Error(err))
				return
			}

			ll.Info("Manifest config changed. Updating server with new config", zap.String("path", r.manifestConfig.Path))

			if err := r.newServer(ctx, &routerconfig.Response{Config: cfg}); err != nil {
				ll.Error("Failed to update server with new config", zap.Error(err))
				return
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create watcher: %w", err)
	}

	return w, nil
}

type UsageTrackerNoOp struct{}

func (u *UsageTrackerNoOp) TrackExecutionConfigUsage(_ map[string]any) {}

func (u *UsageTrackerNoOp) TrackRouterConfigUsage(_ map[string]any) {}

func (u *UsageTrackerNoOp) Close() {}

func (u *UsageTrackerNoOp) TrackUptime(_ context.Context) {}

func (r *Router) configureUsageTracking(ctx context.Context) {
	r.usage = &UsageTrackerNoOp{}
	if r.disableUsageTracking {
		r.logger.Debug("Usage tracking is disabled by the configuration")
		return
	}
	if os.Getenv("COSMO_TELEMETRY_DISABLED") == "true" || os.Getenv("DO_NOT_TRACK") == "1" {
		r.logger.Debug("Usage tracking is disabled by the environment variable")
		return
	}
	cfg := track.UsageTrackerConfig{
		GraphApiToken: r.graphApiToken,
		Version:       Version,
		Commit:        Commit,
		Date:          Date,
		InstanceID:    r.instanceID,
		ClusterName:   r.clusterName,
	}
	usageTracker, err := track.NewUsageTracker(r.logger, cfg)
	if err != nil {
		r.logger.Info("Failed to start usage tracking", zap.Error(err))
		return
	}
	r.usage = usageTracker
	go r.usage.TrackUptime(ctx)
}

func (r *Router) trackRouterConfigUsage() {
	r.usage.TrackRouterConfigUsage(r.Usage())
}

type concSafeErrorJoiner struct {
	errs []error
	mu   sync.Mutex
}

func (e *concSafeErrorJoiner) Append(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.errs = append(e.errs, err)
}

func (e *concSafeErrorJoiner) ErrOrNil() error {
	return errors.Join(e.errs...)
}

// drain makes the router's HTTP server answer every response with "Connection: close" and blocks
// until its client connections are closed, period has elapsed or ctx is done. It is a no-op when
// the HTTP server is not running.
func (r *Router) drain(ctx context.Context, period time.Duration) {
	if r.httpServer != nil {
		r.httpServer.drain(ctx, period)
	}
}

// Shutdown gracefully shuts down the router. It blocks until the server is shutdown.
// If the router is already shutdown, the method returns immediately without error.
func (r *Router) Shutdown(ctx context.Context) error {
	var err concSafeErrorJoiner

	if !r.shutdown.CompareAndSwap(false, true) {
		return nil
	}

	// Respect grace period
	if r.routerGracePeriod > 0 {
		ctxWithTimer, cancel := context.WithTimeout(ctx, r.routerGracePeriod)
		defer cancel()

		ctx = ctxWithTimer
	}

	if r.httpServer != nil {
		if subErr := r.httpServer.Shutdown(ctx); subErr != nil {
			if errors.Is(subErr, context.DeadlineExceeded) {
				r.logger.Warn(
					"Shutdown deadline exceeded. Router took too long to shutdown. Consider increasing the grace period",
					zap.Duration("grace_period", r.routerGracePeriod),
				)
			}
			err.Append(fmt.Errorf("failed to shutdown router: %w", subErr))
		}
	}

	if r.responseCacheInvalidationServer != nil {
		if subErr := r.responseCacheInvalidationServer.Shutdown(ctx); subErr != nil {
			err.Append(fmt.Errorf("failed to shutdown response cache invalidation server: %w", subErr))
		}
	}

	if subErr := r.shutdownConnectionMetrics(ctx); subErr != nil {
		err.Append(fmt.Errorf("failed to shutdown connection metrics: %w", subErr))
	}

	var wg sync.WaitGroup

	if r.prometheusServer != nil {
		wg.Go(func() {
			if subErr := r.prometheusServer.Close(); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown prometheus server: %w", subErr))
			}
		})
	}

	if r.mcpHost != nil {
		wg.Go(func() {
			if subErr := r.mcpHost.Stop(ctx); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown mcp server: %w", subErr))
			}
		})
	}

	if r.connectRPCServer != nil {
		wg.Go(func() {
			if subErr := r.connectRPCServer.Stop(ctx); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown connect_rpc server: %w", subErr))
			}
		})
	}

	if r.tracerProvider != nil {
		wg.Go(func() {
			if subErr := r.tracerProvider.Shutdown(ctx); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown tracer: %w", subErr))
			}
		})
	}

	if r.gqlMetricsExporter != nil {
		wg.Go(func() {
			if subErr := r.gqlMetricsExporter.Shutdown(ctx); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown graphql metrics exporter: %w", subErr))
			}
		})
	}

	if r.promMeterProvider != nil {
		wg.Go(func() {
			if subErr := r.promMeterProvider.Shutdown(ctx); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown prometheus meter provider: %w", subErr))
			}
		})
	}

	if r.otlpMeterProvider != nil {
		wg.Go(func() {
			if subErr := r.otlpMeterProvider.Shutdown(ctx); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown OTLP meter provider: %w", subErr))
			}
		})
	}

	if r.pyroscopeProfiler != nil {
		wg.Go(func() {
			if subErr := r.pyroscopeProfiler.Stop(); subErr != nil {
				err.Append(fmt.Errorf("failed to shutdown pyroscope profiler: %w", subErr))
			}
		})
	}

	if r.redisClient != nil {
		wg.Go(func() {
			if closeErr := r.redisClient.Close(); closeErr != nil {
				err.Append(fmt.Errorf("failed to close redis client: %w", closeErr))
			}
		})
	}

	if r.responseCache != nil {
		wg.Go(func() {
			if closeErr := r.responseCache.Close(); closeErr != nil {
				err.Append(fmt.Errorf("failed to close response cache: %w", closeErr))
			}
		})
	}

	wg.Go(func() {
		for _, module := range r.modules {
			if cleaner, ok := module.(Cleaner); ok {
				if subErr := cleaner.Cleanup(); subErr != nil {
					err.Append(fmt.Errorf("failed to clean module %s: %w", module.Module().ID, subErr))
				}
			}
		}
	})

	// Shutdown the CDN operation client and free up resources
	if r.persistedOperationClient != nil {
		if closeErr := r.persistedOperationClient.Close(); closeErr != nil {
			err.Append(fmt.Errorf("failed to close persisted operation client: %w", closeErr))
		}
	}

	r.usage.Close()

	wg.Wait()

	return err.ErrOrNil()
}

func WithEngineStats(stats statistics.EngineStatistics) Option {
	return func(r *Router) {
		r.EngineStats = stats
	}
}

func WithListenerAddr(addr string) Option {
	return func(r *Router) {
		r.listenAddr = addr
	}
}

func WithLogger(logger *zap.Logger) Option {
	return func(r *Router) {
		r.logger = logger
	}
}

func WithPlayground(enable bool) Option {
	return func(r *Router) {
		r.playground = enable
	}
}

func WithIntrospection(enable bool, config config.IntrospectionConfiguration) Option {
	return func(r *Router) {
		r.introspection = enable
		r.introspectionConfig = config
	}
}

func WithQueryPlans(enabled bool) Option {
	return func(r *Router) {
		r.queryPlansEnabled = enabled
	}
}

func WithTracing(cfg *rtrace.Config) Option {
	return func(r *Router) {
		r.traceConfig = cfg
	}
}

func WithCors(corsOpts *cors.Config) Option {
	return func(r *Router) {
		r.corsOptions = corsOpts
	}
}

// WithSubscriptionHeartbeatInterval sets the interval for the engine to send heartbeats for multipart subscriptions.
func WithSubscriptionHeartbeatInterval(interval time.Duration) Option {
	return func(r *Router) {
		r.subscriptionHeartbeatInterval = interval
	}
}

// WithGraphQLPath sets the path where the GraphQL endpoint is served.
func WithGraphQLPath(p string) Option {
	return func(r *Router) {
		r.graphqlPath = p
	}
}

// WithGraphQLWebURL sets the URL to the GraphQL endpoint used by the GraphQL Playground.
// This is useful when the path differs from the actual GraphQL endpoint e.g. when the router is behind a reverse proxy.
// If not set, the GraphQL Playground uses the same URL as the GraphQL endpoint.
func WithGraphQLWebURL(p string) Option {
	return func(r *Router) {
		r.graphqlWebURL = p
	}
}

// WithPlaygroundPath sets the path where the GraphQL Playground is served.
func WithPlaygroundPath(p string) Option {
	return func(r *Router) {
		r.playgroundPath = p
	}
}

// WithPlaygroundConfig sets the path where the GraphQL Playground is served.
func WithPlaygroundConfig(c config.PlaygroundConfig) Option {
	return func(r *Router) {
		r.playgroundConfig = c
	}
}

// WithConfigPoller sets the poller client to fetch the router config. If not set, WithConfigPollerConfig should be set.
func WithConfigPoller(cf configpoller.ConfigPoller) Option {
	return func(r *Router) {
		r.configPoller = cf
	}
}

// WithSelfRegistration sets the self registration client to register the router with the control plane.
func WithSelfRegistration(sr selfregister.SelfRegister) Option {
	return func(r *Router) {
		r.selfRegister = sr
	}
}

// WithPromptToQueryClient sets the control-plane client used by the MCP generate_query tool.
func WithPromptToQueryClient(client mcpserver.PromptToQueryClient) Option {
	return func(r *Router) {
		r.promptToQueryClient = client
	}
}

// WithGracePeriod sets the grace period for the router to shutdown.
func WithGracePeriod(timeout time.Duration) Option {
	return func(r *Router) {
		r.routerGracePeriod = timeout
	}
}

// WithMetrics sets the metrics configuration for the router.
func WithMetrics(cfg *rmetric.Config) Option {
	return func(r *Router) {
		r.metricConfig = cfg
	}
}

func WithPyroscope(cfg config.Pyroscope) Option {
	return func(r *Router) {
		r.pyroscopeConfig = &cfg
	}
}

// CorsDefaultOptions returns the default CORS options for the rs/cors package.
func CorsDefaultOptions() *cors.Config {
	return &cors.Config{
		Enabled:      true,
		AllowOrigins: []string{"*"},
		AllowMethods: []string{
			http.MethodHead,
			http.MethodGet,
			http.MethodPost,
		},
		AllowHeaders:     []string{},
		ExposeHeaders:    []string{},
		AllowCredentials: false,
	}
}

func WithGraphApiToken(token string) Option {
	return func(r *Router) {
		r.graphApiToken = token
	}
}

func WithModulesConfig(config map[string]any) Option {
	return func(r *Router) {
		r.modulesConfig = config
	}
}

func WithExecutionConfig(cfg *ExecutionConfig) Option {
	return func(r *Router) {
		r.executionConfig = cfg
	}
}

func WithManifestConfig(cfg *ManifestConfig) Option {
	return func(r *Router) {
		r.manifestConfig = cfg
	}
}

// WithStaticExecutionConfig sets the static execution config. This disables polling and file watching.
func WithStaticExecutionConfig(cfg *nodev1.RouterConfig) Option {
	return func(r *Router) {
		r.staticExecutionConfig = cfg
	}
}

// WithAwsLambdaRuntime enables the AWS Lambda behaviour.
// This flushes all telemetry data synchronously after the request is handled.
func WithAwsLambdaRuntime() Option {
	return func(r *Router) {
		r.awsLambda = true
	}
}

func WithHealthCheckPath(path string) Option {
	return func(r *Router) {
		r.healthCheckPath = path
	}
}

func WithHealthChecks(healthChecks health.Checker) Option {
	return func(r *Router) {
		r.healthcheck = healthChecks
	}
}

func WithProxy(proxy ProxyFunc) Option {
	return func(r *Router) {
		r.proxy = proxy
	}
}

func WithReadinessCheckPath(path string) Option {
	return func(r *Router) {
		r.readinessCheckPath = path
	}
}

func WithLivenessCheckPath(path string) Option {
	return func(r *Router) {
		r.livenessCheckPath = path
	}
}

// WithCDN sets the configuration for the CDN client
func WithCDN(cfg config.CDNConfiguration) Option {
	return func(r *Router) {
		r.cdnConfig = cfg
	}
}

// WithEvents sets the configuration for the events client
func WithEvents(cfg config.EventsConfiguration) Option {
	return func(r *Router) {
		r.eventsConfig = cfg
	}
}

func WithHeaderRules(headers config.HeaderRules) Option {
	return func(r *Router) {
		r.headerRules = &headers
	}
}

func WithCacheControlPolicy(cfg config.CacheControlPolicy) Option {
	return func(r *Router) {
		r.cacheControlPolicy = cfg
	}
}

func WithOverrideRoutingURL(overrideRoutingURL config.OverrideRoutingURLConfiguration) Option {
	return func(r *Router) {
		r.overrideRoutingURLConfiguration = overrideRoutingURL
	}
}

func WithOverrides(overrides config.OverridesConfiguration) Option {
	return func(r *Router) {
		r.overrides = overrides
	}
}

func WithSecurityConfig(cfg config.SecurityConfiguration) Option {
	return func(r *Router) {
		r.securityConfiguration = cfg
	}
}

func WithEngineExecutionConfig(cfg config.EngineExecutionConfiguration) Option {
	return func(r *Router) {
		r.engineExecutionConfiguration = cfg
	}
}

func WithCustomModules(modules ...Module) Option {
	return func(r *Router) {
		r.customModules = modules
	}
}

func WithSubgraphTransportOptions(opts *SubgraphTransportOptions) Option {
	return func(r *Router) {
		r.subgraphTransportOptions = opts
	}
}

func WithSubgraphCircuitBreakerOptions(opts *SubgraphCircuitBreakerOptions) Option {
	return func(r *Router) {
		r.subgraphCircuitBreakerOptions = opts
	}
}

func WithSubgraphRetryOptions(
	enabled bool,
	algorithm string,
	maxRetryCount int,
	retryMaxDuration, retryInterval time.Duration,
	expression string,
	onRetryFunc retrytransport.OnRetryFunc,
) Option {
	return func(r *Router) {
		r.retryOptions = retrytransport.RetryOptions{
			Enabled:       enabled,
			Algorithm:     algorithm,
			MaxRetryCount: maxRetryCount,
			MaxDuration:   retryMaxDuration,
			Interval:      retryInterval,
			Expression:    expression,

			// Test case overrides
			OnRetry: onRetryFunc,
		}
	}
}

func WithRouterTrafficConfig(cfg *config.RouterTrafficConfiguration) Option {
	return func(r *Router) {
		r.routerTrafficConfig = cfg
	}
}

func WithFileUploadConfig(cfg *config.FileUpload) Option {
	return func(r *Router) {
		r.fileUploadConfig = cfg
	}
}

func WithAccessController(controller *AccessController) Option {
	return func(r *Router) {
		r.accessController = controller
	}
}

func WithAuthorizationConfig(cfg *config.AuthorizationConfiguration) Option {
	return func(r *Router) {
		r.authorization = cfg
	}
}

func WithRateLimitConfig(cfg *config.RateLimitConfiguration) Option {
	return func(r *Router) {
		r.rateLimit = cfg
	}
}

func WithResponseCache(cfg *config.ResponseCacheConfiguration) Option {
	return func(r *Router) {
		r.responseCacheConfig = cfg
	}
}

func WithLocalhostFallbackInsideDocker(fallback bool) Option {
	return func(r *Router) {
		r.localhostFallbackInsideDocker = fallback
	}
}

func WithDisableUsageTracking() Option {
	return func(r *Router) {
		r.disableUsageTracking = true
	}
}

func DefaultRouterTrafficConfig() *config.RouterTrafficConfiguration {
	return &config.RouterTrafficConfiguration{
		MaxRequestBodyBytes:        1000 * 1000 * 5, // 5 MB
		ResponseCompressionMinSize: 1024 * 4,        // 4 KiB
		RequestReadTimeout:         defaultServerReadTimeout,
	}
}

func DefaultFileUploadConfig() *config.FileUpload {
	return &config.FileUpload{
		Enabled:          true,
		MaxFileSizeBytes: 1000 * 1000 * 50, // 50 MB,
		MaxFiles:         10,
	}
}

// NewTransportRequestOptions creates a new TransportRequestOptions instance with the given configuration and defaults.
// If defaults is nil, it uses the global default values.
func NewTransportRequestOptions(cfg config.GlobalSubgraphRequestRule, defaults *TransportRequestOptions) *TransportRequestOptions {
	if defaults == nil {
		defaults = DefaultTransportRequestOptions()
	}

	return &TransportRequestOptions{
		RequestTimeout:         or(cfg.RequestTimeout, defaults.RequestTimeout),
		TLSHandshakeTimeout:    or(cfg.TLSHandshakeTimeout, defaults.TLSHandshakeTimeout),
		ResponseHeaderTimeout:  or(cfg.ResponseHeaderTimeout, defaults.ResponseHeaderTimeout),
		ExpectContinueTimeout:  or(cfg.ExpectContinueTimeout, defaults.ExpectContinueTimeout),
		KeepAliveProbeInterval: or(cfg.KeepAliveProbeInterval, defaults.KeepAliveProbeInterval),
		KeepAliveIdleTimeout:   or(cfg.KeepAliveIdleTimeout, defaults.KeepAliveIdleTimeout),
		DialTimeout:            or(cfg.DialTimeout, defaults.DialTimeout),
		MaxConnsPerHost:        or(cfg.MaxConnsPerHost, defaults.MaxConnsPerHost),
		MaxIdleConns:           or(cfg.MaxIdleConns, defaults.MaxIdleConns),
		MaxIdleConnsPerHost:    or(cfg.MaxIdleConnsPerHost, defaults.MaxIdleConnsPerHost),
	}
}

func DefaultTransportRequestOptions() *TransportRequestOptions {
	return &TransportRequestOptions{
		RequestTimeout:         60 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  30 * time.Second, // Set timeout to prevent indefinite hangs
		ExpectContinueTimeout:  0 * time.Second,
		KeepAliveProbeInterval: 30 * time.Second,
		KeepAliveIdleTimeout:   90 * time.Second,
		DialTimeout:            10 * time.Second, // Reduced from 30s for faster failure detection

		MaxConnsPerHost:     1024,
		MaxIdleConnsPerHost: 64,
		MaxIdleConns:        64 * 10,
	}
}

func NewSubgraphTransportOptions(cfg config.TrafficShapingRules) *SubgraphTransportOptions {
	allRequestOptions := NewTransportRequestOptions(cfg.All, nil)

	base := &SubgraphTransportOptions{
		TransportRequestOptions: allRequestOptions,
		SubgraphMap:             map[string]*TransportRequestOptions{},
	}

	for k, v := range cfg.Subgraphs {
		base.SubgraphMap[k] = NewTransportRequestOptions(v, allRequestOptions)
	}

	return base
}

func NewSubgraphCircuitBreakerOptions(cfg config.TrafficShapingRules) *SubgraphCircuitBreakerOptions {
	entry := &SubgraphCircuitBreakerOptions{
		SubgraphMap: map[string]circuit.CircuitBreakerConfig{},
	}
	// If we have a global default
	if cfg.All.CircuitBreaker.Enabled {
		entry.CircuitBreaker = newCircuitBreakerConfig(cfg.All.CircuitBreaker)
	}
	// Subgraph specific circuit breakers
	for k, v := range cfg.Subgraphs {
		entry.SubgraphMap[k] = newCircuitBreakerConfig(v.CircuitBreaker)
	}

	return entry
}

func newCircuitBreakerConfig(cb config.CircuitBreaker) circuit.CircuitBreakerConfig {
	return circuit.CircuitBreakerConfig{
		Enabled:                    cb.Enabled,
		ErrorThresholdPercentage:   cb.ErrorThresholdPercentage,
		RequestThreshold:           cb.RequestThreshold,
		SleepWindow:                cb.SleepWindow,
		HalfOpenAttempts:           cb.HalfOpenAttempts,
		RequiredSuccessfulAttempts: cb.RequiredSuccessfulAttempts,
		RollingDuration:            cb.RollingDuration,
		NumBuckets:                 cb.NumBuckets,
		ExecutionTimeout:           cb.ExecutionTimeout,
		MaxConcurrentRequests:      cb.MaxConcurrentRequests,
	}
}

func DefaultSubgraphTransportOptions() *SubgraphTransportOptions {
	return &SubgraphTransportOptions{
		TransportRequestOptions: DefaultTransportRequestOptions(),
		SubgraphMap:             map[string]*TransportRequestOptions{},
	}
}

func DefaultGraphQLMetricsConfig() *GraphQLMetricsConfig {
	return &GraphQLMetricsConfig{
		Enabled:           false,
		CollectorEndpoint: "",
	}
}

func WithGraphQLMetrics(cfg *GraphQLMetricsConfig) Option {
	return func(r *Router) {
		r.graphqlMetricsConfig = cfg
	}
}

func WithBatching(cfg *BatchingConfig) Option {
	return func(r *Router) {
		r.batchingConfig = cfg
	}
}

// WithDevelopmentMode enables development mode. This should only be used for testing purposes.
// Development mode allows e.g. to use ART (Advanced Request Tracing) without request signing.
func WithDevelopmentMode(enabled bool) Option {
	return func(r *Router) {
		r.developmentMode = enabled
	}
}

func WithClusterName(name string) Option {
	return func(r *Router) {
		r.clusterName = name
	}
}

func WithInstanceID(id string) Option {
	return func(r *Router) {
		r.instanceID = id
	}
}

func WithConfigVersionHeader(include bool) Option {
	return func(r *Router) {
		r.setConfigVersionHeader = include
	}
}

func WithAnonymization(ipConfig *IPAnonymizationConfig) Option {
	return func(r *Router) {
		r.ipAnonymization = ipConfig
	}
}

func WithWebSocketConfiguration(cfg *config.WebSocketConfiguration) Option {
	return func(r *Router) {
		r.webSocketConfiguration = cfg
	}
}

func WithSubgraphErrorPropagation(cfg config.SubgraphErrorPropagationConfiguration) Option {
	return func(r *Router) {
		r.subgraphErrorPropagation = cfg
	}
}

func WithSubgraphExtensionPropagation(cfg config.SubgraphExtensionPropagationConfiguration) Option {
	return func(r *Router) {
		r.subgraphExtensionPropagation = cfg
	}
}

func WithAccessLogs(cfg *AccessLogsConfig) Option {
	return func(r *Router) {
		r.accessLogsConfig = cfg
	}
}

func WithTLSConfig(cfg config.TLSConfiguration) Option {
	return func(r *Router) {
		r.tls.settings = cfg
	}
}

func WithTelemetryAttributes(attributes []config.CustomAttribute) Option {
	return func(r *Router) {
		r.telemetryAttributes = attributes
	}
}

func WithTracingAttributes(attributes []config.CustomAttribute) Option {
	return func(r *Router) {
		r.tracingAttributes = attributes
	}
}

func WithConfigPollerConfig(cfg *RouterConfigPollerConfig) Option {
	return func(r *Router) {
		r.routerConfigPollerConfig = cfg
	}
}

func WithReloadPersistentState(cfg *ReloadPersistentState) Option {
	return func(r *Router) {
		r.reloadPersistentState = cfg
	}
}

func WithPersistedOperationsConfig(cfg config.PersistedOperationsConfig) Option {
	return func(r *Router) {
		r.persistedOperationsConfig = cfg
	}
}

func WithAutomatedPersistedQueriesConfig(cfg config.AutomaticPersistedQueriesConfig) Option {
	return func(r *Router) {
		r.automaticPersistedQueriesConfig = cfg
	}
}

func WithApolloCompatibilityFlagsConfig(cfg config.ApolloCompatibilityFlags) Option {
	return func(r *Router) {
		if cfg.EnableAll {
			cfg.ValueCompletion.Enabled = true
			cfg.TruncateFloats.Enabled = true
			cfg.SuppressFetchErrors.Enabled = true
			cfg.ReplaceInvalidVarErrors.Enabled = true
			cfg.ReplaceValidationErrorStatus.Enabled = true
			cfg.SubscriptionMultipartPrintBoundary.Enabled = true
			cfg.UseGraphQLValidationFailedStatus.Enabled = true
		}

		if cfg.ReplaceUndefinedOpFieldErrors.Enabled {
			cfg.UseGraphQLValidationFailedStatus.Enabled = true
			r.logger.Warn("option apollo_compatibility_flags/replace_undefined_op_field_errors is deprecated, and has automatically been converted to apollo_compatibility_flags/use_graphql_validation_failed_status, please update your configuration")
		}

		r.apolloCompatibilityFlags = cfg
	}
}

func WithApolloRouterCompatibilityFlags(cfg config.ApolloRouterCompatibilityFlags) Option {
	return func(r *Router) {
		r.apolloRouterCompatibilityFlags = cfg
	}
}

func WithGraphQLOverHTTP(cfg config.GraphQLOverHTTPConfiguration) Option {
	return func(r *Router) {
		r.graphqlOverHTTP = cfg
	}
}

func WithBackwardsCompatibility(cfg config.BackwardsCompatibilityConfiguration) Option {
	return func(r *Router) {
		r.backwardsCompatibility = cfg
	}
}

func WithStorageProviders(cfg config.StorageProviders) Option {
	return func(r *Router) {
		r.storageProviders = cfg
	}
}

func WithClientHeader(cfg config.ClientHeader) Option {
	return func(r *Router) {
		r.clientHeader = cfg
	}
}

func WithCacheWarmupConfig(cfg *config.CacheWarmupConfiguration) Option {
	return func(r *Router) {
		r.cacheWarmup = cfg
	}
}

// WithPlanningDurationOverride sets a function that overrides the measured planning duration.
// Used in tests to simulate slow queries that exceed the expensive query threshold.
func WithPlanningDurationOverride(fn func(content string) time.Duration) Option {
	return func(r *Router) {
		r.planningDurationOverride = fn
	}
}

func WithMCP(cfg config.MCPConfiguration) Option {
	return func(r *Router) {
		r.mcp = cfg
	}
}

func WithPlugins(cfg config.PluginsConfiguration) Option {
	return func(r *Router) {
		r.plugins = cfg
	}
}

// WithGRPCPluginDialOptions appends gRPC dial options used when the router
// connects to gRPC plugin subgraphs. This function is primarily used for testing purposes.
func WithGRPCPluginDialOptions(opts ...grpc.DialOption) Option {
	return func(r *Router) {
		r.grpcPluginDialOptions = append(r.grpcPluginDialOptions, opts...)
	}
}

func WithConnectRPC(cfg config.ConnectRPCConfiguration) Option {
	return func(r *Router) {
		r.connectRPC = cfg
	}
}

func WithDemoMode(demoMode bool) Option {
	return func(r *Router) {
		r.demoMode = demoMode
	}
}

func WithStreamsHandlerConfiguration(cfg config.StreamsHandlerConfiguration) Option {
	return func(r *Router) {
		r.subscriptionHooks.onReceiveEvents.maxConcurrentHandlers = cfg.OnReceiveEvents.MaxConcurrentHandlers
		r.subscriptionHooks.onReceiveEvents.timeout = cfg.OnReceiveEvents.HandlerTimeout
		r.subscriptionHooks.beforeEventsDispatch.timeout = cfg.BeforeEventsDispatch.HandlerTimeout
	}
}

type ProxyFunc func(req *http.Request) (*url.URL, error)

// connectionStatsEnabled reports whether any exporter asks for subgraph
// connection statistics.
func (r *Router) connectionStatsEnabled() bool {
	return r.metricConfig.OpenTelemetry.ConnectionStats ||
		r.metricConfig.Prometheus.ConnectionStats ||
		r.metricConfig.OpenTelemetry.NetworkStats ||
		r.metricConfig.Prometheus.NetworkStats
}

// connectionTraceDialer returns the router-scoped TraceDialer, or nil when
// connection statistics are disabled. Router-scoped because a reused graph mux
// keeps the transports, and therefore the stats, of the server that built it.
// Unlocked: only newGraphServer touches the dialer, and it never runs concurrently.
func (r *Router) connectionTraceDialer() *TraceDialer {
	if !r.connectionStatsEnabled() {
		return nil
	}

	if r.traceDialer == nil {
		r.traceDialer = NewTraceDialer()
	}
	return r.traceDialer
}

// connectionMetricStore returns the router-scoped connection metric store, or
// nil when traceDialer is nil. Created on the first graph server rather than in
// setupTelemetry: it seeds the max-connections gauge from the transports, which
// do not exist yet. Shut down in Router.Shutdown.
func (r *Router) connectionMetricStore(ctx context.Context, traceDialer *TraceDialer) (*rmetric.ConnectionMetrics, error) {
	if traceDialer == nil {
		return nil, nil
	}

	r.connectionMetricsLock.Lock()
	defer r.connectionMetricsLock.Unlock()

	// Check if the router is shutting down to prevent creating asynchronous metrics.
	if r.shutdown.Load() {
		return nil, nil
	}

	if r.connectionMetrics == nil {
		store, err := rmetric.NewConnectionMetricStore(
			r.logger,
			nil,
			r.otlpMeterProvider,
			r.promMeterProvider,
			r.metricConfig,
			traceDialer.connectionPoolStats,
		)
		if err != nil {
			return nil, err
		}
		r.connectionMetrics = store
	}

	// Ensure to record max connections on each graph server creation.
	r.connectionMetrics.RecordMaxConnections(ctx, traceDialer.connectionPoolStats)

	return r.connectionMetrics, nil
}

// shutdownConnectionMetrics unregisters the store. Must run after r.shutdown is
// set, so that a config reload still inside newGraphServer cannot create a new
// store afterwards.
func (r *Router) shutdownConnectionMetrics(ctx context.Context) error {
	r.connectionMetricsLock.Lock()
	defer r.connectionMetricsLock.Unlock()

	if r.connectionMetrics == nil {
		return nil
	}
	return r.connectionMetrics.Shutdown(ctx)
}

func newHTTPTransport(opts *TransportRequestOptions, proxy ProxyFunc, traceDialer *TraceDialer, subgraph string, clientTLS *tls.Config) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   opts.DialTimeout,
		KeepAlive: opts.KeepAliveProbeInterval,
	}
	// Great source of inspiration: https://gitlab.com/gitlab-org/gitlab-pages
	// A pages proxy in go that handles tls to upstreams, rate limiting, and more
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		},
		// The defaults value 0 = unbounded.
		// We set to some value to prevent resource exhaustion e.g max requests and ports.
		MaxConnsPerHost: opts.MaxConnsPerHost,
		// The defaults value 0 = unbounded. 100 is used by the default go transport.
		// This value should be significant higher than MaxIdleConnsPerHost.
		MaxIdleConns: opts.MaxIdleConns,
		// The default value is 2. Such a low limit will open and close connections too often.
		// Details: https://gitlab.com/gitlab-org/gitlab-pages/-/merge_requests/274
		MaxIdleConnsPerHost: opts.MaxIdleConnsPerHost,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     opts.KeepAliveIdleTimeout,
		// Set more timeouts https://gitlab.com/gitlab-org/gitlab-pages/-/issues/495
		TLSHandshakeTimeout:   opts.TLSHandshakeTimeout,
		ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
		ExpectContinueTimeout: opts.ExpectContinueTimeout,
		// Will return nil when HTTP(S)_PROXY does not exist or is empty.
		// This will prevent the transport from handling the proxy when it is not needed.
		Proxy: proxy,
		// TLSClientConfig configures client TLS for outbound subgraph connections (mTLS).
	}

	if clientTLS != nil {
		transport.TLSClientConfig = clientTLS.Clone()
	}

	if traceDialer != nil {
		transport.DialContext = traceDialer.WrapDial(transport.DialContext, subgraph)
		traceDialer.connectionPoolStats.AddSubgraphHostCount(subgraph, int64(opts.MaxConnsPerHost))
	}

	return transport
}

// applyCosmoCloudTraceSamplingLimit lowers the sampling rate of every Cosmo
// Cloud exporter above the account limit to the limit, so the traces recorded
// because an upstream service sampled them also stay within it. It only warns
// when the limit lowers the rate of the traces the router samples itself, which
// is the lower of the global and the exporter rate. Other exporters keep their
// rates.
func applyCosmoCloudTraceSamplingLimit(logger *zap.Logger, traceConfig *rtrace.Config, accountLimit float64) {
	for _, exporter := range traceConfig.Exporters {
		if !rtrace.IsDefaultExporter(exporter) {
			continue
		}
		rate := rtrace.ExporterSamplingRate(exporter)
		if rate <= accountLimit {
			continue
		}
		// The exporter rate is above the limit, so its effective rate only exceeds it when the global rate does.
		if traceConfig.Sampler > accountLimit {
			logger.Warn(
				"Cosmo Cloud trace sampling rate is higher than account limit. Using account limit for the Cosmo Cloud exporter instead. Please contact support to increase your account limit.",
				zap.String("endpoint", exporter.Endpoint),
				zap.Float64("sampling_rate", min(traceConfig.Sampler, rate)),
				zap.String("account_limit", fmt.Sprintf("%.2f", accountLimit)),
			)
		}
		exporter.SamplingRate = &accountLimit
	}
}

func TraceConfigFromTelemetry(cfg *config.Telemetry) *rtrace.Config {
	var exporters []*rtrace.ExporterConfig
	for _, exp := range cfg.Tracing.Exporters {
		exporters = append(exporters, &rtrace.ExporterConfig{
			Disabled:      exp.Disabled,
			Endpoint:      exp.Endpoint,
			Exporter:      exp.Exporter,
			BatchTimeout:  exp.BatchTimeout,
			ExportTimeout: exp.ExportTimeout,
			Headers:       exp.Headers,
			HTTPPath:      exp.HTTPPath,
			SamplingRate:  exp.SamplingRate,
		})
	}

	var propagators []rtrace.Propagator

	if cfg.Tracing.Propagation.TraceContext {
		propagators = append(propagators, rtrace.PropagatorTraceContext)
	}
	if cfg.Tracing.Propagation.B3 {
		propagators = append(propagators, rtrace.PropagatorB3)
	}
	if cfg.Tracing.Propagation.Jaeger {
		propagators = append(propagators, rtrace.PropagatorJaeger)
	}
	if cfg.Tracing.Propagation.Datadog {
		propagators = append(propagators, rtrace.PropagatorDatadog)
	}
	if cfg.Tracing.Propagation.Baggage {
		propagators = append(propagators, rtrace.PropagatorBaggage)
	}

	return &rtrace.Config{
		Enabled:            cfg.Tracing.Enabled,
		Name:               cfg.ServiceName,
		Version:            Version,
		Sampler:            cfg.Tracing.SamplingRate,
		ParentBasedSampler: cfg.Tracing.ParentBasedSampler,
		WithNewRoot:        cfg.Tracing.WithNewRoot,
		Attributes:         nil,
		ExportGraphQLVariables: rtrace.ExportGraphQLVariables{
			Enabled: cfg.Tracing.ExportGraphQLVariables,
		},
		ResourceAttributes:         buildResourceAttributes(cfg.ResourceAttributes),
		Exporters:                  exporters,
		Propagators:                propagators,
		ResponseTraceHeader:        cfg.Tracing.ResponseTraceHeader,
		OperationContentAttributes: cfg.Tracing.OperationContentAttributes,
		SanitizeUTF8: &attributeprocessor.SanitizeUTF8Config{
			Enabled:          cfg.Tracing.SanitizeUTF8.Enabled,
			LogSanitizations: cfg.Tracing.SanitizeUTF8.LogSanitizations,
		},
	}
}

// buildAttributesMap returns a map of custom attributes to quickly check if a field is used in the custom attributes.
func buildAttributesMap(attributes []config.CustomAttribute) map[string]string {
	result := make(map[string]string)
	for _, attr := range attributes {
		if attr.ValueFrom != nil && attr.ValueFrom.ContextField != "" {
			result[attr.ValueFrom.ContextField] = attr.Key
		}
	}
	return result
}

// buildHeaderAttributesMapper returns a function that maps custom attributes to the request headers.
func buildHeaderAttributesMapper(attributes []config.CustomAttribute) func(req *http.Request) []attribute.KeyValue {
	if len(attributes) == 0 {
		return nil
	}

	return func(req *http.Request) []attribute.KeyValue {
		var result []attribute.KeyValue

		for _, attr := range attributes {
			if attr.ValueFrom != nil {
				if req != nil && attr.ValueFrom.RequestHeader != "" {
					hv := req.Header.Get(attr.ValueFrom.RequestHeader)
					if hv != "" {
						result = append(result, attribute.String(attr.Key, hv))
					} else if attr.Default != "" {
						result = append(result, attribute.String(attr.Key, attr.Default))
					}
				} else if attr.Default != "" {
					result = append(result, attribute.String(attr.Key, attr.Default))
				}
			} else if attr.Default != "" {
				result = append(result, attribute.String(attr.Key, attr.Default))
			}
		}

		return result
	}
}

func buildResourceAttributes(attributes []config.CustomStaticAttribute) []attribute.KeyValue {
	var result []attribute.KeyValue
	for _, attr := range attributes {
		result = append(result, attribute.String(attr.Key, attr.Value))
	}
	r := attribute.NewSet(result...)
	return r.ToSlice()
}

func MetricConfigFromTelemetry(cfg *config.Telemetry) *rmetric.Config {
	var openTelemetryExporters []*rmetric.OpenTelemetryExporter
	for _, exp := range cfg.Metrics.OTLP.Exporters {
		openTelemetryExporters = append(openTelemetryExporters, &rmetric.OpenTelemetryExporter{
			Disabled:    exp.Disabled,
			Endpoint:    exp.Endpoint,
			Exporter:    exp.Exporter,
			Headers:     exp.Headers,
			HTTPPath:    exp.HTTPPath,
			Temporality: exp.Temporality,
		})
	}

	return &rmetric.Config{
		Name:               cfg.ServiceName,
		Version:            Version,
		Attributes:         cfg.Metrics.Attributes,
		ResourceAttributes: buildResourceAttributes(cfg.ResourceAttributes),
		CardinalityLimit:   cfg.Metrics.CardinalityLimit,
		OpenTelemetry: rmetric.OpenTelemetry{
			Enabled:         cfg.Metrics.OTLP.Enabled,
			ExemplarFilter:  rmetric.ExemplarFilter(cfg.Metrics.OTLP.ExemplarFilter),
			RouterRuntime:   cfg.Metrics.OTLP.RouterRuntime,
			GraphqlCache:    cfg.Metrics.OTLP.GraphqlCache,
			ResponseCache:   cfg.Metrics.OTLP.ResponseCache,
			ConnectionStats: cfg.Metrics.OTLP.ConnectionStats,
			NetworkStats:    cfg.Metrics.OTLP.Network.Enabled,
			ResolverStats:   cfg.Metrics.OTLP.Resolver.Enabled,
			EngineStats: rmetric.EngineStatsConfig{
				Subscription: cfg.Metrics.OTLP.EngineStats.Subscriptions,
			},
			Exporters:           openTelemetryExporters,
			CircuitBreaker:      cfg.Metrics.OTLP.CircuitBreaker,
			CostStats:           cfg.Metrics.OTLP.CostStats,
			Streams:             cfg.Metrics.OTLP.Streams,
			ExcludeMetrics:      cfg.Metrics.OTLP.ExcludeMetrics,
			ExcludeMetricLabels: cfg.Metrics.OTLP.ExcludeMetricLabels,
			LogExporter: rmetric.LogExporterConfig{
				Enabled:        cfg.Metrics.OTLP.LogExporter.Enabled,
				ExcludeMetrics: cfg.Metrics.OTLP.LogExporter.ExcludeMetrics,
				IncludeMetrics: cfg.Metrics.OTLP.LogExporter.IncludeMetrics,
			},
		},
		Prometheus: rmetric.PrometheusConfig{
			Enabled:         cfg.Metrics.Prometheus.Enabled,
			ExemplarFilter:  rmetric.ExemplarFilter(cfg.Metrics.Prometheus.ExemplarFilter),
			ListenAddr:      cfg.Metrics.Prometheus.ListenAddr,
			Path:            cfg.Metrics.Prometheus.Path,
			GraphqlCache:    cfg.Metrics.Prometheus.GraphqlCache,
			ResponseCache:   cfg.Metrics.Prometheus.ResponseCache,
			ConnectionStats: cfg.Metrics.Prometheus.ConnectionStats,
			NetworkStats:    cfg.Metrics.Prometheus.Network.Enabled,
			ResolverStats:   cfg.Metrics.Prometheus.Resolver.Enabled,
			EngineStats: rmetric.EngineStatsConfig{
				Subscription: cfg.Metrics.Prometheus.EngineStats.Subscriptions,
			},
			CircuitBreaker:      cfg.Metrics.Prometheus.CircuitBreaker,
			CostStats:           cfg.Metrics.Prometheus.CostStats,
			ExcludeMetrics:      cfg.Metrics.Prometheus.ExcludeMetrics,
			ExcludeMetricLabels: cfg.Metrics.Prometheus.ExcludeMetricLabels,
			Streams:             cfg.Metrics.Prometheus.Streams,
			ExcludeScopeInfo:    cfg.Metrics.Prometheus.ExcludeScopeInfo,
			PromSchemaFieldUsage: rmetric.PrometheusSchemaFieldUsage{
				Enabled:             cfg.Metrics.Prometheus.SchemaFieldUsage.Enabled,
				IncludeOperationSha: cfg.Metrics.Prometheus.SchemaFieldUsage.IncludeOperationSha,
				Exporter: rmetric.PrometheusSchemaFieldUsageExporter{
					BatchSize:     cfg.Metrics.Prometheus.SchemaFieldUsage.Exporter.BatchSize,
					QueueSize:     cfg.Metrics.Prometheus.SchemaFieldUsage.Exporter.QueueSize,
					Interval:      cfg.Metrics.Prometheus.SchemaFieldUsage.Exporter.Interval,
					ExportTimeout: cfg.Metrics.Prometheus.SchemaFieldUsage.Exporter.ExportTimeout,
				},
			},
		},
	}
}

func or[T any](maybe *T, or T) T {
	if maybe != nil {
		return *maybe
	}
	return or
}
