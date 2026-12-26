package config

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/goccy/go-yaml"
	"go.uber.org/zap/zapcore"

	"github.com/wundergraph/cosmo/router/internal/unique"
	"github.com/wundergraph/cosmo/router/internal/yamlmerge"
	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
)

const (
	DefaultConfigPath = "config.yaml"
)

type Graph struct {
	// Token is required if no router config path is provided
	Token string `yaml:"token,omitempty" env:"GRAPH_API_TOKEN"`
	// SignKey is used to validate the signature of the received config. The same key is used to publish the subgraph in sign mode.
	SignKey string `yaml:"sign_key,omitempty" env:"GRAPH_CONFIG_SIGN_KEY"`
}

type CustomStaticAttribute struct {
	Key   string `yaml:"key"`
	Value string `yaml:"value"`
}

type CustomDynamicAttribute struct {
	RequestHeader  string `yaml:"request_header,omitempty"`
	ContextField   string `yaml:"context_field,omitempty"`
	ResponseHeader string `yaml:"response_header,omitempty"`
	Expression     string `yaml:"expression,omitempty"` // only implemented by CustomAttribute in Metrics and Telemetry and Router Access Logs
}

type CustomAttribute struct {
	Key       string                  `yaml:"key"`
	Default   string                  `yaml:"default"`
	ValueFrom *CustomDynamicAttribute `yaml:"value_from,omitempty"`
}

type TracingExporterConfig struct {
	BatchTimeout  time.Duration `yaml:"batch_timeout,omitempty" envDefault:"10s"`
	ExportTimeout time.Duration `yaml:"export_timeout,omitempty" envDefault:"30s"`
}

type TracingGlobalFeatures struct {
	ExportGraphQLVariables bool `yaml:"export_graphql_variables" envDefault:"false" env:"TRACING_EXPORT_GRAPHQL_VARIABLES"`
	WithNewRoot            bool `yaml:"with_new_root" envDefault:"false" env:"TRACING_WITH_NEW_ROOT"`
}

type TracingExporter struct {
	Disabled              bool                `yaml:"disabled"`
	Exporter              otelconfig.Exporter `yaml:"exporter,omitempty"`
	Endpoint              string              `yaml:"endpoint,omitempty"`
	HTTPPath              string              `yaml:"path,omitempty" envDefault:"/v1/traces"`
	Headers               map[string]string   `yaml:"headers,omitempty"`
	SamplingRate          *float64            `yaml:"sampling_rate,omitempty"`
	TracingExporterConfig `yaml:",inline"`
}

type ResponseTraceHeader struct {
	Enabled    bool   `yaml:"enabled"`
	HeaderName string `yaml:"header_name" envDefault:"x-wg-trace-id"`
}

type SanitizeUTF8Config struct {
	Enabled          bool `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	LogSanitizations bool `yaml:"log_sanitizations" envDefault:"false" env:"LOG_SANITIZATIONS"`
}

type Tracing struct {
	Enabled             bool                `yaml:"enabled" envDefault:"true" env:"TRACING_ENABLED"`
	SamplingRate        float64             `yaml:"sampling_rate" envDefault:"1" env:"TRACING_SAMPLING_RATE"`
	ParentBasedSampler  bool                `yaml:"parent_based_sampler" envDefault:"true" env:"TRACING_PARENT_BASED_SAMPLER"`
	Exporters           []TracingExporter   `yaml:"exporters"`
	Propagation         PropagationConfig   `yaml:"propagation"`
	ResponseTraceHeader ResponseTraceHeader `yaml:"response_trace_id"`
	Attributes          []CustomAttribute   `yaml:"attributes"`

	OperationContentAttributes bool `yaml:"operation_content_attributes" envDefault:"false" env:"TRACING_OPERATION_CONTENT_ATTRIBUTES"`

	TracingGlobalFeatures `yaml:",inline"`

	// SanitizeUTF8 configures sanitization of invalid UTF-8 sequences in span attribute values
	SanitizeUTF8 SanitizeUTF8Config `yaml:"sanitize_utf8" envPrefix:"TRACING_SANITIZE_UTF8_"`
}

type PropagationConfig struct {
	TraceContext bool `yaml:"trace_context" envDefault:"true"`
	Jaeger       bool `yaml:"jaeger"`
	B3           bool `yaml:"b3"`
	Baggage      bool `yaml:"baggage"`
	Datadog      bool `yaml:"datadog"`
}

type EngineStats struct {
	Subscriptions bool `yaml:"subscriptions" envDefault:"false" env:"ENGINE_STATS_SUBSCRIPTIONS"`
}

type CostStats struct {
	EstimatedEnabled bool `yaml:"estimated_enabled" envDefault:"false" env:"ESTIMATED_ENABLED"`
	ActualEnabled    bool `yaml:"actual_enabled" envDefault:"false" env:"ACTUAL_ENABLED"`
}

type TelemetryCategory struct {
	Enabled bool `yaml:"enabled" envDefault:"false" env:"ENABLED"`
}

type PrometheusSchemaFieldUsage struct {
	Enabled             bool                               `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	IncludeOperationSha bool                               `yaml:"include_operation_sha" envDefault:"false" env:"INCLUDE_OPERATION_SHA"`
	Exporter            PrometheusSchemaFieldUsageExporter `yaml:"exporter" envPrefix:"EXPORTER_"`
}

type PrometheusSchemaFieldUsageExporter struct {
	BatchSize     int           `yaml:"batch_size" envDefault:"4096" env:"BATCH_SIZE"`
	QueueSize     int           `yaml:"queue_size" envDefault:"12800" env:"QUEUE_SIZE"`
	Interval      time.Duration `yaml:"interval" envDefault:"2s" env:"INTERVAL"`
	ExportTimeout time.Duration `yaml:"export_timeout" envDefault:"10s" env:"EXPORT_TIMEOUT"`
}

type MetricsOTLPExporter struct {
	Disabled    bool                           `yaml:"disabled"`
	Exporter    otelconfig.Exporter            `yaml:"exporter" envDefault:"http"`
	Endpoint    string                         `yaml:"endpoint"`
	HTTPPath    string                         `yaml:"path" envDefault:"/v1/metrics"`
	Headers     map[string]string              `yaml:"headers"`
	Temporality otelconfig.ExporterTemporality `yaml:"temporality"`
}

type Metrics struct {
	Attributes       []CustomAttribute `yaml:"attributes"`
	OTLP             MetricsOTLP       `yaml:"otlp"`
	Prometheus       Prometheus        `yaml:"prometheus"`
	CardinalityLimit int               `yaml:"experiment_cardinality_limit" envDefault:"2000" env:"METRICS_EXPERIMENT_CARDINALITY_LIMIT"`
}

type MetricsLogExporter struct {
	Enabled        bool       `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	ExcludeMetrics RegExArray `yaml:"exclude_metrics,omitempty" env:"EXCLUDE_METRICS"`
	IncludeMetrics RegExArray `yaml:"include_metrics,omitempty" env:"INCLUDE_METRICS"`
}

type Prometheus struct {
	Enabled             bool                       `yaml:"enabled" envDefault:"true" env:"PROMETHEUS_ENABLED"`
	Path                string                     `yaml:"path" envDefault:"/metrics" env:"PROMETHEUS_HTTP_PATH"`
	ListenAddr          string                     `yaml:"listen_addr" envDefault:"127.0.0.1:8088" env:"PROMETHEUS_LISTEN_ADDR"`
	GraphqlCache        bool                       `yaml:"graphql_cache" envDefault:"false" env:"PROMETHEUS_GRAPHQL_CACHE"`
	ResponseCache       bool                       `yaml:"response_cache" envDefault:"false" env:"PROMETHEUS_RESPONSE_CACHE"`
	ConnectionStats     bool                       `yaml:"connection_stats" envDefault:"false" env:"PROMETHEUS_CONNECTION_STATS"`
	Network             TelemetryCategory          `yaml:"network" envPrefix:"PROMETHEUS_NETWORK_"`
	Resolver            TelemetryCategory          `yaml:"resolver" envPrefix:"PROMETHEUS_RESOLVER_"`
	Streams             bool                       `yaml:"streams" envDefault:"false" env:"PROMETHEUS_STREAM"`
	EngineStats         EngineStats                `yaml:"engine_stats" envPrefix:"PROMETHEUS_"`
	CostStats           CostStats                  `yaml:"cost_stats" envPrefix:"PROMETHEUS_COST_STATS_"`
	CircuitBreaker      bool                       `yaml:"circuit_breaker" envDefault:"false" env:"PROMETHEUS_CIRCUIT_BREAKER"`
	ExcludeMetrics      RegExArray                 `yaml:"exclude_metrics,omitempty" env:"PROMETHEUS_EXCLUDE_METRICS"`
	ExcludeMetricLabels RegExArray                 `yaml:"exclude_metric_labels,omitempty" env:"PROMETHEUS_EXCLUDE_METRIC_LABELS"`
	ExcludeScopeInfo    bool                       `yaml:"exclude_scope_info" envDefault:"false" env:"PROMETHEUS_EXCLUDE_SCOPE_INFO"`
	SchemaFieldUsage    PrometheusSchemaFieldUsage `yaml:"schema_usage" envPrefix:"PROMETHEUS_SCHEMA_FIELD_USAGE_"`
	ExemplarFilter      ExemplarFilter             `yaml:"exemplar_filter" envDefault:"always_off" env:"PROMETHEUS_EXEMPLAR_FILTER"`
}

type MetricsOTLP struct {
	Enabled             bool                  `yaml:"enabled" envDefault:"true" env:"METRICS_OTLP_ENABLED"`
	RouterRuntime       bool                  `yaml:"router_runtime" envDefault:"true" env:"METRICS_OTLP_ROUTER_RUNTIME"`
	GraphqlCache        bool                  `yaml:"graphql_cache" envDefault:"false" env:"METRICS_OTLP_GRAPHQL_CACHE"`
	ResponseCache       bool                  `yaml:"response_cache" envDefault:"false" env:"METRICS_OTLP_RESPONSE_CACHE"`
	ConnectionStats     bool                  `yaml:"connection_stats" envDefault:"false" env:"METRICS_OTLP_CONNECTION_STATS"`
	Network             TelemetryCategory     `yaml:"network" envPrefix:"METRICS_OTLP_NETWORK_"`
	Resolver            TelemetryCategory     `yaml:"resolver" envPrefix:"METRICS_OTLP_RESOLVER_"`
	EngineStats         EngineStats           `yaml:"engine_stats" envPrefix:"METRICS_OTLP_"`
	CostStats           CostStats             `yaml:"cost_stats" envPrefix:"METRICS_OTLP_COST_STATS_"`
	CircuitBreaker      bool                  `yaml:"circuit_breaker" envDefault:"false" env:"METRICS_OTLP_CIRCUIT_BREAKER"`
	Streams             bool                  `yaml:"streams" envDefault:"false" env:"METRICS_OTLP_STREAM"`
	ExcludeMetrics      RegExArray            `yaml:"exclude_metrics,omitempty" env:"METRICS_OTLP_EXCLUDE_METRICS"`
	ExcludeMetricLabels RegExArray            `yaml:"exclude_metric_labels,omitempty" env:"METRICS_OTLP_EXCLUDE_METRIC_LABELS"`
	Exporters           []MetricsOTLPExporter `yaml:"exporters"`
	LogExporter         MetricsLogExporter    `yaml:"log_exporter" envPrefix:"METRICS_OTLP_LOG_EXPORTER_"`
	ExemplarFilter      ExemplarFilter        `yaml:"exemplar_filter" envDefault:"always_off" env:"METRICS_OTLP_EXEMPLAR_FILTER"`
}

type ExemplarFilter string

const (
	ExemplarFilterTraceBased ExemplarFilter = "trace_based"
	ExemplarFilterAlwaysOff  ExemplarFilter = "always_off"
	ExemplarFilterAlwaysOn   ExemplarFilter = "always_on"
)

type Telemetry struct {
	ServiceName        string                  `yaml:"service_name" envDefault:"cosmo-router" env:"TELEMETRY_SERVICE_NAME"`
	Attributes         []CustomAttribute       `yaml:"attributes"`
	ResourceAttributes []CustomStaticAttribute `yaml:"resource_attributes"`
	Tracing            Tracing                 `yaml:"tracing"`
	Metrics            Metrics                 `yaml:"metrics"`
}

type CORS struct {
	Enabled          bool          `yaml:"enabled" envDefault:"true" env:"CORS_ENABLED"`
	AllowOrigins     []string      `yaml:"allow_origins" envDefault:"*" env:"CORS_ALLOW_ORIGINS"`
	MatchOrigins     []string      `yaml:"match_origins" env:"CORS_MATCH_ORIGINS" envSeparator:";"`
	AllowMethods     []string      `yaml:"allow_methods" envDefault:"HEAD,GET,POST" env:"CORS_ALLOW_METHODS"`
	AllowHeaders     []string      `yaml:"allow_headers" envDefault:"Origin,Content-Length,Content-Type" env:"CORS_ALLOW_HEADERS"`
	ExposeHeaders    []string      `yaml:"expose_headers" env:"CORS_EXPOSE_HEADERS"`
	AllowCredentials bool          `yaml:"allow_credentials" envDefault:"true" env:"CORS_ALLOW_CREDENTIALS"`
	MaxAge           time.Duration `yaml:"max_age" envDefault:"5m" env:"CORS_MAX_AGE"`
}

type TrafficShapingRules struct {
	// All is a set of rules that apply to all requests
	All GlobalSubgraphRequestRule `yaml:"all"`
	// Apply to requests from clients to the router
	Router RouterTrafficConfiguration `yaml:"router"`
	// Subgraphs is a set of rules that apply to requests from the router to subgraphs. The key is the subgraph name.
	Subgraphs map[string]GlobalSubgraphRequestRule `yaml:"subgraphs,omitempty"`
}

type FileUpload struct {
	Enabled          bool        `yaml:"enabled" envDefault:"true" env:"FILE_UPLOAD_ENABLED"`
	MaxFileSizeBytes BytesString `yaml:"max_file_size" envDefault:"50MB" env:"FILE_UPLOAD_MAX_FILE_SIZE"`
	MaxFiles         int         `yaml:"max_files" envDefault:"10" env:"FILE_UPLOAD_MAX_FILES"`
}

type RouterTrafficConfiguration struct {
	// MaxRequestBodyBytes is the maximum size of the request body in bytes
	MaxRequestBodyBytes BytesString `yaml:"max_request_body_size" envDefault:"5MB"`
	// MaxHeaderBytes is the maximum size of the request headers in bytes
	MaxHeaderBytes BytesString `yaml:"max_header_bytes" envDefault:"0MiB" env:"MAX_HEADER_BYTES"`
	// DecompressionEnabled is the configuration for request compression
	DecompressionEnabled bool `yaml:"decompression_enabled" envDefault:"true"`
	// ResponseCompressionMinSize is the minimum size of the response body in bytes to enable response compression
	ResponseCompressionMinSize BytesString `yaml:"response_compression_min_size" envDefault:"4KiB" env:"RESPONSE_COMPRESSION_MIN_SIZE"`
	// RequestReadTimeout is the maximum duration for reading the entire client request, including headers and body.
	// A zero or negative value falls back to the default of 60s.
	RequestReadTimeout time.Duration `yaml:"request_read_timeout" envDefault:"60s" env:"ROUTER_REQUEST_READ_TIMEOUT"`
	// RequestHeaderReadTimeout is the maximum duration for reading the client request headers.
	// A zero or negative value falls back to RequestReadTimeout.
	RequestHeaderReadTimeout time.Duration `yaml:"request_header_read_timeout" envDefault:"0s" env:"ROUTER_REQUEST_HEADER_READ_TIMEOUT"`
	// IdleTimeout is the maximum duration to wait for the next request on a keep-alive client connection.
	// A zero or negative value falls back to RequestReadTimeout.
	IdleTimeout time.Duration `yaml:"idle_timeout" envDefault:"0s" env:"ROUTER_IDLE_TIMEOUT"`
	// WriteTimeout is the maximum duration before timing out writes of the response to the client.
	// It is disabled by default because it also caps long-lived responses such as SSE and multipart subscriptions.
	WriteTimeout time.Duration `yaml:"write_timeout" envDefault:"0s" env:"ROUTER_WRITE_TIMEOUT"`
	// AdaptiveConcurrency lets new requests wait while the running ones already use all processors.
	AdaptiveConcurrency bool `yaml:"adaptive_concurrency" envDefault:"true" env:"ROUTER_ADAPTIVE_CONCURRENCY"`
}

type GlobalSubgraphRequestRule struct {
	BackoffJitterRetry BackoffJitterRetry `yaml:"retry"`
	CircuitBreaker     CircuitBreaker     `yaml:"circuit_breaker"`
	// See https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/

	RequestTimeout         *time.Duration `yaml:"request_timeout,omitempty" envDefault:"60s"`
	DialTimeout            *time.Duration `yaml:"dial_timeout,omitempty" envDefault:"30s"`
	ResponseHeaderTimeout  *time.Duration `yaml:"response_header_timeout,omitempty" envDefault:"0s"`
	ExpectContinueTimeout  *time.Duration `yaml:"expect_continue_timeout,omitempty" envDefault:"0s"`
	TLSHandshakeTimeout    *time.Duration `yaml:"tls_handshake_timeout,omitempty" envDefault:"10s"`
	KeepAliveIdleTimeout   *time.Duration `yaml:"keep_alive_idle_timeout,omitempty" envDefault:"90s"`
	KeepAliveProbeInterval *time.Duration `yaml:"keep_alive_probe_interval,omitempty" envDefault:"30s"`

	// Connection configuration
	MaxConnsPerHost     *int `yaml:"max_conns_per_host,omitempty" envDefault:"256"`
	MaxIdleConns        *int `yaml:"max_idle_conns,omitempty" envDefault:"1024"`
	MaxIdleConnsPerHost *int `yaml:"max_idle_conns_per_host,omitempty" envDefault:"256"`
}

type SubgraphTrafficRequestRule struct {
	RequestTimeout time.Duration `yaml:"request_timeout,omitempty" envDefault:"60s"`
}

type CircuitBreaker struct {
	Enabled                    bool          `yaml:"enabled" envDefault:"false"`
	ErrorThresholdPercentage   int64         `yaml:"error_threshold_percentage" envDefault:"50"`
	RequestThreshold           int64         `yaml:"request_threshold" envDefault:"20"`
	SleepWindow                time.Duration `yaml:"sleep_window" envDefault:"5s"`
	HalfOpenAttempts           int64         `yaml:"half_open_attempts" envDefault:"1"`
	RequiredSuccessfulAttempts int64         `yaml:"required_successful" envDefault:"1"`
	RollingDuration            time.Duration `yaml:"rolling_duration" envDefault:"10s"`
	NumBuckets                 int           `yaml:"num_buckets" envDefault:"10"`
	ExecutionTimeout           time.Duration `yaml:"execution_timeout" envDefault:"60s"`
	MaxConcurrentRequests      int64         `yaml:"max_concurrent_requests" envDefault:"-1"`
}

type GraphqlMetrics struct {
	Enabled           bool   `yaml:"enabled" envDefault:"true" env:"GRAPHQL_METRICS_ENABLED"`
	CollectorEndpoint string `yaml:"collector_endpoint" envDefault:"https://cosmo-metrics.wundergraph.com" env:"GRAPHQL_METRICS_COLLECTOR_ENDPOINT"`
}

type Pyroscope struct {
	Enabled              bool               `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	ServerAddress        string             `yaml:"server_address" env:"SERVER_ADDRESS"`
	ApplicationName      string             `yaml:"application_name" envDefault:"wundergraph.cosmo.router" env:"APPLICATION_NAME"`
	BasicAuth            PyroscopeBasicAuth `yaml:"basic_auth" envPrefix:"BASIC_AUTH_"`
	Headers              map[string]string  `yaml:"headers" env:"HEADERS"`
	Tags                 map[string]string  `yaml:"tags" env:"TAGS"`
	UploadRate           time.Duration      `yaml:"upload_rate" envDefault:"15s" env:"UPLOAD_RATE"`
	ProfileTypes         []string           `yaml:"profile_types" env:"PROFILE_TYPES"`
	DisableGCRuns        bool               `yaml:"disable_gc_runs" envDefault:"false" env:"DISABLE_GC_RUNS"`
	MutexProfileFraction int                `yaml:"mutex_profile_fraction" envDefault:"5" env:"MUTEX_PROFILE_FRACTION"`
	BlockProfileRate     int                `yaml:"block_profile_rate" envDefault:"5" env:"BLOCK_PROFILE_RATE"`
}

type PyroscopeBasicAuth struct {
	Username string `yaml:"username,omitempty" env:"USERNAME"`
	Password string `yaml:"password,omitempty" env:"PASSWORD"`
}

type BackoffJitterRetry struct {
	Enabled     bool          `yaml:"enabled" envDefault:"true" env:"RETRY_ENABLED"`
	Algorithm   string        `yaml:"algorithm" envDefault:"backoff_jitter" env:"RETRY_ALGORITHM"`
	MaxAttempts int           `yaml:"max_attempts" envDefault:"5" env:"RETRY_MAX_ATTEMPTS"`
	MaxDuration time.Duration `yaml:"max_duration" envDefault:"10s" env:"RETRY_MAX_DURATION"`
	Interval    time.Duration `yaml:"interval" envDefault:"3s" env:"RETRY_INTERVAL"`
	Expression  string        `yaml:"expression,omitempty" env:"RETRY_EXPRESSION" envDefault:"IsRetryableStatusCode() || IsConnectionError() || IsTimeout()"`
}

type SubgraphCacheControlRule struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
}

type CacheControlPolicy struct {
	Enabled bool   `yaml:"enabled" envDefault:"false" env:"CACHE_CONTROL_POLICY_ENABLED"`
	Value   string `yaml:"value" env:"CACHE_CONTROL_POLICY_VALUE"`
	// MissingNoStore merges a fetch with no caching directives as no-store.
	MissingNoStore bool                       `yaml:"missing_no_store" envDefault:"false" env:"CACHE_CONTROL_POLICY_MISSING_NO_STORE"`
	Subgraphs      []SubgraphCacheControlRule `yaml:"subgraphs,omitempty"`
}

// HeaderRules configures header propagation between the client, the router and
// the subgraphs (the top-level `headers` key).
type HeaderRules struct {
	// All is a set of rules that apply to all subgraph requests and responses.
	All *GlobalHeaderRule `yaml:"all,omitempty"`
	// Subgraphs maps a subgraph name to rules that apply only to that subgraph.
	// They are applied after the rules in All.
	Subgraphs map[string]*GlobalHeaderRule `yaml:"subgraphs,omitempty"`
	// CookieWhitelist lists the cookie keys forwarded to subgraphs. If empty, all
	// cookies are forwarded. It has no effect unless the Cookie header is propagated.
	CookieWhitelist []string `yaml:"cookie_whitelist,omitempty"`
	// Router is a set of rules that apply to the router's response to the client.
	Router RouterHeaderRules `yaml:"router,omitempty"`
}

type RouterHeaderRules struct {
	// All is a set of rules that apply to all response
	Response []*RouterResponseHeaderRule `yaml:"response,omitempty"`
}

type GlobalHeaderRule struct {
	// Request is a set of rules that apply to requests
	Request  []*RequestHeaderRule  `yaml:"request,omitempty"`
	Response []*ResponseHeaderRule `yaml:"response,omitempty"`
}

type HeaderRuleOperation string

const (
	// HeaderRuleOperationPropagate forwards the named or matching headers as they
	// are, optionally renamed or with a default value when they are missing.
	HeaderRuleOperationPropagate HeaderRuleOperation = "propagate"
	// HeaderRuleOperationSet sets a header to a static value, an expression result
	// or the contents of a file.
	HeaderRuleOperationSet HeaderRuleOperation = "set"
	// HeaderRuleOperationRemove removes the named or matching headers from the
	// request forwarded to the subgraph.
	HeaderRuleOperationRemove HeaderRuleOperation = "remove"
)

type HeaderRule interface {
	GetOperation() HeaderRuleOperation
	GetMatching() string
}

type RequestHeaderRule struct {
	// Operation describes the header operation to perform e.g. "propagate"
	Operation HeaderRuleOperation `yaml:"op"`
	// Propagate options
	// Matching is the regex to match the header name against
	Matching    string `yaml:"matching"`
	NegateMatch bool   `yaml:"negate_match,omitempty"`
	// Named is the exact header name to match
	Named string `yaml:"named"`
	// Rename renames the header's key to the provided value
	Rename string `yaml:"rename,omitempty"`
	// Default is the default value to set if the header is not present
	Default string `yaml:"default"`

	// Set header options
	// Name is the name of the header to set
	Name string `yaml:"name"`
	// Value is the static value to set for the header
	Value string `yaml:"value"`
	// Expression is the Expr Lang expression to evaluate for dynamic header values
	Expression string `yaml:"expression"`
	// ValueFrom is deprecated in favor of Expression. Use Expression instead.
	ValueFrom *CustomDynamicAttribute `yaml:"value_from,omitempty"`
	// FromFile sources the header value from a file's contents. The file is
	// loaded into memory and refreshed at RefreshInterval, so reads on the
	// request hot path do not touch disk.
	FromFile *FileHeaderSource `yaml:"from_file,omitempty"`
}

type FileHeaderSource struct {
	Path            string        `yaml:"path"`
	RefreshInterval time.Duration `yaml:"refresh_interval,omitempty"`
	Prefix          string        `yaml:"prefix,omitempty"`
}

func (r *RequestHeaderRule) GetOperation() HeaderRuleOperation {
	return r.Operation
}

func (r *RequestHeaderRule) GetMatching() string {
	return r.Matching
}

type ResponseHeaderRuleAlgorithm string

const (
	// ResponseHeaderRuleAlgorithmFirstWrite propagates the first response header from a subgraph to the client
	ResponseHeaderRuleAlgorithmFirstWrite ResponseHeaderRuleAlgorithm = "first_write"
	// ResponseHeaderRuleAlgorithmLastWrite propagates the last response header from a subgraph to the client
	ResponseHeaderRuleAlgorithmLastWrite ResponseHeaderRuleAlgorithm = "last_write"
	// ResponseHeaderRuleAlgorithmAppend appends all response headers from all subgraphs to a comma separated list of values in the client response
	ResponseHeaderRuleAlgorithmAppend ResponseHeaderRuleAlgorithm = "append"
	// ResponseHeaderRuleAlgorithmMostRestrictiveCacheControl propagates the most restrictive cache control header from all subgraph responses to the client
	ResponseHeaderRuleAlgorithmMostRestrictiveCacheControl ResponseHeaderRuleAlgorithm = "most_restrictive_cache_control"
)

type RouterResponseHeaderRule struct {
	// Set header options
	Name       string `yaml:"name"`
	Expression string `yaml:"expression"`
}

type ResponseHeaderRule struct {
	// Operation describes the header operation to perform e.g. "propagate"
	Operation HeaderRuleOperation `yaml:"op"`
	// Matching is the regex to match the header name against
	Matching    string `yaml:"matching"`
	NegateMatch bool   `yaml:"negate_match,omitempty"`
	// Named is the exact header name to match
	Named string `yaml:"named"`
	// Rename renames the header's key to the provided value
	Rename string `yaml:"rename,omitempty"`
	// Default is the default value to set if the header is not present
	Default string `yaml:"default"`
	// Algorithm is the algorithm to use when multiple headers are present
	Algorithm ResponseHeaderRuleAlgorithm `yaml:"algorithm,omitempty"`

	// Set header options
	// Name is the name of the header to set
	Name string `yaml:"name"`
	// Value is the value of the header to set
	Value string `yaml:"value"`
}

func (r *ResponseHeaderRule) GetOperation() HeaderRuleOperation {
	return r.Operation
}

func (r *ResponseHeaderRule) GetMatching() string {
	return r.Matching
}

type EngineDebugConfiguration struct {
	PrintOperationTransformations bool `envDefault:"false" env:"ENGINE_DEBUG_PRINT_OPERATION_TRANSFORMATIONS" yaml:"print_operation_transformations"`
	PrintOperationEnableASTRefs   bool `envDefault:"false" env:"ENGINE_DEBUG_PRINT_OPERATION_ENABLE_AST_REFS" yaml:"print_operation_enable_ast_refs"`
	PrintPlanningPaths            bool `envDefault:"false" env:"ENGINE_DEBUG_PRINT_PLANNING_PATHS" yaml:"print_planning_paths"`
	PrintQueryPlans               bool `envDefault:"false" env:"ENGINE_DEBUG_PRINT_QUERY_PLANS" yaml:"print_query_plans"`
	PrintIntermediateQueryPlans   bool `envDefault:"false" env:"ENGINE_DEBUG_PRINT_INTERMEDIATE_QUERY_PLANS" yaml:"print_intermediate_query_plans"`
	PrintNodeSuggestions          bool `envDefault:"false" env:"ENGINE_DEBUG_PRINT_NODE_SUGGESTIONS" yaml:"print_node_suggestions"`
	ConfigurationVisitor          bool `envDefault:"false" env:"ENGINE_DEBUG_CONFIGURATION_VISITOR" yaml:"configuration_visitor"`
	PlanningVisitor               bool `envDefault:"false" env:"ENGINE_DEBUG_PLANNING_VISITOR" yaml:"planning_visitor"`
	DatasourceVisitor             bool `envDefault:"false" env:"ENGINE_DEBUG_DATASOURCE_VISITOR" yaml:"datasource_visitor"`
	ReportWebSocketConnections    bool `envDefault:"false" env:"ENGINE_DEBUG_REPORT_WEBSOCKET_CONNECTIONS" yaml:"report_websocket_connections"`
	ReportMemoryUsage             bool `envDefault:"false" env:"ENGINE_DEBUG_REPORT_MEMORY_USAGE" yaml:"report_memory_usage"`
	EnableResolverDebugging       bool `envDefault:"false" env:"ENGINE_DEBUG_ENABLE_RESOLVER_DEBUGGING" yaml:"enable_resolver_debugging"`
	// EnablePersistedOperationsCacheResponseHeader is deprecated, use EnableCacheResponseHeaders instead.
	EnablePersistedOperationsCacheResponseHeader bool `envDefault:"false" env:"ENGINE_DEBUG_ENABLE_PERSISTED_OPERATIONS_CACHE_RESPONSE_HEADER" yaml:"enable_persisted_operations_cache_response_header"`
	// EnableNormalizationCacheResponseHeader is deprecated, use EnableCacheResponseHeaders instead.
	EnableNormalizationCacheResponseHeader bool `envDefault:"false" env:"ENGINE_DEBUG_ENABLE_NORMALIZATION_CACHE_RESPONSE_HEADER" yaml:"enable_normalization_cache_response_header"`
	EnableCacheResponseHeaders             bool `envDefault:"false" env:"ENGINE_DEBUG_ENABLE_CACHE_RESPONSE_HEADERS" yaml:"enable_cache_response_headers"`
	AlwaysIncludeQueryPlan                 bool `envDefault:"false" env:"ENGINE_DEBUG_ALWAYS_INCLUDE_QUERY_PLAN" yaml:"always_include_query_plan"`
	AlwaysSkipLoader                       bool `envDefault:"false" env:"ENGINE_DEBUG_ALWAYS_SKIP_LOADER" yaml:"always_skip_loader"`
	SynchronousCacheWrites                 bool `envDefault:"false" env:"ENGINE_DEBUG_SYNCHRONOUS_CACHE_WRITES" yaml:"synchronous_cache_writes"`
}

type ExecutionPlanCacheConfiguration struct {
	MaxBytes int64 `envDefault:"0" env:"MAX_BYTES" yaml:"max_bytes,omitempty"`
}

type EngineExecutionConfiguration struct {
	Debug              EngineDebugConfiguration `yaml:"debug"`
	EnableSingleFlight bool                     `envDefault:"true" env:"ENGINE_ENABLE_SINGLE_FLIGHT" yaml:"enable_single_flight"`
	// ForceEnableSingleFlight always enables single flight, except for mutations
	// By default, SingleFlight / Request Deduplication is disabled when PreOriginHandlers are configured
	// This is because PreOriginHandlers can modify request headers, which has influence on the request deduplication key
	// If you're sure that your PreOriginHandlers won't interfere with the request deduplication key, you can enable it with this flag
	ForceEnableSingleFlight           bool `envDefault:"false" env:"ENGINE_FORCE_ENABLE_SINGLE_FLIGHT" yaml:"force_enable_single_flight"`
	EnableInboundRequestDeduplication bool `envDefault:"true" env:"ENGINE_ENABLE_INBOUND_REQUEST_DEDUPLICATION" yaml:"enable_inbound_request_deduplication"`
	// ForceEnableInboundRequestDeduplication forces enable inbound request deduplication, even when PreOriginHandlers are configured
	ForceEnableInboundRequestDeduplication bool `envDefault:"false" env:"ENGINE_FORCE_ENABLE_INBOUND_REQUEST_DEDUPLICATION" yaml:"force_enable_inbound_request_deduplication"`

	EnableRequestTracing bool `envDefault:"true" env:"ENGINE_ENABLE_REQUEST_TRACING" yaml:"enable_request_tracing"`
	// ForceUnauthenticatedRequestTracing always enables request tracing for unauthenticated requests,
	// even when Development Mode is not enabled. USE WITH CAUTION.
	ForceUnauthenticatedRequestTracing bool `envDefault:"false" env:"ENGINE_FORCE_UNAUTHENTICATED_REQUEST_TRACING" yaml:"force_unauthenticated_request_tracing"`

	// Deprecated: EnableExecutionPlanCacheResponseHeader is deprecated, use EngineDebugConfiguration.EnableCacheResponseHeaders instead.
	EnableExecutionPlanCacheResponseHeader bool `envDefault:"false" env:"ENGINE_ENABLE_EXECUTION_PLAN_CACHE_RESPONSE_HEADER" yaml:"enable_execution_plan_cache_response_header"`

	MaxConcurrentResolvers int `envDefault:"1024" env:"ENGINE_MAX_CONCURRENT_RESOLVERS" yaml:"max_concurrent_resolvers,omitempty"`

	// Deprecated: The router ignores this option and warns when it is set.
	EnableNetPoll *bool `env:"ENGINE_ENABLE_NET_POLL" yaml:"enable_net_poll,omitempty"`

	ExecutionPlanCacheSize                           int64                           `envDefault:"1024" env:"ENGINE_EXECUTION_PLAN_CACHE_SIZE" yaml:"execution_plan_cache_size,omitempty"`
	ExecutionPlanCache                               ExecutionPlanCacheConfiguration `yaml:"execution_plan_cache,omitempty" envPrefix:"ENGINE_EXECUTION_PLAN_CACHE_"`
	SlowPlanCacheSize                                int64                           `envDefault:"300" env:"ENGINE_SLOW_PLAN_CACHE_SIZE" yaml:"slow_plan_cache_size,omitempty"`
	SlowPlanCacheThreshold                           time.Duration                   `envDefault:"100ms" env:"ENGINE_SLOW_PLAN_CACHE_THRESHOLD" yaml:"slow_plan_cache_threshold,omitempty"`
	MinifySubgraphOperations                         bool                            `envDefault:"true" env:"ENGINE_MINIFY_SUBGRAPH_OPERATIONS" yaml:"minify_subgraph_operations"`
	EnablePersistedOperationsCache                   bool                            `envDefault:"true" env:"ENGINE_ENABLE_PERSISTED_OPERATIONS_CACHE" yaml:"enable_persisted_operations_cache"`
	EnableNormalizationCache                         bool                            `envDefault:"true" env:"ENGINE_ENABLE_NORMALIZATION_CACHE" yaml:"enable_normalization_cache"`
	NormalizationCacheSize                           int64                           `envDefault:"1024" env:"ENGINE_NORMALIZATION_CACHE_SIZE" yaml:"normalization_cache_size,omitempty"`
	OperationHashCacheSize                           int64                           `envDefault:"2048" env:"ENGINE_OPERATION_HASH_CACHE_SIZE" yaml:"operation_hash_cache_size,omitempty"`
	ParseKitPoolSize                                 int                             `envDefault:"16" env:"ENGINE_PARSEKIT_POOL_SIZE" yaml:"parsekit_pool_size,omitempty"`
	EnableValidationCache                            bool                            `envDefault:"true" env:"ENGINE_ENABLE_VALIDATION_CACHE" yaml:"enable_validation_cache"`
	ValidationCacheSize                              int64                           `envDefault:"1024" env:"ENGINE_VALIDATION_CACHE_SIZE" yaml:"validation_cache_size,omitempty"`
	DisableExposingVariablesContentOnValidationError bool                            `envDefault:"false" env:"ENGINE_DISABLE_EXPOSING_VARIABLES_CONTENT_ON_VALIDATION_ERROR" yaml:"disable_exposing_variables_content_on_validation_error"`
	ResolverMaxRecyclableParserSize                  int                             `envDefault:"32768" env:"ENGINE_RESOLVER_MAX_RECYCLABLE_PARSER_SIZE" yaml:"resolver_max_recyclable_parser_size,omitempty"`
	EnableSubgraphFetchOperationName                 bool                            `envDefault:"false" env:"ENGINE_ENABLE_SUBGRAPH_FETCH_OPERATION_NAME" yaml:"enable_subgraph_fetch_operation_name"`
	DisableVariablesRemapping                        bool                            `envDefault:"false" env:"ENGINE_DISABLE_VARIABLES_REMAPPING" yaml:"disable_variables_remapping"`
	EnableRequireFetchReasons                        bool                            `envDefault:"false" env:"ENGINE_ENABLE_REQUIRE_FETCH_REASONS" yaml:"enable_require_fetch_reasons"`
	SubscriptionFetchTimeout                         time.Duration                   `envDefault:"30s" env:"ENGINE_SUBSCRIPTION_FETCH_TIMEOUT" yaml:"subscription_fetch_timeout,omitempty"`
	SSEServerWriteTimeout                            time.Duration                   `envDefault:"10s" env:"ENGINE_SSE_SERVER_WRITE_TIMEOUT" yaml:"sse_server_write_timeout,omitempty"`
	EnableDefer                                      bool                            `envDefault:"false" env:"ENGINE_ENABLE_DEFER" yaml:"enable_defer"`
	// EnableConditionalPlanning keeps @skip, @include and @defer conditions in the query plan,
	// so one cached plan serves every combination of their variables.
	// Enabled by default, set to false to plan each combination separately.
	EnableConditionalPlanning *bool `env:"ENGINE_ENABLE_CONDITIONAL_PLANNING" yaml:"enable_conditional_planning,omitempty"`

	// EnableDirectHTTP1Subgraphs permits the engine to send eligible requests directly.
	EnableDirectHTTP1Subgraphs bool `envDefault:"true" env:"ENGINE_ENABLE_DIRECT_HTTP1_SUBGRAPHS" yaml:"enable_direct_http1_subgraphs"`

	// EnableMultiFetch merges entity fetches to the same subgraph that execute
	// in the same wave into a single batched request with aliased _entities fields.
	// Enabled by default, set to false to send one request per entity fetch.
	EnableMultiFetch bool `envDefault:"true" env:"ENGINE_ENABLE_MULTI_FETCH" yaml:"enable_multi_fetch"`
	// EnableEntityReuse lets matching _entities fetches from the same subgraph
	// share field values within a single query request.
	EnableEntityReuse bool `envDefault:"true" env:"ENGINE_ENABLE_ENTITY_REUSE" yaml:"enable_entity_reuse"`
	// EnableScheduleFetches replaces the legacy wave-based fetch organizers with the
	// dependency-aware fetch scheduler (component-split, chain-inlined execution trees).
	// Enabled by default, set to false to fall back to the wave-based organizers.
	EnableScheduleFetches bool `envDefault:"true" env:"ENGINE_ENABLE_SCHEDULE_FETCHES" yaml:"enable_schedule_fetches"`
	// EnableGRPCWireEncoding encodes gRPC request messages directly to the protobuf wire format.
	// This is faster and uses less memory, because the router does not build dynamic protobuf messages.
	// Enabled by default. Set to false to build request messages with protoreflect.
	// Use this only as a fallback if a gRPC subgraph receives an incorrect request with wire encoding.
	EnableGRPCWireEncoding bool `envDefault:"true" env:"ENGINE_ENABLE_GRPC_WIRE_ENCODING" yaml:"enable_grpc_wire_encoding"`

	// Server-side WebSocket handler options (router accepting client connections)
	WebSocketServerReadTimeout  time.Duration `envDefault:"5s" env:"ENGINE_WEBSOCKET_SERVER_READ_TIMEOUT" yaml:"websocket_server_read_timeout,omitempty"`
	WebSocketServerWriteTimeout time.Duration `envDefault:"10s" env:"ENGINE_WEBSOCKET_SERVER_WRITE_TIMEOUT" yaml:"websocket_server_write_timeout,omitempty"`

	// Deprecated: The router ignores this option and warns when it is set.
	WebSocketServerPollTimeout *time.Duration `env:"ENGINE_WEBSOCKET_SERVER_POLL_TIMEOUT" yaml:"websocket_server_poll_timeout,omitempty"`

	// Deprecated: The router ignores this option and warns when it is set.
	WebSocketServerConnBufferSize *int `env:"ENGINE_WEBSOCKET_SERVER_CONN_BUFFER_SIZE" yaml:"websocket_server_conn_buffer_size,omitempty"`

	// Subscription client options (router connecting to subgraphs)
	WebSocketClientWriteTimeout time.Duration `envDefault:"10s" env:"ENGINE_WEBSOCKET_CLIENT_WRITE_TIMEOUT" yaml:"websocket_client_write_timeout,omitempty"`
	WebSocketClientReadLimit    BytesString   `envDefault:"1MB" env:"ENGINE_WEBSOCKET_CLIENT_READ_LIMIT" yaml:"websocket_client_read_limit,omitempty"`
	WebSocketClientPingInterval time.Duration `envDefault:"15s" env:"ENGINE_WEBSOCKET_CLIENT_PING_INTERVAL" yaml:"websocket_client_ping_interval,omitempty"`
	WebSocketClientPingTimeout  time.Duration `envDefault:"30s" env:"ENGINE_WEBSOCKET_CLIENT_PING_TIMEOUT" yaml:"websocket_client_ping_timeout,omitempty"`
	WebSocketClientAckTimeout   time.Duration `envDefault:"30s" env:"ENGINE_WEBSOCKET_CLIENT_ACK_TIMEOUT" yaml:"websocket_client_ack_timeout,omitempty"`

	ValidateRequiredExternalFields bool `envDefault:"false" env:"ENGINE_VALIDATE_REQUIRED_EXTERNAL_FIELDS" yaml:"validate_required_external_fields"`

	RelaxSubgraphOperationFieldSelectionMergingNullability bool `envDefault:"false" env:"ENGINE_RELAX_SUBGRAPH_OPERATION_FIELD_SELECTION_MERGING_NULLABILITY" yaml:"relax_subgraph_operation_field_selection_merging_nullability"`

	AllowStringLiteralsForEnums bool `envDefault:"false" env:"ENGINE_ALLOW_STRING_LITERALS_FOR_ENUMS" yaml:"allow_string_literals_for_enums"`

	ValidateInlineArguments ValidateInlineArguments `yaml:"validate_inline_arguments" envPrefix:"ENGINE_VALIDATE_INLINE_ARGUMENTS_"`
}

// ConditionalPlanningEnabled reports whether conditional planning is on, which is the default.
func (c EngineExecutionConfiguration) ConditionalPlanningEnabled() bool {
	return c.EnableConditionalPlanning == nil || *c.EnableConditionalPlanning
}

type BlockOperationConfiguration struct {
	Enabled   bool   `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	Condition string `yaml:"condition" env:"CONDITION"`
}

type SecurityConfiguration struct {
	BlockMutations              BlockOperationConfiguration `yaml:"block_mutations" envPrefix:"SECURITY_BLOCK_MUTATIONS_"`
	BlockSubscriptions          BlockOperationConfiguration `yaml:"block_subscriptions" envPrefix:"SECURITY_BLOCK_SUBSCRIPTIONS_"`
	BlockNonPersistedOperations BlockOperationConfiguration `yaml:"block_non_persisted_operations" envPrefix:"SECURITY_BLOCK_NON_PERSISTED_OPERATIONS_"`
	BlockPersistedOperations    BlockOperationConfiguration `yaml:"block_persisted_operations" envPrefix:"SECURITY_BLOCK_PERSISTED_OPERATIONS_"`
	ComplexityCalculationCache  *ComplexityCalculationCache `yaml:"complexity_calculation_cache"`
	ComplexityLimits            *ComplexityLimits           `yaml:"complexity_limits"`
	CostControl                 *CostControl                `yaml:"cost_control" envPrefix:"SECURITY_COST_CONTROL_"`
	DepthLimit                  *QueryDepthConfiguration    `yaml:"depth_limit"`
	ParserLimits                ParserLimitsConfiguration   `yaml:"parser_limits"`
	NormalizationLimits         NormalizationLimits         `yaml:"normalization_limits"`
	OperationNameLengthLimit    int                         `yaml:"operation_name_length_limit" envDefault:"512" env:"SECURITY_OPERATION_NAME_LENGTH_LIMIT"` // 0 is disabled
}

type ParserLimitsConfiguration struct {
	ApproximateDepthLimit int `yaml:"approximate_depth_limit,omitempty" envDefault:"200"` // 0 means disabled
	TotalFieldsLimit      int `yaml:"total_fields_limit,omitempty" envDefault:"3500"`     // 0 means disabled
}

type NormalizationLimits struct {
	// MaxSelections is the maximum number of selections a document may hold while its
	// fragment spreads are expanded. The count covers the whole document: the selections
	// as sent, fragment definitions included, plus the copies and inline fragment wrappers
	// added for every fragment spread. It applies whether or not there is anything to
	// expand. 0 means disabled.
	MaxSelections int `yaml:"max_selections,omitempty" envDefault:"10000" env:"SECURITY_NORMALIZATION_LIMITS_MAX_SELECTIONS"`
}

type QueryDepthConfiguration struct {
	Enabled                   bool  `yaml:"enabled" envDefault:"false" env:"SECURITY_QUERY_DEPTH_ENABLED"`
	Limit                     int   `yaml:"limit,omitempty" envDefault:"0" env:"SECURITY_QUERY_DEPTH_LIMIT"`
	CacheSize                 int64 `yaml:"cache_size,omitempty" envDefault:"1024" env:"SECURITY_QUERY_DEPTH_CACHE_SIZE"`
	IgnorePersistedOperations bool  `yaml:"ignore_persisted_operations,omitempty" envDefault:"false" env:"SECURITY_QUERY_DEPTH_IGNORE_PERSISTED_OPERATIONS"`
}

type ComplexityCalculationCache struct {
	Enabled   bool  `yaml:"enabled" envDefault:"false" env:"SECURITY_COMPLEXITY_CACHE_ENABLED"`
	CacheSize int64 `yaml:"size,omitempty" envDefault:"1024" env:"SECURITY_COMPLEXITY_CACHE_SIZE"`
}

// ComplexityLimitsMode defines how complexity limits behave.
type ComplexityLimitsMode string

const (
	ComplexityLimitsModeUnset   ComplexityLimitsMode = ""
	ComplexityLimitsModeMeasure ComplexityLimitsMode = "measure"
	ComplexityLimitsModeEnforce ComplexityLimitsMode = "enforce"
)

type ComplexityLimits struct {
	// Mode controls complexity limits behavior:
	// - "measure": calculates complexity without rejecting operations (for monitoring)
	// - "enforce": calculates complexity and rejects operations exceeding limits
	Mode ComplexityLimitsMode `yaml:"mode,omitempty"`

	Depth            *ComplexityLimit `yaml:"depth"`
	TotalFields      *ComplexityLimit `yaml:"total_fields"`
	RootFields       *ComplexityLimit `yaml:"root_fields"`
	RootFieldAliases *ComplexityLimit `yaml:"root_field_aliases"`

	// When set to true, complexity validation is ignored for all introspection queries.
	IgnoreIntrospection bool `yaml:"ignore_introspection" envDefault:"false" env:"SECURITY_COMPLEXITY_IGNORE_INTROSPECTION"`
}

// CostControlMode defines how cost control behaves.
type CostControlMode string

const (
	CostControlModeMeasure CostControlMode = "measure"
	CostControlModeEnforce CostControlMode = "enforce"
)

// CostControl configures cost control based on @cost and @listSize directives.
type CostControl struct {
	// Enabled controls whether cost control is active.
	// When true, the router calculates costs for every operation.
	Enabled bool `yaml:"enabled" envDefault:"false" env:"ENABLED"`

	// Mode controls cost control behavior:
	// - "measure": calculates costs without rejecting operations (for monitoring)
	// - "enforce": calculates costs and rejects operations exceeding the estimated limit
	Mode CostControlMode `yaml:"mode,omitempty" envDefault:"measure" env:"MODE"`

	// MaxEstimatedLimit is the maximum allowed estimated cost for a query.
	// Requires Mode set to "enforce". Operations exceeding this limit are rejected.
	MaxEstimatedLimit int `yaml:"max_estimated_limit,omitempty" env:"MAX_ESTIMATED_LIMIT"`

	// EstimatedListSize is the default assumed size for list fields when no @listSize directive
	// nor slicing argument is provided. Used as a multiplier for estimated cost calculation.
	EstimatedListSize int `yaml:"estimated_list_size,omitempty" env:"ESTIMATED_LIST_SIZE"`

	// ExposeHeaders adds X-WG-Cost-* response headers.
	ExposeHeaders bool `yaml:"expose_headers,omitempty" envDefault:"false" env:"EXPOSE_HEADERS"`

	// IgnoreImplementingTypeWeights, when true, ignores @cost weights contributed by
	// implementing types on abstract (interface/union) fields that have no weight of
	// their own. Emulates Apollo's cost behavior.
	IgnoreImplementingTypeWeights bool `yaml:"ignore_implementing_type_weights,omitempty" envDefault:"false" env:"IGNORE_IMPLEMENTING_TYPE_WEIGHTS"`
}

type EnforcementMode string

const (
	EnforcementModeOff        EnforcementMode = "off"
	EnforcementModePermissive EnforcementMode = "permissive"
	EnforcementModeStrict     EnforcementMode = "strict"
)

type ValidateInlineArguments struct {
	Mode                       EnforcementMode `yaml:"mode,omitempty" envDefault:"off" env:"MODE"`
	EnforceHTTPStatusCode      int             `yaml:"enforce_http_status_code,omitempty" envDefault:"400" env:"ENFORCE_HTTP_STATUS_CODE"`
	ErrorCode                  string          `yaml:"error_code,omitempty" envDefault:"INLINE_ARGUMENT_VALUES_NOT_ALLOWED" env:"ERROR_CODE"`
	ErrorMessage               string          `yaml:"error_message,omitempty" envDefault:"Inline argument values are not allowed. Use variables instead." env:"ERROR_MESSAGE"`
	IncludePersistedOperations bool            `yaml:"include_persisted_operations,omitempty" envDefault:"false" env:"INCLUDE_PERSISTED_OPERATIONS"`
	ReturnInResponseExtensions bool            `yaml:"return_in_response_extensions,omitempty" envDefault:"false" env:"RETURN_IN_RESPONSE_EXTENSIONS"`
}

// Enabled reports whether the policy is active in any mode.
func (d ValidateInlineArguments) Enabled() bool {
	return d.Mode == EnforcementModePermissive || d.Mode == EnforcementModeStrict
}

// Enforcing reports whether the policy rejects offending operations.
func (d ValidateInlineArguments) Enforcing() bool {
	return d.Mode == EnforcementModeStrict
}

type ComplexityLimit struct {
	Enabled                   bool `yaml:"enabled" envDefault:"false"`
	Limit                     int  `yaml:"limit,omitempty" envDefault:"0"`
	IgnorePersistedOperations bool `yaml:"ignore_persisted_operations,omitempty" envDefault:"false"`
}

func (c *ComplexityLimit) ApplyLimit(isPersistent bool) bool {
	return c.Enabled && (!isPersistent || !c.IgnorePersistedOperations)
}

type OverrideRoutingURLConfiguration struct {
	Subgraphs map[string]string `yaml:"subgraphs"`
}

type SubgraphOverridesConfiguration struct {
	RoutingURL                       string `yaml:"routing_url"`
	SubscriptionURL                  string `yaml:"subscription_url"`
	SubscriptionProtocol             string `yaml:"subscription_protocol"`
	SubscriptionWebsocketSubprotocol string `yaml:"subscription_websocket_subprotocol"`
}

type OverridesConfiguration struct {
	Subgraphs map[string]SubgraphOverridesConfiguration `yaml:"subgraphs"`
}

type JWKSConfiguration struct {
	URL               string            `yaml:"url"`
	AllowedUse        []string          `yaml:"allowed_use"`
	Algorithms        []string          `yaml:"algorithms"`
	RefreshInterval   time.Duration     `yaml:"refresh_interval" envDefault:"1m"`
	RefreshUnknownKID RefreshUnknownKID `yaml:"refresh_unknown_kid"`

	// For secret based where we need to create a jwk  entry with
	// a key id and algorithm
	Secret    string `yaml:"secret"`
	Algorithm string `yaml:"symmetric_algorithm"`
	KeyId     string `yaml:"header_key_id"`

	// Common
	Audiences []string `yaml:"audiences"`
	Issuers   []string `yaml:"issuers"`
}

type RefreshUnknownKID struct {
	Enabled  bool          `yaml:"enabled" envDefault:"false"`
	MaxWait  time.Duration `yaml:"max_wait" envDefault:"2m"`
	Interval time.Duration `yaml:"interval" envDefault:"30s"`
	Burst    int           `yaml:"burst" envDefault:"2"`
}

type HeaderSource struct {
	Type          string   `yaml:"type"`
	Name          string   `yaml:"name"`
	ValuePrefixes []string `yaml:"value_prefixes"`
}

// JWTOnError controls how JWT credential failures are handled.
type JWTOnError string

const (
	JWTOnErrorReject   JWTOnError = "reject"
	JWTOnErrorContinue JWTOnError = "continue"
)

type JWTAuthenticationConfiguration struct {
	JWKS              []JWKSConfiguration `yaml:"jwks"`
	ScopeClaim        string              `yaml:"scope_claim" envDefault:"scope"`
	HeaderName        string              `yaml:"header_name" envDefault:"Authorization"`
	HeaderValuePrefix string              `yaml:"header_value_prefix" envDefault:"Bearer"`
	HeaderSources     []HeaderSource      `yaml:"header_sources"`
	// OnError controls whether invalid JWT credentials reject the request or are ignored.
	// Required authentication and field authorization still apply.
	OnError JWTOnError `yaml:"on_error" envDefault:"reject"`
}

type AuthenticationConfiguration struct {
	JWT                 JWTAuthenticationConfiguration `yaml:"jwt"`
	IgnoreIntrospection bool                           `yaml:"ignore_introspection" envDefault:"false"`
}

type AuthorizationConfiguration struct {
	RequireAuthentication bool `yaml:"require_authentication" envDefault:"false" env:"REQUIRE_AUTHENTICATION"`
	// RejectOperationIfUnauthorized makes the router reject the whole GraphQL Operation if one field fails to authorize
	RejectOperationIfUnauthorized bool `yaml:"reject_operation_if_unauthorized" envDefault:"false" env:"REJECT_OPERATION_IF_UNAUTHORIZED"`
	// EnablePreFetchFieldAuthorization authorizes fields protected by an authorization rule in a single
	// batch call before any subgraph fetch executes (scope-only, independent of the returned data),
	// instead of filtering them out of the response after the fetch. This avoids fetching data that the
	// client is not authorized to see.
	EnablePreFetchFieldAuthorization bool `yaml:"enable_pre_fetch_field_authorization" envDefault:"false" env:"ENABLE_PRE_FETCH_FIELD_AUTHORIZATION"`
}

type RateLimitConfiguration struct {
	Enabled        bool                    `yaml:"enabled" envDefault:"false" env:"RATE_LIMIT_ENABLED"`
	Strategy       string                  `yaml:"strategy" envDefault:"simple" env:"RATE_LIMIT_STRATEGY"`
	SimpleStrategy RateLimitSimpleStrategy `yaml:"simple_strategy"`
	Storage        RedisConfiguration      `yaml:"storage"`
	// Debug ensures that retryAfter and resetAfter are set to stable values for testing
	// Debug also exposes the rate limit key in the response extension for debugging purposes
	Debug               bool                        `yaml:"debug" envDefault:"false" env:"RATE_LIMIT_DEBUG"`
	KeySuffixExpression string                      `yaml:"key_suffix_expression,omitempty" env:"RATE_LIMIT_KEY_SUFFIX_EXPRESSION"`
	ErrorExtensionCode  RateLimitErrorExtensionCode `yaml:"error_extension_code"`
	// ExcludeSubscriptions disables rate limiting for subscription operations only.
	ExcludeSubscriptions bool `yaml:"exclude_subscriptions" envDefault:"false" env:"RATE_LIMIT_EXCLUDE_SUBSCRIPTIONS"`
}

type RateLimitErrorExtensionCode struct {
	Enabled bool   `yaml:"enabled" envDefault:"true" env:"RATE_LIMIT_ERROR_EXTENSION_CODE_ENABLED"`
	Code    string `yaml:"code" envDefault:"RATE_LIMIT_EXCEEDED" env:"RATE_LIMIT_ERROR_EXTENSION_CODE"`
}

type RedisConfiguration struct {
	URLs           []string `yaml:"urls,omitempty" env:"RATE_LIMIT_REDIS_URLS"`
	ClusterEnabled bool     `yaml:"cluster_enabled,omitempty" envDefault:"false" env:"RATE_LIMIT_REDIS_CLUSTER_ENABLED"`
	KeyPrefix      string   `yaml:"key_prefix,omitempty" envDefault:"cosmo_rate_limit" env:"RATE_LIMIT_REDIS_KEY_PREFIX"`
}

type RateLimitSimpleStrategy struct {
	Rate                           int                 `yaml:"rate" envDefault:"10" env:"RATE_LIMIT_SIMPLE_RATE"`
	Burst                          int                 `yaml:"burst" envDefault:"10" env:"RATE_LIMIT_SIMPLE_BURST"`
	Period                         time.Duration       `yaml:"period" envDefault:"1s" env:"RATE_LIMIT_SIMPLE_PERIOD"`
	RejectExceedingRequests        bool                `yaml:"reject_exceeding_requests" envDefault:"false" env:"RATE_LIMIT_SIMPLE_REJECT_EXCEEDING_REQUESTS"`
	RejectStatusCode               int                 `yaml:"reject_status_code" envDefault:"200" env:"RATE_LIMIT_SIMPLE_REJECT_STATUS_CODE"`
	HideStatsFromResponseExtension bool                `yaml:"hide_stats_from_response_extension" envDefault:"false" env:"RATE_LIMIT_SIMPLE_HIDE_STATS_FROM_RESPONSE_EXTENSION"`
	Overrides                      []RateLimitOverride `yaml:"overrides,omitempty"`
}

type RateLimitOverride struct {
	Matching string        `yaml:"matching"`
	Rate     int           `yaml:"rate"`
	Burst    int           `yaml:"burst"`
	Period   time.Duration `yaml:"period"`
}

type CDNConfiguration struct {
	URL       string      `yaml:"url" env:"CDN_URL" envDefault:"https://cosmo-cdn.wundergraph.com"`
	CacheSize BytesString `yaml:"cache_size,omitempty" env:"CDN_CACHE_SIZE" envDefault:"100MB"`
}

type NatsTokenBasedAuthentication struct {
	Token *string `yaml:"token,omitempty"`
}

type NatsCredentialsAuthentication struct {
	Password *string `yaml:"password,omitempty"`
	Username *string `yaml:"username,omitempty"`
}

type NatsAuthentication struct {
	UserInfo                     NatsCredentialsAuthentication `yaml:"user_info"`
	NatsTokenBasedAuthentication `yaml:"token,inline"`
}

type NatsTLSConfiguration struct {
	InsecureSkipCaVerification bool   `yaml:"insecure_skip_ca_verification,omitempty"`
	CaFile                     string `yaml:"ca_file,omitempty"`
	CertFile                   string `yaml:"cert_file,omitempty"`
	KeyFile                    string `yaml:"key_file,omitempty"`
}

type NatsEventSource struct {
	ID                               string                `yaml:"id,omitempty"`
	URL                              string                `yaml:"url,omitempty"`
	Authentication                   *NatsAuthentication   `yaml:"authentication,omitempty"`
	TLS                              *NatsTLSConfiguration `yaml:"tls,omitempty"`
	DeleteDurableConsumersOnShutdown bool                  `yaml:"experiment_delete_durable_consumers_on_shutdown"`
}

func (n NatsEventSource) GetID() string {
	return n.ID
}

type KafkaSASLPlainAuthentication struct {
	Password *string `yaml:"password,omitempty"`
	Username *string `yaml:"username,omitempty"`
}

func (k KafkaSASLPlainAuthentication) IsSet() bool {
	return k.Username != nil && k.Password != nil
}

type KafkaSASLSCRAMMechanism string

const (
	KafkaSASLSCRAMMechanismSCRAM256 KafkaSASLSCRAMMechanism = "SCRAM-SHA-256"
	KafkaSASLSCRAMMechanismSCRAM512 KafkaSASLSCRAMMechanism = "SCRAM-SHA-512"
)

type KafkaSASLSCRAMAuthentication struct {
	Password  *string                  `yaml:"password,omitempty"`
	Username  *string                  `yaml:"username,omitempty"`
	Mechanism *KafkaSASLSCRAMMechanism `yaml:"mechanism,omitempty"`
}

func (k KafkaSASLSCRAMAuthentication) IsSet() bool {
	return k.Username != nil && k.Password != nil && k.Mechanism != nil
}

type KafkaAuthentication struct {
	SASLPlain KafkaSASLPlainAuthentication `yaml:"sasl_plain,omitempty"`
	SASLSCRAM KafkaSASLSCRAMAuthentication `yaml:"sasl_scram,omitempty"`
}

type KafkaTLSConfiguration struct {
	Enabled bool `yaml:"enabled" envDefault:"false"`
}

type KafkaEventSource struct {
	ID             string                 `yaml:"id,omitempty"`
	Brokers        []string               `yaml:"brokers,omitempty"`
	Authentication *KafkaAuthentication   `yaml:"authentication,omitempty"`
	TLS            *KafkaTLSConfiguration `yaml:"tls,omitempty"`
	FetchMaxWait   time.Duration          `yaml:"fetch_max_wait,omitempty"`
}

func (k KafkaEventSource) GetID() string {
	return k.ID
}

type RedisEventSource struct {
	ID             string   `yaml:"id,omitempty"`
	URLs           []string `yaml:"urls,omitempty"`
	ClusterEnabled bool     `yaml:"cluster_enabled"`
}

func (r RedisEventSource) GetID() string {
	return r.ID
}

type EventProviders struct {
	Nats  []NatsEventSource  `yaml:"nats,omitempty"`
	Kafka []KafkaEventSource `yaml:"kafka,omitempty"`
	Redis []RedisEventSource `yaml:"redis,omitempty"`
}

type EventsConfiguration struct {
	Providers EventProviders `yaml:"providers,omitempty"`
	// SkipUnavailableProviders allows the router to start even when an event provider
	// referenced by the execution config is unavailable: either not defined in the router
	// configuration, or defined but unreachable at startup (e.g. the broker is down).
	// When enabled, the router logs an error and starts anyway instead of failing. A
	// provider that is not defined has its data sources skipped; a provider that fails to
	// connect keeps a resilient client that reconnects in the background, so the affected
	// fields are only temporarily unavailable and recover without a restart once the broker
	// becomes reachable again. The rest of the graph keeps serving traffic throughout.
	SkipUnavailableProviders bool                            `yaml:"skip_unavailable_providers" envDefault:"true" env:"EVENTS_SKIP_UNAVAILABLE_PROVIDERS"`
	Handlers                 StreamsHandlerConfiguration     `yaml:"handlers,omitempty"`
	DeliveryGuarantees       DeliveryGuaranteesConfiguration `yaml:"delivery_guarantees,omitempty"`
}

// DeliveryGuaranteesConfiguration configures the delivery guarantees subscriptions can negotiate.
// Which fields serve a guarantee is declared in the schema, not here.
type DeliveryGuaranteesConfiguration struct {
	CursorResume CursorResumeConfiguration `yaml:"cursor_resume,omitempty"`
}

type CursorResumeConfiguration struct {
	// IdentityClaim is the claim of an authenticated request that cursors are bound to.
	IdentityClaim string `yaml:"identity_claim,omitempty" envDefault:"sub"`
	// Keys is the keyring cursors are signed with. The router signs with the key with the highest id.
	Keys []CursorKeyConfiguration `yaml:"keys,omitempty"`
	// MaxResumeWindow is how long after it was issued a cursor may still be resumed.
	MaxResumeWindow time.Duration `yaml:"max_resume_window,omitempty" envDefault:"3h"`
}

type CursorKeyConfiguration struct {
	ID     uint8  `yaml:"id"`
	Secret string `yaml:"secret"`
	// ExpiresAt stops the key from signing new cursors. It keeps verifying cursors for as long as it is configured.
	ExpiresAt time.Time `yaml:"expires_at,omitempty"`
}

type StreamsHandlerConfiguration struct {
	OnReceiveEvents      OnReceiveEventsConfiguration      `yaml:"on_receive_events"`
	BeforeEventsDispatch BeforeEventsDispatchConfiguration `yaml:"before_events_dispatch"`
}

type OnReceiveEventsConfiguration struct {
	MaxConcurrentHandlers int           `yaml:"max_concurrent_handlers" envDefault:"100"`
	HandlerTimeout        time.Duration `yaml:"handler_timeout" envDefault:"5s"`
}

type BeforeEventsDispatchConfiguration struct {
	HandlerTimeout time.Duration `yaml:"handler_timeout" envDefault:"5s"`
}

type Cluster struct {
	Name string `yaml:"name,omitempty" env:"CLUSTER_NAME"`
}

type AbsintheProtocolConfiguration struct {
	// Enabled true if the Router should accept Requests over WebSockets using the Absinthe Protocol (Phoenix) Handler
	Enabled bool `yaml:"enabled" envDefault:"true" env:"WEBSOCKETS_ABSINTHE_ENABLED"`
	// HandlerPath is the path where the Absinthe Protocol Handler is mounted
	// On this specific path, the Router will accept WebSocket Requests using the Absinthe Protocol
	// even if the Sub-protocol is not set to "absinthe"
	// Legacy clients might not set the Sub-protocol Header, so this is a fallback
	HandlerPath string `yaml:"handler_path" envDefault:"/absinthe/socket" env:"WEBSOCKETS_ABSINTHE_HANDLER_PATH"`
}

type ComplianceConfig struct {
	AnonymizeIP AnonymizeIpConfiguration `yaml:"anonymize_ip,omitempty"`
}

type ExportTokenConfiguration struct {
	// Enabled true if the Router should export the token to the client request header
	Enabled bool `yaml:"enabled" envDefault:"true"`
	// HeaderKey is the name of the header where the token should be exported to
	HeaderKey string `yaml:"header_key,omitempty" envDefault:"Authorization"`
}

type WebSocketAuthenticationConfiguration struct {
	// Tells if the Router should look for the JWT Token in the initial payload of the WebSocket Connection
	FromInitialPayload InitialPayloadAuthenticationConfiguration `yaml:"from_initial_payload,omitempty"`
}

type InitialPayloadAuthenticationConfiguration struct {
	// When true the Router should look for the token in the initial payload of the WebSocket Connection
	Enabled bool `yaml:"enabled,omitempty" envDefault:"false"`
	// The key in the initial payload where the token is stored
	Key string `yaml:"key,omitempty" envDefault:"Authorization"`
	// ExportToken represents the configuration for exporting the token to the client request header.
	ExportToken ExportTokenConfiguration `yaml:"export_token"`
}

type WebSocketConfiguration struct {
	// Enabled true if the Router should accept Requests over WebSockets
	Enabled bool `yaml:"enabled" envDefault:"true" env:"WEBSOCKETS_ENABLED"`
	// AbsintheProtocol configuration for the Absinthe Protocol
	AbsintheProtocol AbsintheProtocolConfiguration `yaml:"absinthe_protocol,omitempty"`
	// DefaultSubprotocol is used when the client does not send a Sec-WebSocket-Protocol header. Empty rejects the connection.
	DefaultSubprotocol string `yaml:"default_subprotocol,omitempty"`
	// ForwardUpgradeHeaders true if the Router should forward Upgrade Request Headers in the Extensions payload when starting a Subscription on a Subgraph
	ForwardUpgradeHeaders ForwardUpgradeHeadersConfiguration `yaml:"forward_upgrade_headers"`
	// ForwardUpgradeQueryParamsInExtensions true if the Router should forward Upgrade Request Query Parameters in the Extensions payload when starting a Subscription on a Subgraph
	ForwardUpgradeQueryParams ForwardUpgradeQueryParamsConfiguration `yaml:"forward_upgrade_query_params"`
	// ForwardInitialPayload true if the Router should forward the initial payload of a Subscription Request to the Subgraph
	ForwardInitialPayload bool `yaml:"forward_initial_payload" envDefault:"true" env:"WEBSOCKETS_FORWARD_INITIAL_PAYLOAD"`
	// Authentication configuration for the WebSocket Connection
	Authentication WebSocketAuthenticationConfiguration `yaml:"authentication,omitempty"`
	// SetClientInfoFromInitialPayload configuration for the WebSocket Connection
	ClientInfoFromInitialPayload WebSocketClientInfoFromInitialPayloadConfiguration `yaml:"client_info_from_initial_payload"`
}

type WebSocketClientInfoFromInitialPayloadConfiguration struct {
	// Enabled true if the Router should set the client info from the initial payload of a Subscription Request to the Subgraph
	Enabled bool `yaml:"enabled" envDefault:"true" env:"WEBSOCKETS_CLIENT_INFO_FROM_INITIAL_PAYLOAD_ENABLED"`
	// NameField is the name of the field in the initial payload that will have the client name
	NameField string `yaml:"name_field" envDefault:"graphql-client-name" env:"WEBSOCKETS_CLIENT_INFO_FROM_INITIAL_PAYLOAD_NAME_FIELD"`
	// VersionField is the name of the field in the initial payload that will have the client version
	VersionField string `yaml:"version_field" envDefault:"graphql-client-version" env:"WEBSOCKETS_CLIENT_INFO_FROM_INITIAL_PAYLOAD_VERSION_FIELD"`
	// ForwardToRequestHeaders configuration for the WebSocket Connection
	ForwardToRequestHeaders ForwardToRequestHeadersConfiguration `yaml:"forward_to_request_headers"`
}

type ForwardToRequestHeadersConfiguration struct {
	// Enabled true if the Router should forward the client info to the request headers
	Enabled bool `yaml:"enabled" envDefault:"true" env:"WEBSOCKETS_CLIENT_INFO_FROM_INITIAL_PAYLOAD_FORWARD_TO_REQUEST_HEADERS_ENABLED"`
	// NameTargetHeader is the name of the header where the client name should be forwarded to
	NameTargetHeader string `yaml:"name_target_header" envDefault:"graphql-client-name" env:"WEBSOCKETS_CLIENT_INFO_FROM_INITIAL_PAYLOAD_NAME_TARGET_HEADER"`
	// VersionTargetHeader is the name of the header where the client version should be forwarded to
	VersionTargetHeader string `yaml:"version_target_header" envDefault:"graphql-client-version" env:"WEBSOCKETS_CLIENT_INFO_FROM_INITIAL_PAYLOAD_VERSION_TARGET_HEADER"`
}

type ForwardUpgradeHeadersConfiguration struct {
	Enabled   bool     `yaml:"enabled" envDefault:"true" env:"FORWARD_UPGRADE_HEADERS_ENABLED"`
	AllowList []string `yaml:"allow_list" envDefault:"Authorization" env:"FORWARD_UPGRADE_HEADERS_ALLOW_LIST"`
}

type ForwardUpgradeQueryParamsConfiguration struct {
	Enabled   bool     `yaml:"enabled" envDefault:"true" env:"FORWARD_UPGRADE_QUERY_PARAMS_ENABLED"`
	AllowList []string `yaml:"allow_list" envDefault:"Authorization" env:"FORWARD_UPGRADE_QUERY_PARAMS_ALLOW_LIST"`
}

type AnonymizeIpConfiguration struct {
	Enabled bool   `yaml:"enabled" envDefault:"true" env:"SECURITY_ANONYMIZE_IP_ENABLED"`
	Method  string `yaml:"method" envDefault:"redact" env:"SECURITY_ANONYMIZE_IP_METHOD"`
}

type TLSConfiguration struct {
	Server     TLSServerConfiguration     `yaml:"server"`
	Client     HTTPClientTLSConfiguration `yaml:"client"`
	ClientGRPC GRPCClientTLSConfiguration `yaml:"client_grpc"`

	// Watch reloads router server and HTTP/gRPC subgraph client certificate and key files.
	// CA bundles and NATS TLS files are not watched.
	// Open connections keep the material they were established with.
	Watch         bool          `yaml:"watch,omitempty" envDefault:"false" env:"TLS_WATCH"`
	WatchInterval time.Duration `yaml:"watch_interval,omitempty" envDefault:"1s" env:"TLS_WATCH_INTERVAL"`
}

type TLSServerConfiguration struct {
	Enabled  bool   `yaml:"enabled" envDefault:"false" env:"TLS_SERVER_ENABLED"`
	CertFile string `yaml:"cert_file,omitempty" env:"TLS_SERVER_CERT_FILE"`
	KeyFile  string `yaml:"key_file,omitempty" env:"TLS_SERVER_KEY_FILE"`

	// ClientAuth configures the router to accept or require mTLS from clients.
	ClientAuth TLSClientAuthConfiguration `yaml:"client_auth,omitempty"`
}

type TLSClientAuthConfiguration struct {
	CertFile string `yaml:"cert_file,omitempty" env:"TLS_CLIENT_AUTH_CERT_FILE"`
	Required bool   `yaml:"required" envDefault:"false" env:"TLS_CLIENT_AUTH_REQUIRED"`
}

type HTTPClientTLSConfiguration struct {
	// All applies to all subgraph connections.
	All HTTPTLSClientCertConfiguration `yaml:"all" envPrefix:"TLS_CLIENT_ALL_"`
	// Subgraphs overrides per-subgraph TLS config. Key is the subgraph name.
	Subgraphs map[string]HTTPTLSClientCertConfiguration `yaml:"subgraphs,omitempty"`
}

func (c *HTTPClientTLSConfiguration) GetAll() HTTPTLSClientCertConfiguration {
	return c.All
}

func (c *HTTPClientTLSConfiguration) GetSubgraphs() map[string]HTTPTLSClientCertConfiguration {
	return c.Subgraphs
}

// Enabled returns true if anything in c has been configured.
func (c *HTTPClientTLSConfiguration) Enabled() bool {
	allConfigured := c.All.InsecureSkipCaVerification ||
		c.All.CaFile != "" ||
		c.All.KeyFile != "" ||
		c.All.CertFile != ""

	return allConfigured || len(c.Subgraphs) > 0
}

type GRPCClientTLSConfiguration struct {
	// All applies to all gRPC subgraph connections.
	All GRPCTLSClientCertConfiguration `yaml:"all" envPrefix:"TLS_CLIENT_GRPC_ALL_"`
	// Subgraphs overrides per-subgraph gRPC TLS config. Key is the subgraph name.
	Subgraphs map[string]GRPCTLSClientCertConfiguration `yaml:"subgraphs,omitempty"`
}

func (c *GRPCClientTLSConfiguration) GetAll() GRPCTLSClientCertConfiguration {
	return c.All
}

func (c *GRPCClientTLSConfiguration) GetSubgraphs() map[string]GRPCTLSClientCertConfiguration {
	return c.Subgraphs
}

// Enabled returns true if any subgraph or the default settings have TLS enabled.
func (c *GRPCClientTLSConfiguration) Enabled() bool {
	for _, v := range c.Subgraphs {
		if v.Enabled {
			return true
		}
	}

	return c.All.Enabled
}

type HTTPTLSClientCertConfiguration struct {
	TLSClientCertConfiguration `yaml:",inline"`
}

type GRPCTLSClientCertConfiguration struct {
	TLSClientCertConfiguration `yaml:",inline"`
	Enabled                    bool `yaml:"enabled" env:"ENABLED"`
}

type TLSClientCertConfiguration struct {
	CertFile                   string `yaml:"cert_file,omitempty" env:"CERT_FILE"`
	KeyFile                    string `yaml:"key_file,omitempty" env:"KEY_FILE"`
	CaFile                     string `yaml:"ca_file,omitempty" env:"CA_FILE"`
	InsecureSkipCaVerification bool   `yaml:"insecure_skip_ca_verification" envDefault:"false" env:"INSECURE_SKIP_CA_VERIFICATION"`
}

type GraphQLOverHTTPStatusCodes string

const (
	// GraphQLOverHTTPStatusCodesLegacy returns 200 for most request errors
	GraphQLOverHTTPStatusCodesLegacy GraphQLOverHTTPStatusCodes = "legacy"
	// GraphQLOverHTTPStatusCodesSeptember2026 returns the 4xx status codes of the GraphQL over HTTP spec, September 2026 edition, for request errors
	GraphQLOverHTTPStatusCodesSeptember2026 GraphQLOverHTTPStatusCodes = "September2026"
)

// IsValid returns true if the status codes are valid
func (c GraphQLOverHTTPStatusCodes) IsValid() bool {
	switch c {
	case GraphQLOverHTTPStatusCodesLegacy, GraphQLOverHTTPStatusCodesSeptember2026:
		return true
	}

	return false
}

type GraphQLOverHTTPConfiguration struct {
	StatusCodes GraphQLOverHTTPStatusCodes `yaml:"status_codes" envDefault:"legacy" env:"STATUS_CODES"`
}

type SubgraphErrorPropagationMode string

const (
	SubgraphErrorPropagationModeWrapped     SubgraphErrorPropagationMode = "wrapped"
	SubgraphErrorPropagationModePassthrough SubgraphErrorPropagationMode = "pass-through"
)

type SubgraphErrorPropagationConfiguration struct {
	Enabled                 bool                         `yaml:"enabled" envDefault:"true" env:"ENABLED"`
	PropagateStatusCodes    bool                         `yaml:"propagate_status_codes" envDefault:"false" env:"STATUS_CODES"`
	Mode                    SubgraphErrorPropagationMode `yaml:"mode" envDefault:"wrapped" env:"MODE"`
	RewritePaths            bool                         `yaml:"rewrite_paths" envDefault:"true" env:"REWRITE_PATHS"`
	OmitLocations           bool                         `yaml:"omit_locations" envDefault:"true" env:"OMIT_LOCATIONS"`
	OmitExtensions          bool                         `yaml:"omit_extensions" envDefault:"false" env:"OMIT_EXTENSIONS"`
	AttachServiceName       bool                         `yaml:"attach_service_name" envDefault:"true" env:"ATTACH_SERVICE_NAME"`
	DefaultExtensionCode    string                       `yaml:"default_extension_code" envDefault:"DOWNSTREAM_SERVICE_ERROR" env:"DEFAULT_EXTENSION_CODE"`
	AllowAllExtensionFields bool                         `yaml:"allow_all_extension_fields" envDefault:"false" env:"ALLOW_ALL_EXTENSION_FIELDS"`
	AllowedExtensionFields  []string                     `yaml:"allowed_extension_fields" envDefault:"code" env:"ALLOWED_EXTENSION_FIELDS"`
	AllowedFields           []string                     `yaml:"allowed_fields" env:"ALLOWED_FIELDS"`
}

type SubgraphExtensionPropagationAlgorithm string

const (
	// SubgraphExtensionPropagationAlgorithmFirstWrite propagates the first extension root field from a subgraph to the client
	SubgraphExtensionPropagationAlgorithmFirstWrite SubgraphExtensionPropagationAlgorithm = "first_write"
	// SubgraphExtensionPropagationAlgorithmLastWrite propagates the last extension root field from a subgraph to the client
	SubgraphExtensionPropagationAlgorithmLastWrite SubgraphExtensionPropagationAlgorithm = "last_write"
)

type SubgraphExtensionPropagationConfiguration struct {
	Enabled                bool                                  `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	AllowedExtensionFields []string                              `yaml:"allowed_extension_fields" env:"ALLOWED_EXTENSION_FIELDS"`
	Algorithm              SubgraphExtensionPropagationAlgorithm `yaml:"algorithm,omitempty" envDefault:"first_write" env:"ALGORITHM"`
}

// ResponseCacheConfiguration configures caching of subgraph responses.
type ResponseCacheConfiguration struct {
	Enabled bool `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	// KeyPrefix namespaces keys against everything else sharing the store, so it
	// is a redis concern only. The in memory provider shares its keyspace with
	// nothing and ignores this.
	KeyPrefix    string                          `yaml:"key_prefix" envDefault:"cosmo_response_cache:" env:"KEY_PREFIX"`
	Storage      ResponseCacheStorageConfig      `yaml:"storage,omitempty" envPrefix:"STORAGE_"`
	Invalidation ResponseCacheInvalidationConfig `yaml:"invalidation,omitempty" envPrefix:"INVALIDATION_"`
	TagHeader    ResponseCacheTagHeaderConfig    `yaml:"cache_tag_header,omitempty" envPrefix:"CACHE_TAG_HEADER_"`
	// All is what every subgraph gets unless Subgraphs names it.
	All ResponseCacheSubgraphConfiguration `yaml:"all" envPrefix:"ALL_"`
	// Subgraphs replaces All whole for the named subgraph; nothing is inherited.
	// An entry is explicit: only yaml reaches it, so the env defaults All gets
	// do not apply, and an omitted enabled is false. Keys are subgraph names.
	Subgraphs map[string]ResponseCacheSubgraphConfiguration `yaml:"subgraphs,omitempty"`
}

// ResponseCacheSubgraphConfiguration is what the cache does for a subgraph.
type ResponseCacheSubgraphConfiguration struct {
	Enabled     bool           `yaml:"enabled" envDefault:"true" env:"ENABLED"`
	FallbackTTL *time.Duration `yaml:"fallback_ttl,omitempty" envDefault:"30s" env:"FALLBACK_TTL"`
	PrivateID   string         `yaml:"private_id,omitempty" env:"PRIVATE_ID"`
}

type ResponseCacheTagHeaderConfig struct {
	Enabled   bool   `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	Name      string `yaml:"name,omitempty" envDefault:"Cache-Tag" env:"NAME"`
	Delimiter string `yaml:"delimiter,omitempty" envDefault:"," env:"DELIMITER"`
	// Tiers are the tags the header carries, named like the invalidation
	// indexes but independent of them.
	Tiers []string `yaml:"tiers,omitempty" envDefault:"subgraph,type,cache_tag" env:"TIERS"`
	// MaxBytes caps the header value; tags are packed coarsest first and the
	// finest that do not fit are left out, or OnOverflow says otherwise.
	MaxBytes   int                            `yaml:"max_bytes,omitempty" envDefault:"16384" env:"MAX_BYTES"`
	OnOverflow ResponseCacheTagHeaderOverflow `yaml:"on_overflow,omitempty" envDefault:"truncate" env:"ON_OVERFLOW"`
}

// Tier names of ResponseCacheTagHeaderConfig.Tiers.
const (
	ResponseCacheTagTierSubgraph = "subgraph"
	ResponseCacheTagTierType     = "type"
	ResponseCacheTagTierCacheTag = "cache_tag"
)

// ResponseCacheTagHeaderOverflow is what happens when tags do not fit max_bytes.
type ResponseCacheTagHeaderOverflow string

const (
	// ResponseCacheTagHeaderOverflowTruncate sends the tags that fit.
	ResponseCacheTagHeaderOverflowTruncate ResponseCacheTagHeaderOverflow = "truncate"
	// ResponseCacheTagHeaderOverflowPrivate sends no tags and Cache-Control:
	// private, so no shared cache holds a response it cannot purge.
	ResponseCacheTagHeaderOverflowPrivate ResponseCacheTagHeaderOverflow = "private"
)

// ResponseCacheInvalidationConfig selects which secondary indexes are built
// over cached entries. Each is independent; all off caches entries untagged.
type ResponseCacheInvalidationConfig struct {
	// CacheTag indexes under the tags a subgraph declared in its
	// apolloEntityCacheTags response extension.
	CacheTag bool `yaml:"cache_tag" envDefault:"true" env:"CACHE_TAG"`
	// Subgraph indexes under the subgraph that answered.
	Subgraph bool `yaml:"subgraph" envDefault:"true" env:"SUBGRAPH"`
	// Type indexes entities under their __typename.
	Type bool `yaml:"type" envDefault:"true" env:"TYPE"`
	// Endpoint serves invalidation requests against the indexes above.
	Endpoint ResponseCacheInvalidationEndpointConfig `yaml:"endpoint,omitempty" envPrefix:"ENDPOINT_"`
}

type ResponseCacheInvalidationEndpointConfig struct {
	Enabled    bool   `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	ListenAddr string `yaml:"listen_addr,omitempty" envDefault:"localhost:5027" env:"LISTEN_ADDR"`
	Path       string `yaml:"path,omitempty" envDefault:"/invalidation" env:"PATH"`
	SharedKey  string `yaml:"shared_key,omitempty" env:"SHARED_KEY"`
}

// ResponseCacheStorageProvider names the backend a response cache is built on.
type ResponseCacheStorageProvider string

const (
	// ResponseCacheStorageProviderRedis stores entries in the redis instance named
	// by ProviderID, so every router replica shares one cache and entries
	// outlive the process. This is the default, because it is the only one of the
	// two that a reader of the configuration would not want to be surprised by.
	ResponseCacheStorageProviderRedis ResponseCacheStorageProvider = "redis"
	// ResponseCacheStorageProviderMemory stores entries in the router process. Each
	// replica then has a cache of its own and nothing survives a restart, so it
	// has to be asked for by name rather than fallen back into.
	ResponseCacheStorageProviderMemory ResponseCacheStorageProvider = "memory"
)

type ResponseCacheStorageConfig struct {
	// Provider selects the backend. An empty value is read as
	// ResponseCacheStorageProviderRedis, both because that is what this field
	// defaults to and because it is what a configuration assembled in go, which
	// never passes through the yaml defaults, still means.
	Provider ResponseCacheStorageProvider `yaml:"provider,omitempty" envDefault:"redis" env:"PROVIDER"`
	// ProviderID names a redis storage provider declared under
	// storage_providers.redis and only means anything with
	// ResponseCacheStorageProviderRedis.
	ProviderID string `yaml:"provider_id,omitempty" env:"PROVIDER_ID"`
	// MaxEntries caps how many entries the in memory provider holds and is
	// ignored by redis, which is capped where it lives rather than from here.
	// Entries are counted, not measured, so what this costs depends on how big
	// the cached subgraph responses are.
	MaxEntries int64 `yaml:"max_entries,omitempty" envDefault:"10000" env:"MAX_ENTRIES"`
}

type StorageProviders struct {
	S3         []S3StorageProvider         `yaml:"s3,omitempty" envPrefix:"S3_"`
	CDN        []CDNStorageProvider        `yaml:"cdn,omitempty" envPrefix:"CDN_"`
	Redis      []RedisStorageProvider      `yaml:"redis,omitempty" envPrefix:"REDIS_"`
	FileSystem []FileSystemStorageProvider `yaml:"file_system,omitempty" envPrefix:"FS_"`
}

type PersistedOperationsStorageConfig struct {
	ProviderID   string `yaml:"provider_id,omitempty" env:"PERSISTED_OPERATIONS_STORAGE_PROVIDER_ID"`
	ObjectPrefix string `yaml:"object_prefix,omitempty" env:"PERSISTED_OPERATIONS_STORAGE_OBJECT_PREFIX"`
}

type AutomaticPersistedQueriesStorageConfig struct {
	ProviderID   string `yaml:"provider_id,omitempty" env:"APQ_STORAGE_PROVIDER_ID"`
	ObjectPrefix string `yaml:"object_prefix,omitempty" env:"APQ_STORAGE_OBJECT_PREFIX"`
}

type S3StorageProvider struct {
	ID        string `yaml:"id,omitempty" env:"ID"`
	Endpoint  string `yaml:"endpoint,omitempty" env:"ENDPOINT"`
	AccessKey string `yaml:"access_key,omitempty" env:"ACCESS_KEY"`
	SecretKey string `yaml:"secret_key,omitempty" env:"SECRET_KEY"`
	Bucket    string `yaml:"bucket,omitempty" env:"BUCKET"`
	Region    string `yaml:"region,omitempty" env:"REGION"`
	Secure    bool   `yaml:"secure,omitempty" env:"SECURE"`
}

type CDNStorageProvider struct {
	ID  string `yaml:"id,omitempty" env:"ID"`
	URL string `yaml:"url,omitempty" env:"URL" envDefault:"https://cosmo-cdn.wundergraph.com"`
}

type FileSystemStorageProvider struct {
	ID   string `yaml:"id,omitempty" env:"ID"`
	Path string `yaml:"path,omitempty" env:"PATH"`
}

type RedisStorageProvider struct {
	ID             string   `yaml:"id,omitempty" env:"ID"`
	URLs           []string `yaml:"urls,omitempty" env:"URLS"`
	ClusterEnabled bool     `yaml:"cluster_enabled,omitempty" env:"CLUSTER_ENABLED" envDefault:"false"`
}

type PersistedOperationsCDNProvider struct {
	URL string `yaml:"url,omitempty" envDefault:"https://cosmo-cdn.wundergraph.com"`
}

type ExecutionConfigStorage struct {
	ProviderID string `yaml:"provider_id,omitempty" env:"PROVIDER_ID"`
	ObjectPath string `yaml:"object_path,omitempty" env:"OBJECT_PATH"`
}

type FallbackExecutionConfigStorage struct {
	Enabled    bool   `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	ProviderID string `yaml:"provider_id,omitempty" env:"PROVIDER_ID"`
	ObjectPath string `yaml:"object_path,omitempty" env:"OBJECT_PATH"`
}

type ExecutionConfigFile struct {
	Path          string        `yaml:"path,omitempty" env:"EXECUTION_CONFIG_FILE_PATH"`
	Watch         bool          `yaml:"watch,omitempty" envDefault:"false" env:"EXECUTION_CONFIG_FILE_WATCH"`
	WatchInterval time.Duration `yaml:"watch_interval,omitempty" envDefault:"1s" env:"EXECUTION_CONFIG_FILE_WATCH_INTERVAL"`
}

// SplitConfigPollerRules governs the behavior of the split-config polling strategy used to
// assemble the final router execution config. The split poller fetches the base graph and each
// feature flag config as separate files from the CDN. These rules apply when individual files
// are missing or should be excluded entirely.
type SplitConfigPollerRules struct {
	// SkipMissingFeatureFlags keeps polling alive when a feature flag listed in the mapper cannot
	// be fetched. When false (default), a single missing feature flag aborts the poll cycle.
	SkipMissingFeatureFlags bool `yaml:"skip_missing_feature_flags" envDefault:"false" env:"SKIP_MISSING_FEATURE_FLAGS"`
	// IgnoredFeatureFlags is the list of feature flag names to skip entirely during polling.
	// Listed flags are not fetched even when present in the mapper.
	IgnoredFeatureFlags []string `yaml:"ignored_feature_flags,omitempty" env:"IGNORED_FEATURE_FLAGS"`
	// FetchRetry controls how a file is fetched again when the CDN response body is truncated.
	FetchRetry SplitConfigFetchRetry `yaml:"fetch_retry,omitempty" envPrefix:"FETCH_RETRY_"`
}

type SplitConfigFetchRetry struct {
	// MaxAttempts is the total number of fetches for a single file, including the first one.
	MaxAttempts int `yaml:"max_attempts" envDefault:"3" env:"MAX_ATTEMPTS"`
	// Interval is the base step of the exponential backoff with jitter between attempts.
	Interval time.Duration `yaml:"interval" envDefault:"100ms" env:"INTERVAL"`
	// MaxDuration caps the wait between two attempts.
	MaxDuration time.Duration `yaml:"max_duration" envDefault:"2s" env:"MAX_DURATION"`
}

type ExecutionConfig struct {
	File            ExecutionConfigFile            `yaml:"file,omitempty"`
	Storage         ExecutionConfigStorage         `yaml:"storage,omitempty" envPrefix:"EXECUTION_CONFIG_STORAGE_"`
	FallbackStorage FallbackExecutionConfigStorage `yaml:"fallback_storage,omitempty" envPrefix:"EXECUTION_CONFIG_FALLBACK_STORAGE_"`
	Manifest        ExecutionConfigManifest        `yaml:"manifest,omitempty" envPrefix:"EXECUTION_CONFIG_MANIFEST_"`
}

type ExecutionConfigManifest struct {
	Path                    string        `yaml:"path,omitempty" env:"PATH"`
	SkipMissingFeatureFlags bool          `yaml:"skip_missing_feature_flags" envDefault:"false" env:"SKIP_MISSING_FEATURE_FLAGS"`
	IgnoredFeatureFlags     []string      `yaml:"ignored_feature_flags,omitempty" env:"IGNORED_FEATURE_FLAGS"`
	Watch                   bool          `yaml:"watch,omitempty" envDefault:"false" env:"WATCH"`
	WatchInterval           time.Duration `yaml:"watch_interval,omitempty" envDefault:"1s" env:"WATCH_INTERVAL"`
}

type PersistedOperationsCacheConfig struct {
	Size BytesString `yaml:"size,omitempty" env:"PERSISTED_OPERATIONS_CACHE_SIZE" envDefault:"100MB"`
}

type AutomaticPersistedQueriesCacheConfig struct {
	Size BytesString `yaml:"size,omitempty" env:"APQ_CACHE_SIZE" envDefault:"100MB"`
	TTL  int         `yaml:"ttl" env:"APQ_CACHE_TTL" envDefault:"-1"`
}

type PQLManifestWarmupConfig struct {
	Enabled        bool          `yaml:"enabled" envDefault:"true" env:"ENABLED"`
	Workers        int           `yaml:"workers" envDefault:"4" env:"WORKERS"`
	ItemsPerSecond int           `yaml:"items_per_second" envDefault:"50" env:"ITEMS_PER_SECOND"`
	Timeout        time.Duration `yaml:"timeout" envDefault:"30s" env:"TIMEOUT"`
}

type PQLManifestConfig struct {
	Enabled      bool                    `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	FileName     string                  `yaml:"file_name" envDefault:"manifest.json" env:"FILE_NAME"`
	PollInterval time.Duration           `yaml:"poll_interval" envDefault:"10s" env:"POLL_INTERVAL"`
	PollJitter   time.Duration           `yaml:"poll_jitter" envDefault:"5s" env:"POLL_JITTER"`
	Warmup       PQLManifestWarmupConfig `yaml:"warmup" envPrefix:"WARMUP_"`
}

type PersistedOperationsConfig struct {
	Disabled   bool                             `yaml:"disabled" env:"DISABLED" envDefault:"false"`
	LogUnknown bool                             `yaml:"log_unknown" env:"LOG_UNKNOWN" envDefault:"false"`
	Safelist   SafelistConfiguration            `yaml:"safelist" envPrefix:"SAFELIST_"`
	Cache      PersistedOperationsCacheConfig   `yaml:"cache"`
	Storage    PersistedOperationsStorageConfig `yaml:"storage"`
	Manifest   PQLManifestConfig                `yaml:"manifest" envPrefix:"MANIFEST_"`
}

// BackwardsCompatibilityConfiguration restores behavior of older router versions.
// Each option gives up a guarantee of the current behavior, so enable one only
// while migrating away from what it supports.
type BackwardsCompatibilityConfiguration struct {
	PersistedOperations PersistedOperationsBackwardsCompatibility `yaml:"persisted_operations" envPrefix:"PERSISTED_OPERATIONS_"`
	VariablesValidation VariablesValidationBackwardsCompatibility `yaml:"variables_validation" envPrefix:"VARIABLES_VALIDATION_"`
}

type PersistedOperationsBackwardsCompatibility struct {
	// AllowMismatchedSHA256IDs serves published operations whose ID looks like a
	// SHA256 hash but isn't the SHA256 of their body, as routers before 0.355.0 did.
	AllowMismatchedSHA256IDs bool `yaml:"allow_mismatched_sha256_ids" env:"ALLOW_MISMATCHED_SHA256_IDS" envDefault:"false"`
}

type VariablesValidationBackwardsCompatibility struct {
	// AllowInt64Values accepts Int variable values in the signed 64-bit range instead of
	// the signed 32-bit range required by the GraphQL spec, as routers before 0.365.0 did.
	// Non-integer values are still rejected.
	AllowInt64Values bool `yaml:"allow_int64_values" env:"ALLOW_INT64_VALUES" envDefault:"false"`
}

type SafelistConfiguration struct {
	Enabled bool `yaml:"enabled" envDefault:"false" env:"ENABLED"`
}

type AutomaticPersistedQueriesConfig struct {
	Enabled bool                                   `yaml:"enabled" env:"APQ_ENABLED" envDefault:"false"`
	Cache   AutomaticPersistedQueriesCacheConfig   `yaml:"cache"`
	Storage AutomaticPersistedQueriesStorageConfig `yaml:"storage"`
}

type AccessLogsConfig struct {
	Enabled       bool                      `yaml:"enabled" env:"ACCESS_LOGS_ENABLED" envDefault:"true"`
	Level         string                    `yaml:"level" env:"ACCESS_LOGS_LEVEL" envDefault:"info"`
	AddStacktrace bool                      `yaml:"add_stacktrace" env:"ACCESS_LOGS_ADD_STACKTRACE" envDefault:"false"`
	Buffer        AccessLogsBufferConfig    `yaml:"buffer,omitempty" env:"ACCESS_LOGS_BUFFER"`
	Output        AccessLogsOutputConfig    `yaml:"output,omitempty" env:"ACCESS_LOGS_OUTPUT"`
	Router        AccessLogsRouterConfig    `yaml:"router,omitempty" env:"ACCESS_LOGS_ROUTER"`
	Subgraphs     AccessLogsSubgraphsConfig `yaml:"subgraphs,omitempty" env:"ACCESS_LOGS_SUBGRAPH"`
}

type BatchingConfig struct {
	Enabled            bool `yaml:"enabled" env:"BATCHING_ENABLED" envDefault:"false"`
	MaxConcurrency     int  `yaml:"max_concurrency" env:"BATCHING_MAX_CONCURRENCY" envDefault:"10"`
	MaxEntriesPerBatch int  `yaml:"max_entries_per_batch" env:"BATCHING_MAX_ENTRIES" envDefault:"100"`
	OmitExtensions     bool `yaml:"omit_extensions" env:"BATCHING_OMIT_EXTENSIONS" envDefault:"false"`
}

type AccessLogsBufferConfig struct {
	Enabled bool `yaml:"enabled" env:"ACCESS_LOGS_BUFFER_ENABLED" envDefault:"false"`
	// Size is the maximum number of log entries to buffer before flushing
	Size BytesString `yaml:"size" envDefault:"256KB" env:"ACCESS_LOGS_BUFFER_SIZE"`
	// FlushInterval is the maximum time to wait before flushing the buffer
	FlushInterval time.Duration `yaml:"flush_interval" envDefault:"10s" env:"ACCESS_LOGS_FLUSH_INTERVAL"`
}

type AccessLogsOutputConfig struct {
	Stdout AccessLogsStdOutOutputConfig `yaml:"stdout" env:"ACCESS_LOGS_OUTPUT_STDOUT"`
	File   AccessLogsFileOutputConfig   `yaml:"file,omitempty" env:"ACCESS_LOGS_FILE_OUTPUT"`
}

type AccessLogsStdOutOutputConfig struct {
	Enabled bool `yaml:"enabled" envDefault:"true" env:"ACCESS_LOGS_OUTPUT_STDOUT_ENABLED"`
}

type AccessLogsFileOutputConfig struct {
	Enabled bool     `yaml:"enabled" env:"ACCESS_LOGS_OUTPUT_FILE_ENABLED" envDefault:"false"`
	Path    string   `yaml:"path" env:"ACCESS_LOGS_FILE_OUTPUT_PATH" envDefault:"access.log"`
	Mode    FileMode `yaml:"mode" env:"ACCESS_LOGS_FILE_OUTPUT_MODE" envDefault:"0640"`
}

type AccessLogsRouterConfig struct {
	Filter                string            `yaml:"filter,omitempty" env:"ACCESS_LOGS_ROUTER_FILTER"`
	Fields                []CustomAttribute `yaml:"fields,omitempty" env:"ACCESS_LOGS_ROUTER_FIELDS"`
	IgnoreQueryParamsList []string          `yaml:"ignore_query_params_list,omitempty" env:"ACCESS_LOGS_ROUTER_IGNORE_QUERY_PARAMS_LIST" envDefault:"variables"`
}

type AccessLogsSubgraphsConfig struct {
	Filter  string            `yaml:"filter,omitempty" env:"ACCESS_LOGS_SUBGRAPH_FILTER"`
	Enabled bool              `yaml:"enabled" env:"ACCESS_LOGS_SUBGRAPH_ENABLED" envDefault:"false"`
	Fields  []CustomAttribute `yaml:"fields,omitempty" env:"ACCESS_LOGS_SUBGRAPH_FIELDS"`
}

type ApolloCompatibilityFlags struct {
	EnableAll                          bool                    `yaml:"enable_all" envDefault:"false" env:"APOLLO_COMPATIBILITY_ENABLE_ALL"`
	ValueCompletion                    ApolloCompatibilityFlag `yaml:"value_completion" envPrefix:"APOLLO_COMPATIBILITY_VALUE_COMPLETION_"`
	TruncateFloats                     ApolloCompatibilityFlag `yaml:"truncate_floats" envPrefix:"APOLLO_COMPATIBILITY_TRUNCATE_FLOATS_"`
	SuppressFetchErrors                ApolloCompatibilityFlag `yaml:"suppress_fetch_errors" envPrefix:"APOLLO_COMPATIBILITY_SUPPRESS_FETCH_ERRORS_"`
	ReplaceUndefinedOpFieldErrors      ApolloCompatibilityFlag `yaml:"replace_undefined_op_field_errors" envPrefix:"APOLLO_COMPATIBILITY_REPLACE_UNDEFINED_OP_FIELD_ERRORS_"`
	ReplaceInvalidVarErrors            ApolloCompatibilityFlag `yaml:"replace_invalid_var_errors" envPrefix:"APOLLO_COMPATIBILITY_REPLACE_INVALID_VAR_ERRORS_"`
	ReplaceValidationErrorStatus       ApolloCompatibilityFlag `yaml:"replace_validation_error_status" envPrefix:"APOLLO_COMPATIBILITY_REPLACE_VALIDATION_ERROR_STATUS_"`
	SubscriptionMultipartPrintBoundary ApolloCompatibilityFlag `yaml:"subscription_multipart_print_boundary" envPrefix:"APOLLO_COMPATIBILITY_SUBSCRIPTION_MULTIPART_PRINT_BOUNDARY_"`
	UseGraphQLValidationFailedStatus   ApolloCompatibilityFlag `yaml:"use_graphql_validation_failed_status" envPrefix:"APOLLO_COMPATIBILITY_USE_GRAPHQL_VALIDATION_FAILED_STATUS_"`
}

type ApolloRouterCompatibilityFlags struct {
	ReplaceInvalidVarErrors ApolloCompatibilityFlag `yaml:"replace_invalid_var_errors" envPrefix:"APOLLO_ROUTER_COMPATIBILITY_REPLACE_INVALID_VAR_ERRORS_"`
	SubrequestHTTPError     ApolloCompatibilityFlag `yaml:"subrequest_http_error" envPrefix:"APOLLO_ROUTER_COMPATIBILITY_SUBREQUEST_HTTP_ERROR_"`
	SkipNullVariablesError  ApolloCompatibilityFlag `yaml:"skip_null_variables_error" envPrefix:"APOLLO_ROUTER_COMPATIBILITY_SKIP_NULL_VARIABLES_ERROR_"`
	CacheControlAnyPublic   ApolloCompatibilityFlag `yaml:"cache_control_any_public" envPrefix:"APOLLO_ROUTER_COMPATIBILITY_CACHE_CONTROL_ANY_PUBLIC_"`
}

type ApolloCompatibilityFlag struct {
	Enabled bool `yaml:"enabled" envDefault:"false" env:"ENABLED"`
}

type ClientHeader struct {
	Name    string `yaml:"name,omitempty"`
	Version string `yaml:"version,omitempty"`
}

type CacheWarmupSource struct {
	Filesystem *CacheWarmupFileSystemSource `yaml:"filesystem,omitempty"`
	CdnSource  CacheWarmupCDNSource         `yaml:"cdn,omitempty"`
}

type CacheWarmupFileSystemSource struct {
	Path string `yaml:"path" env:"CACHE_WARMUP_SOURCE_FILESYSTEM_PATH"`
}

type CacheWarmupCDNSource struct {
	Enabled bool `yaml:"enabled" envDefault:"true" env:"CACHE_WARMUP_SOURCE_CDN_ENABLED"`
}

type CacheWarmupConfiguration struct {
	Enabled          bool              `yaml:"enabled" envDefault:"false" env:"CACHE_WARMUP_ENABLED"`
	Source           CacheWarmupSource `yaml:"source"  env:"CACHE_WARMUP_SOURCE"`
	Workers          int               `yaml:"workers" envDefault:"8" env:"CACHE_WARMUP_WORKERS"`
	ItemsPerSecond   int               `yaml:"items_per_second" envDefault:"50" env:"CACHE_WARMUP_ITEMS_PER_SECOND"`
	ItemDelay        time.Duration     `yaml:"item_delay" envDefault:"0s" env:"CACHE_WARMUP_ITEM_DELAY"`
	Timeout          time.Duration     `yaml:"timeout" envDefault:"30s" env:"CACHE_WARMUP_TIMEOUT"`
	InMemoryFallback bool              `yaml:"in_memory_fallback" envDefault:"true" env:"CACHE_WARMUP_IN_MEMORY_FALLBACK"`
}

type MCPConfiguration struct {
	Enabled                   bool             `yaml:"enabled" envDefault:"false" env:"MCP_ENABLED"`
	Server                    MCPServer        `yaml:"server,omitempty"`
	Storage                   MCPStorageConfig `yaml:"storage,omitempty"`
	Session                   MCPSessionConfig `yaml:"session,omitempty"`
	GraphName                 string           `yaml:"graph_name" envDefault:"mygraph" env:"MCP_GRAPH_NAME"`
	ExcludeMutations          bool             `yaml:"exclude_mutations" envDefault:"false" env:"MCP_EXCLUDE_MUTATIONS"`
	EnableArbitraryOperations bool             `yaml:"enable_arbitrary_operations" envDefault:"false" env:"MCP_ENABLE_ARBITRARY_OPERATIONS"`
	ExposeSchema              bool             `yaml:"expose_schema" envDefault:"false" env:"MCP_EXPOSE_SCHEMA"`
	RouterURL                 string           `yaml:"router_url,omitempty" env:"MCP_ROUTER_URL"`
	// OmitToolNamePrefix removes the "execute_operation_" prefix from MCP tool names.
	// When enabled, GetUser becomes get_user. When disabled (default), GetUser becomes execute_operation_get_user.
	OmitToolNamePrefix bool `yaml:"omit_tool_name_prefix" envDefault:"false" env:"MCP_OMIT_TOOL_NAME_PREFIX"`
	// OmitToolTitlePrefix removes the MCP operation prefix from the MCP tool title.
	// When enabled, "Execute operation GetUser" becomes "GetUser".
	OmitToolTitlePrefix bool                  `yaml:"omit_tool_title_prefix" envDefault:"false" env:"MCP_OMIT_TOOL_TITLE_PREFIX"`
	OAuth               MCPOAuthConfiguration `yaml:"oauth,omitempty" envPrefix:"MCP_OAUTH_"`
	// ResourceDocumentation is a URL to a human-readable page describing this MCP resource,
	// its access policies, and how to get started. Included in RFC 9728 Protected Resource Metadata if set.
	ResourceDocumentation string `yaml:"resource_documentation,omitempty" env:"MCP_RESOURCE_DOCUMENTATION"`
	// OutputSchema configures MCP structured tool output (outputSchema + structuredContent).
	OutputSchema MCPOutputSchemaConfiguration `yaml:"output_schema,omitempty"`
	// Servers adds MCP servers by name. The router serves each server on the path /mcp/<name>
	// of the shared listener, next to the server of the options above on /mcp.
	Servers map[string]MCPServerEntry `yaml:"servers,omitempty"`
	// ServersOnly removes the server of the options above from /mcp. The router then serves
	// only the servers in Servers.
	ServersOnly bool `yaml:"servers_only" envDefault:"false" env:"MCP_SERVERS_ONLY"`
}

// MCPServerEntry holds the options that a server in mcp.servers sets for itself. The server
// takes all other options from the top-level mcp options.
type MCPServerEntry struct {
	Storage MCPStorageConfig      `yaml:"storage,omitempty"`
	OAuth   MCPOAuthConfiguration `yaml:"oauth,omitempty"`
}

// ServersByPath returns the configuration of each MCP server that the router starts, by the
// path of the server. The server of the top-level options is on /mcp, unless ServersOnly is set.
func (c MCPConfiguration) ServersByPath() map[string]MCPConfiguration {
	servers := map[string]MCPConfiguration{}
	if !c.ServersOnly {
		servers["/mcp"] = c
	}
	for name, entry := range c.Servers {
		server := c
		server.Servers = nil
		server.GraphName = name
		server.Storage = entry.Storage
		server.OAuth = entry.OAuth
		// Environment defaults do not reach a map entry, so take them from the top level.
		server.Storage.PollInterval = cmp.Or(entry.Storage.PollInterval, c.Storage.PollInterval)
		server.OAuth.MaxScopeCombinations = cmp.Or(entry.OAuth.MaxScopeCombinations, c.OAuth.MaxScopeCombinations)
		servers["/mcp/"+name] = server
	}
	return servers
}

// MCPOutputSchemaConfiguration configures MCP structured tool output (spec revision 2025-06-18):
// an output schema declared on operation tools and structured content on successful tool
// results. A tool whose schema cannot be derived stays registered without an output schema.
// Disabled by default because it increases tools/list and result payload sizes.
type MCPOutputSchemaConfiguration struct {
	Enabled bool `yaml:"enabled" envDefault:"false" env:"MCP_OUTPUT_SCHEMA_ENABLED"`
}

type MCPOAuthConfiguration struct {
	Enabled bool                `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	JWKS    []JWKSConfiguration `yaml:"jwks"`
	// Deprecated: AuthorizationServerURL is deprecated, use AuthorizationServerURLs instead.
	AuthorizationServerURL string `yaml:"authorization_server_url,omitempty" env:"AUTHORIZATION_SERVER_URL"`
	// AuthorizationServerURLs configures multiple OAuth 2.0 authorization servers.
	// All entries are advertised in the RFC 9728 Protected Resource Metadata.
	// Use AuthorizationServers to read the merged list of both fields.
	AuthorizationServerURLs []string `yaml:"authorization_server_urls,omitempty" env:"AUTHORIZATION_SERVER_URLS"`
	// Scopes configures which OAuth scopes are required for different MCP operations.
	Scopes MCPOAuthScopesConfiguration `yaml:"scopes,omitempty" envPrefix:"SCOPES_"`
	// ScopeChallengeIncludeTokenScopes controls whether the server includes the token's existing scopes
	// in the scope parameter of 403 insufficient_scope responses.
	// When false (default), only the scopes required for the operation are returned (RFC 6750 strict).
	// When true, the token's existing scopes are unioned with the required scopes.
	// This is a workaround for MCP client SDKs that replace rather than accumulate scopes.
	ScopeChallengeIncludeTokenScopes bool `yaml:"scope_challenge_include_token_scopes" envDefault:"false" env:"SCOPE_CHALLENGE_INCLUDE_TOKEN_SCOPES"`
	// MaxScopeCombinations sets the upper limit on the number of OR-group combinations
	// produced when computing the Cartesian product of @requiresScopes across fields.
	// Increase for complex RBAC configurations.
	MaxScopeCombinations int `yaml:"max_scope_combinations" envDefault:"2048" env:"MAX_SCOPE_COMBINATIONS"`
}

// AuthorizationServers returns all configured authorization server URLs.
// It merges AuthorizationServerURL with AuthorizationServerURLs.
// The single URL comes first. Empty and duplicate entries are removed.
func (c MCPOAuthConfiguration) AuthorizationServers() []string {
	var servers []string
	seen := make(map[string]struct{}, len(c.AuthorizationServerURLs)+1)
	for _, url := range append([]string{c.AuthorizationServerURL}, c.AuthorizationServerURLs...) {
		if url == "" {
			continue
		}
		if _, ok := seen[url]; ok {
			continue
		}
		seen[url] = struct{}{}
		servers = append(servers, url)
	}
	return servers
}

// MCPOAuthScopesConfiguration defines which scopes are required for different MCP operations.
// All configured scopes are automatically unioned into scopes_supported for OAuth metadata discovery.
type MCPOAuthScopesConfiguration struct {
	// Initialize specifies scopes required for ALL HTTP requests (checked before JSON-RPC parsing).
	// This is the baseline scope needed to establish an MCP connection.
	Initialize []string `yaml:"initialize,omitempty" env:"INITIALIZE"`
	// ToolsList specifies scopes required for the tools/list MCP method.
	ToolsList []string `yaml:"tools_list,omitempty" env:"TOOLS_LIST"`
	// ToolsCall specifies scopes required for the tools/call MCP method (any tool).
	ToolsCall []string `yaml:"tools_call,omitempty" env:"TOOLS_CALL"`
	// ExecuteGraphQL specifies scopes required to call the execute_graphql built-in tool.
	// Additive to tools_call scopes. Only relevant when enable_arbitrary_operations is true.
	ExecuteGraphQL []string `yaml:"execute_graphql,omitempty" env:"EXECUTE_GRAPHQL"`
	// GetOperationInfo specifies scopes required to call the get_operation_info built-in tool.
	// Additive to tools_call scopes.
	GetOperationInfo []string `yaml:"get_operation_info,omitempty" env:"GET_OPERATION_INFO"`
	// GetSchema specifies scopes required to call the get_schema built-in tool.
	// Additive to tools_call scopes. Only relevant when expose_schema is true.
	GetSchema []string `yaml:"get_schema,omitempty" env:"GET_SCHEMA"`
	// GenerateQuery specifies scopes required to call the generate_query built-in tool.
	// Additive to tools_call scopes. Only relevant when query generation is enabled.
	GenerateQuery []string `yaml:"generate_query,omitempty" env:"GENERATE_QUERY"`
}

type MCPSessionConfig struct {
	Stateless bool `yaml:"stateless" envDefault:"true" env:"MCP_SESSION_STATELESS"`
}

type MCPStorageConfig struct {
	ProviderID string `yaml:"provider_id,omitempty" env:"MCP_STORAGE_PROVIDER_ID"`
	// ObjectPath is the path of an operation manifest in the storage provider. When set, the
	// operations are loaded from the manifest and reloaded when its revision changes.
	ObjectPath   string        `yaml:"object_path,omitempty" env:"MCP_STORAGE_OBJECT_PATH"`
	PollInterval time.Duration `yaml:"poll_interval,omitempty" envDefault:"10s" env:"MCP_STORAGE_POLL_INTERVAL"`
}

type MCPServer struct {
	ListenAddr string `yaml:"listen_addr" envDefault:"localhost:5025" env:"MCP_SERVER_LISTEN_ADDR"`
	BaseURL    string `yaml:"base_url,omitempty" env:"MCP_SERVER_BASE_URL"`
	// Version is reported to MCP clients as the server version in serverInfo.
	// Defaults to the router release version when unset.
	Version string `yaml:"version,omitempty" env:"MCP_SERVER_VERSION"`
	// Title is a human-readable display name for this MCP server, reported in
	// serverInfo. MCP clients show it in UIs, falling back to the machine name
	// derived from graph_name when unset.
	Title string `yaml:"title,omitempty" env:"MCP_SERVER_TITLE"`
	// Description is a human-readable description of this MCP server, reported
	// in serverInfo.
	Description string            `yaml:"description,omitempty" env:"MCP_SERVER_DESCRIPTION"`
	Discover    MCPDiscoverConfig `yaml:"discover,omitempty" envPrefix:"MCP_SERVER_DISCOVER_"`
}

// MCPDiscoverConfig configures the server identity exposed via the MCP
// server/discover method (SEP-2575, protocol version 2026-07-28).
type MCPDiscoverConfig struct {
	// Instructions is natural-language guidance for MCP clients on how to use this
	// server. It is served in the server/discover response and in the legacy
	// initialize response, so all clients receive it regardless of era.
	Instructions string `yaml:"instructions,omitempty" env:"INSTRUCTIONS"`
}

type ConnectRPCConfiguration struct {
	Enabled         bool                    `yaml:"enabled" envDefault:"false" env:"CONNECT_RPC_ENABLED"`
	Server          ConnectRPCServer        `yaml:"server,omitempty" envPrefix:"CONNECT_RPC_SERVER_"`
	Storage         ConnectRPCStorageConfig `yaml:"storage,omitempty"`
	GraphQLEndpoint string                  `yaml:"graphql_endpoint,omitempty" env:"CONNECT_RPC_GRAPHQL_ENDPOINT"`
}

type ConnectRPCStorageConfig struct {
	ProviderID string `yaml:"provider_id,omitempty" env:"CONNECT_RPC_STORAGE_PROVIDER_ID"`
}

type ConnectRPCServer struct {
	ListenAddr string `yaml:"listen_addr" envDefault:"localhost:5026" env:"LISTEN_ADDR"`
	BaseURL    string `yaml:"base_url,omitempty" env:"BASE_URL"`
}

type PluginsConfiguration struct {
	Enabled  bool                        `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	Path     string                      `yaml:"path" envDefault:"plugins" env:"PATH"`
	Registry PluginRegistryConfiguration `yaml:"registry" envPrefix:"REGISTRY_"`
}

type PluginRegistryConfiguration struct {
	URL      string `yaml:"url" env:"URL" envDefault:"cosmo-registry.wundergraph.com"`
	Insecure bool   `yaml:"insecure" env:"INSECURE" envDefault:"false"`
}

type IntrospectionConfiguration struct {
	Enabled bool   `yaml:"enabled" envDefault:"true" env:"INTROSPECTION_ENABLED"`
	Secret  string `yaml:"secret" env:"INTROSPECTION_SECRET"`
}

type Config struct {
	Version string `yaml:"version,omitempty" ignored:"true"`

	InstanceID     string                  `yaml:"instance_id,omitempty" env:"INSTANCE_ID"`
	Graph          Graph                   `yaml:"graph,omitempty"`
	Telemetry      Telemetry               `yaml:"telemetry,omitempty"`
	Pyroscope      Pyroscope               `yaml:"pyroscope,omitempty" envPrefix:"PYROSCOPE_"`
	GraphqlMetrics GraphqlMetrics          `yaml:"graphql_metrics,omitempty"`
	CORS           CORS                    `yaml:"cors,omitempty"`
	Cluster        Cluster                 `yaml:"cluster,omitempty"`
	Compliance     ComplianceConfig        `yaml:"compliance,omitempty"`
	TLS            TLSConfiguration        `yaml:"tls,omitempty"`
	CacheControl   CacheControlPolicy      `yaml:"cache_control_policy"`
	MCP            MCPConfiguration        `yaml:"mcp,omitempty"`
	ConnectRPC     ConnectRPCConfiguration `yaml:"connect_rpc,omitempty"`
	DemoMode       bool                    `yaml:"demo_mode,omitempty" envDefault:"false" env:"DEMO_MODE"`

	Modules        map[string]any      `yaml:"modules,omitempty"`
	Headers        HeaderRules         `yaml:"headers,omitempty"`
	TrafficShaping TrafficShapingRules `yaml:"traffic_shaping,omitempty" envPrefix:"TRAFFIC_SHAPING_"`
	FileUpload     FileUpload          `yaml:"file_upload,omitempty"`
	AccessLogs     AccessLogsConfig    `yaml:"access_logs,omitempty"`
	Batching       BatchingConfig      `yaml:"batching,omitempty"`

	ListenAddr                    string                      `yaml:"listen_addr" envDefault:"localhost:3002" env:"LISTEN_ADDR"`
	ControlplaneURL               string                      `yaml:"controlplane_url" envDefault:"https://cosmo-cp.wundergraph.com" env:"CONTROLPLANE_URL"`
	PlaygroundConfig              PlaygroundConfig            `yaml:"playground,omitempty"`
	PlaygroundEnabled             bool                        `yaml:"playground_enabled" envDefault:"true" env:"PLAYGROUND_ENABLED"`
	IntrospectionEnabled          bool                        `yaml:"introspection_enabled" envDefault:"true"` // deprecated, use IntrospectionConfiguration instead
	IntrospectionConfig           IntrospectionConfiguration  `yaml:"introspection,omitempty"`
	QueryPlansEnabled             bool                        `yaml:"query_plans_enabled" envDefault:"true" env:"QUERY_PLANS_ENABLED"`
	LogLevel                      zapcore.Level               `yaml:"log_level" envDefault:"info" env:"LOG_LEVEL"`
	JSONLog                       bool                        `yaml:"json_log" envDefault:"true" env:"JSON_LOG"`
	LogServiceName                string                      `yaml:"log_service_name" envDefault:"@wundergraph/router" env:"LOG_SERVICE_NAME"`
	ShutdownDelay                 time.Duration               `yaml:"shutdown_delay" envDefault:"60s" env:"SHUTDOWN_DELAY"`
	GracePeriod                   time.Duration               `yaml:"grace_period" envDefault:"30s" env:"GRACE_PERIOD"`
	DrainPeriod                   *time.Duration              `yaml:"drain_period,omitempty" env:"DRAIN_PERIOD"`
	PollInterval                  time.Duration               `yaml:"poll_interval" envDefault:"10s" env:"POLL_INTERVAL"`
	PollJitter                    time.Duration               `yaml:"poll_jitter" envDefault:"5s" env:"POLL_JITTER"`
	HealthCheckPath               string                      `yaml:"health_check_path" envDefault:"/health" env:"HEALTH_CHECK_PATH"`
	ReadinessCheckPath            string                      `yaml:"readiness_check_path" envDefault:"/health/ready" env:"READINESS_CHECK_PATH"`
	LivenessCheckPath             string                      `yaml:"liveness_check_path" envDefault:"/health/live" env:"LIVENESS_CHECK_PATH"`
	GraphQLPath                   string                      `yaml:"graphql_path" envDefault:"/graphql" env:"GRAPHQL_PATH"`
	PlaygroundPath                string                      `yaml:"playground_path" envDefault:"/" env:"PLAYGROUND_PATH"`
	Authentication                AuthenticationConfiguration `yaml:"authentication,omitempty"`
	Authorization                 AuthorizationConfiguration  `yaml:"authorization,omitempty"`
	RateLimit                     RateLimitConfiguration      `yaml:"rate_limit,omitempty"`
	LocalhostFallbackInsideDocker bool                        `yaml:"localhost_fallback_inside_docker" envDefault:"true" env:"LOCALHOST_FALLBACK_INSIDE_DOCKER"`
	CDN                           CDNConfiguration            `yaml:"cdn,omitempty"`
	DevelopmentMode               bool                        `yaml:"dev_mode" envDefault:"false" env:"DEV_MODE"`
	Events                        EventsConfiguration         `yaml:"events,omitempty"`
	CacheWarmup                   CacheWarmupConfiguration    `yaml:"cache_warmup,omitempty"`
	ResponseCache                 ResponseCacheConfiguration  `yaml:"response_cache,omitempty" envPrefix:"RESPONSE_CACHE_"`

	RouterConfigPath   string `yaml:"router_config_path,omitempty" env:"ROUTER_CONFIG_PATH"`
	RouterRegistration bool   `yaml:"router_registration" env:"ROUTER_REGISTRATION" envDefault:"true"`

	OverrideRoutingURL OverrideRoutingURLConfiguration `yaml:"override_routing_url"`

	Overrides OverridesConfiguration `yaml:"overrides"`

	SecurityConfiguration SecurityConfiguration `yaml:"security,omitempty"`

	EngineExecutionConfiguration EngineExecutionConfiguration `yaml:"engine"`

	WebSocket WebSocketConfiguration `yaml:"websocket,omitempty"`

	SubgraphErrorPropagation SubgraphErrorPropagationConfiguration `yaml:"subgraph_error_propagation" envPrefix:"SUBGRAPH_ERROR_PROPAGATION_"`

	SubgraphExtensionPropagation SubgraphExtensionPropagationConfiguration `yaml:"subgraph_extension_propagation" envPrefix:"SUBGRAPH_EXTENSION_PROPAGATION_"`

	StorageProviders               StorageProviders                `yaml:"storage_providers" envPrefix:"STORAGE_PROVIDER_"`
	ExecutionConfig                ExecutionConfig                 `yaml:"execution_config"`
	SplitConfigPoller              SplitConfigPollerRules          `yaml:"split_config_poller" envPrefix:"SPLIT_CONFIG_POLLER_"`
	PersistedOperationsConfig      PersistedOperationsConfig       `yaml:"persisted_operations" envPrefix:"PERSISTED_OPERATIONS_"`
	AutomaticPersistedQueries      AutomaticPersistedQueriesConfig `yaml:"automatic_persisted_queries"`
	ApolloCompatibilityFlags       ApolloCompatibilityFlags        `yaml:"apollo_compatibility_flags"`
	ApolloRouterCompatibilityFlags ApolloRouterCompatibilityFlags  `yaml:"apollo_router_compatibility_flags"`
	GraphQLOverHTTP                GraphQLOverHTTPConfiguration    `yaml:"graphql_over_http" envPrefix:"GRAPHQL_OVER_HTTP_"`
	ClientHeader                   ClientHeader                    `yaml:"client_header"`

	BackwardsCompatibility BackwardsCompatibilityConfiguration `yaml:"backwards_compatibility" envPrefix:"BACKWARDS_COMPATIBILITY_"`

	Plugins PluginsConfiguration `yaml:"plugins" envPrefix:"PLUGINS_"`

	WatchConfig WatchConfig `yaml:"watch_config" envPrefix:"WATCH_CONFIG_"`
}

type WatchConfig struct {
	Enabled      bool                    `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	Interval     time.Duration           `yaml:"interval" envDefault:"10s" env:"INTERVAL"`
	StartupDelay WatchConfigStartupDelay `yaml:"startup_delay" envPrefix:"STARTUP_DELAY_"`
}

type WatchConfigStartupDelay struct {
	Enabled bool          `yaml:"enabled" envDefault:"false" env:"ENABLED"`
	Maximum time.Duration `yaml:"maximum" envDefault:"10s" env:"MAXIMUM"`
}

type PlaygroundConfig struct {
	Enabled          bool   `yaml:"enabled" envDefault:"true" env:"PLAYGROUND_ENABLED"`
	Path             string `yaml:"path" envDefault:"/" env:"PLAYGROUND_PATH"`
	ConcurrencyLimit int    `yaml:"concurrency_limit,omitempty" envDefault:"10" env:"PLAYGROUND_CONCURRENCY_LIMIT"`
}

type LoadResult struct {
	Config Config

	// DefaultLoaded is set to true when no config is found at the default path and the defaults are used.
	DefaultLoaded bool
}

// EffectiveDrainPeriod returns how long the router drains keep-alive connections on a real stop.
// When drain_period is unset, the drain gets the part of shutdown_delay that grace_period leaves.
func (c *Config) EffectiveDrainPeriod() time.Duration {
	if c.DrainPeriod != nil {
		return *c.DrainPeriod
	}
	return max(c.ShutdownDelay-c.GracePeriod, 0)
}

// LoadConfig validates each file after environment expansion. When multiple
// files are merged, validate the result too because a merge can violate oneOf.
func LoadConfig(configFilePaths []string) (*LoadResult, error) {
	cfg := &LoadResult{
		Config:        Config{},
		DefaultLoaded: false,
	}

	// Try to load the environment variables into the config
	if err := env.Parse(&cfg.Config); err != nil {
		return nil, err
	}

	// Contains the bytes of every config as bytes
	configListBytes := make([][]byte, 0, len(configFilePaths))

	usesMultipleConfigs := len(configFilePaths) > 1
	validate := configValidator(JSONSchema)

	// Join all errors in all configs and don't return early
	// This is so that the user can fix all config issues in one go
	var errs error

	for _, configFilePath := range configFilePaths {
		// In case the user specified space around the comma, we trim the spaces
		configFilePath = strings.TrimSpace(configFilePath)

		// Read the custom config file
		var configFileBytes []byte
		configFileBytes, err := os.ReadFile(configFilePath)

		if err != nil {
			if configFilePath == DefaultConfigPath {
				// We want to keep this simple and not allow the default config since we don't have a yaml to merge
				// for the default config
				if usesMultipleConfigs {
					errs = errors.Join(errs, errors.New("cannot use default config with multiple configurations"))
					continue
				}
				cfg.DefaultLoaded = true
			} else {
				errs = errors.Join(errs, fmt.Errorf("could not read custom config file %s: %w", configFilePath, err))
				continue
			}
		}

		if configFileBytes != nil {
			// Expand environment variables in the config file
			// and unmarshal it into the config struct
			configYamlData := os.ExpandEnv(string(configFileBytes))

			marshalValidationConfig := Config{}
			if err = yaml.Unmarshal([]byte(configYamlData), &marshalValidationConfig); err != nil {
				errs = errors.Join(errs, fmt.Errorf("failed to unmarshal router config for %s: %w", configFilePath, err))
				continue
			}

			// Validate the config against the JSON schema
			configFileBytes = []byte(configYamlData)

			err = validate(configFileBytes)
			if err != nil {
				errs = errors.Join(errs, fmt.Errorf("router config validation error for %s: %w", configFilePath, err))
				continue
			}

			// If there is at least a single existing join error
			// we know we won't attempt to merge the yaml configuration
			if errs == nil {
				configListBytes = append(configListBytes, configFileBytes)
			}
		}
	}

	if errs != nil {
		return nil, fmt.Errorf("errors while loading config files: %w", errs)
	}

	// In case defaultLoaded is true, it means that the user did not provide a
	// config file that was loaded, thus we don't have anything to process
	if !cfg.DefaultLoaded {
		yamlFinalBytes := configListBytes[0]
		// Attempt to merge only if we have more than one file
		if usesMultipleConfigs {
			// Merge to create the final yaml config
			processedBytes, err := yamlmerge.YAMLMerge(configListBytes, true)
			if err != nil {
				return nil, err
			}
			yamlFinalBytes = processedBytes
			if err := validate(yamlFinalBytes); err != nil {
				return nil, fmt.Errorf("router config validation error when combined : %w", err)
			}
		}

		// Unmarshal the final config version
		err := yaml.Unmarshal(yamlFinalBytes, &cfg.Config)
		if err != nil {
			return nil, fmt.Errorf("failed to unmarshal router config: %w", err)
		}
	}

	// The drain runs inside the shutdown delay, so an explicit drain period must leave the grace period
	// for the actual shutdown. The derived default always fits.
	if c := cfg.Config; c.DrainPeriod != nil && *c.DrainPeriod > 0 && *c.DrainPeriod+c.GracePeriod > c.ShutdownDelay {
		return nil, fmt.Errorf("drain_period (%s) + grace_period (%s) must not exceed shutdown_delay (%s)", *c.DrainPeriod, c.GracePeriod, c.ShutdownDelay)
	}

	// Validate the status codes configuration
	if statusCodes := cfg.Config.GraphQLOverHTTP.StatusCodes; !statusCodes.IsValid() {
		return nil, fmt.Errorf("graphql_over_http.status_codes must be %q or %q, got %q",
			GraphQLOverHTTPStatusCodesLegacy, GraphQLOverHTTPStatusCodesSeptember2026, statusCodes)
	}

	// Reject negative byte budgets supplied via environment variables (YAML schema already enforces minimum: 0).
	if maxBytes := cfg.Config.EngineExecutionConfiguration.ExecutionPlanCache.MaxBytes; maxBytes < 0 {
		return nil, fmt.Errorf("engine.execution_plan_cache.max_bytes must be zero or greater, got %d", maxBytes)
	}

	// Post-process the config
	if cfg.Config.DevelopmentMode {
		cfg.Config.JSONLog = false
		cfg.Config.SubgraphErrorPropagation.Enabled = true
		cfg.Config.SubgraphErrorPropagation.PropagateStatusCodes = true
		cfg.Config.SubgraphErrorPropagation.OmitLocations = false
		cfg.Config.SubgraphErrorPropagation.AllowedExtensionFields = unique.SliceElements(append(cfg.Config.SubgraphErrorPropagation.AllowedExtensionFields, "code", "stacktrace"))
	}

	return cfg, nil
}
