package core

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/common"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	rmetric "github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
	rtrace "github.com/wundergraph/cosmo/router/pkg/trace"
	"go.opentelemetry.io/otel"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestSetupTelemetryMetricsOnlyErrorHandler(t *testing.T) {
	// Don't run in parallel: telemetry setup changes OTEL globals.
	previousHandler := otel.GetErrorHandler()
	previousMeterProvider := otel.GetMeterProvider()
	t.Cleanup(func() {
		otel.SetErrorHandler(previousHandler)
		otel.SetMeterProvider(previousMeterProvider)
	})

	logCore, logs := observer.New(zap.ErrorLevel)
	r := &Router{Config: Config{
		logger:               zap.New(logCore),
		traceConfig:          &rtrace.Config{Enabled: false},
		metricConfig:         &rmetric.Config{OpenTelemetry: rmetric.OpenTelemetry{Enabled: true}},
		graphqlMetricsConfig: &GraphQLMetricsConfig{},
	}}
	require.NoError(t, r.setupTelemetry(t.Context()))
	t.Cleanup(func() {
		require.NoError(t, r.otlpMeterProvider.Shutdown(context.Background()))
	})

	exportErr := errors.New("metrics export failed")
	otel.Handle(exportErr)
	require.Equal(t, 1, logs.Len())
	entry := logs.All()[0]
	assert.Equal(t, "otel error", entry.Message)
	assert.Equal(t, exportErr.Error(), entry.ContextMap()["error"])
}

func TestDeprecatedWebSocketPollerSettings(t *testing.T) {
	options := []string{"enable_net_poll", "websocket_server_poll_timeout", "websocket_server_conn_buffer_size"}
	for _, tc := range []struct {
		name     string
		engine   string
		env      map[string]string
		warnings []string
	}{
		{name: "Omitted settings produce no warnings"},
		{
			name:     "Disabling netpoll in YAML warns only about enable_net_poll",
			engine:   "enable_net_poll: false",
			warnings: []string{"enable_net_poll"},
		},
		{
			name:     "A zero poll timeout in YAML warns only about websocket_server_poll_timeout",
			engine:   "websocket_server_poll_timeout: 0s",
			warnings: []string{"websocket_server_poll_timeout"},
		},
		{
			name:     "A zero connection buffer size in YAML warns only about websocket_server_conn_buffer_size",
			engine:   "websocket_server_conn_buffer_size: 0",
			warnings: []string{"websocket_server_conn_buffer_size"},
		},
		{
			name:     "Enabling netpoll with a timeout and buffer size in YAML warns about all three settings",
			engine:   "enable_net_poll: true, websocket_server_poll_timeout: 1s, websocket_server_conn_buffer_size: 128",
			warnings: options,
		},
		{
			name: "False and zero environment values warn about all three settings",
			env: map[string]string{
				"ENGINE_ENABLE_NET_POLL":                   "false",
				"ENGINE_WEBSOCKET_SERVER_POLL_TIMEOUT":     "0s",
				"ENGINE_WEBSOCKET_SERVER_CONN_BUFFER_SIZE": "0",
			},
			warnings: options,
		},
		{
			name: "True and nonzero environment values warn about all three settings",
			env: map[string]string{
				"ENGINE_ENABLE_NET_POLL":                   "true",
				"ENGINE_WEBSOCKET_SERVER_POLL_TIMEOUT":     "750ms",
				"ENGINE_WEBSOCKET_SERVER_CONN_BUFFER_SIZE": "64",
			},
			warnings: options,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, option := range options {
				key := "ENGINE_" + strings.ToUpper(option)
				t.Setenv(key, tc.env[key])
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			input := "version: '1'\nrouter_config_path: config.json\nengine: {" + tc.engine + "}\n"
			require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
			loaded, err := config.LoadConfig([]string{path})
			require.NoError(t, err)

			logCore, logs := observer.New(zap.WarnLevel)
			router, err := NewRouter(t.Context(),
				WithLogger(zap.New(logCore)),
				WithEngineExecutionConfig(loaded.Config.EngineExecutionConfiguration),
			)
			require.NoError(t, err)
			assert.NotContains(t, router.Usage(), "engine_execution_configuration_enable_net_poll")

			warnings := logs.FilterMessageSnippet("is deprecated and has no effect")
			require.Equal(t, len(tc.warnings), warnings.Len())
			for _, option := range tc.warnings {
				warning := warnings.FilterMessageSnippet("engine." + option)
				require.Equal(t, 1, warning.Len())
				assert.Contains(t, warning.All()[0].Message, "ENGINE_"+strings.ToUpper(option))
			}
		})
	}
}

func TestOverrideURLConfig(t *testing.T) {
	options := []Option{
		WithOverrideRoutingURL(config.OverrideRoutingURLConfiguration{
			Subgraphs: map[string]string{
				"some-subgraph": "http://localhost:8080",
			},
		}),
	}
	router, err := NewRouter(t.Context(), options...)
	assert.Nil(t, err)

	routerConfig := &nodev1.RouterConfig{
		EngineConfig: &nodev1.EngineConfiguration{
			DatasourceConfigurations: []*nodev1.DataSourceConfiguration{
				{
					Id: "some-subgraph",
					CustomGraphql: &nodev1.DataSourceCustom_GraphQL{
						Fetch: &nodev1.FetchConfiguration{
							Url: &nodev1.ConfigurationVariable{
								StaticVariableContent: "http://localhost:8000",
							},
						},
						Subscription: &nodev1.GraphQLSubscriptionConfiguration{
							Enabled: true,
							Url: &nodev1.ConfigurationVariable{
								StaticVariableContent: "http://localhost:8000/ws",
							},
							Protocol:             common.GraphQLSubscriptionProtocol_GRAPHQL_SUBSCRIPTION_PROTOCOL_WS.Enum(),
							WebsocketSubprotocol: common.GraphQLWebsocketSubprotocol_GRAPHQL_WEBSOCKET_SUBPROTOCOL_AUTO.Enum(),
						},
					},
				},
			},
		},
		Subgraphs: []*nodev1.Subgraph{
			{
				Id:         "some-subgraph",
				Name:       "some-subgraph",
				RoutingUrl: "http://localhost:8000",
			},
		},
	}

	subgraphs, err := configureSubgraphOverwrites(
		routerConfig.EngineConfig,
		routerConfig.Subgraphs,
		router.overrideRoutingURLConfiguration,
		router.overrides,
		false,
	)
	assert.Nil(t, err)

	parsedURL, err := url.Parse("http://localhost:8080")
	assert.Nil(t, err)

	assert.Equal(t, "http://localhost:8080", routerConfig.Subgraphs[0].RoutingUrl)
	assert.Equal(t, "http://localhost:8080", routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Fetch.Url.StaticVariableContent)
	assert.Equal(t, "http://localhost:8000/ws", routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Subscription.Url.StaticVariableContent)
	assert.Equal(t, parsedURL, subgraphs[0].Url)
}

func TestApqAndSafelistErrors(t *testing.T) {
	options := []Option{
		WithAutomatedPersistedQueriesConfig(config.AutomaticPersistedQueriesConfig{
			Enabled: true,
		}),
		WithPersistedOperationsConfig(config.PersistedOperationsConfig{
			Safelist: config.SafelistConfiguration{
				Enabled: true,
			},
		}),
	}
	_, err := NewRouter(t.Context(), options...)
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "automatic persisted queries and safelist cannot be enabled at the same time (as APQ would permit queries that are not in the safelist)")
}

func TestOverridesConfig(t *testing.T) {
	options := []Option{
		WithOverrides(config.OverridesConfiguration{
			Subgraphs: map[string]config.SubgraphOverridesConfiguration{
				"some-subgraph": {
					RoutingURL:                       "http://localhost:8080",
					SubscriptionURL:                  "http://localhost:8080/ws",
					SubscriptionProtocol:             "ws",
					SubscriptionWebsocketSubprotocol: "graphql-ws",
				},
			},
		}),
	}
	router, err := NewRouter(t.Context(), options...)
	assert.Nil(t, err)

	routerConfig := &nodev1.RouterConfig{
		EngineConfig: &nodev1.EngineConfiguration{
			DatasourceConfigurations: []*nodev1.DataSourceConfiguration{
				{
					Id: "some-subgraph",
					CustomGraphql: &nodev1.DataSourceCustom_GraphQL{
						Fetch: &nodev1.FetchConfiguration{
							Url: &nodev1.ConfigurationVariable{
								StaticVariableContent: "http://localhost:8000",
							},
						},
						Subscription: &nodev1.GraphQLSubscriptionConfiguration{
							Enabled: true,
							Url: &nodev1.ConfigurationVariable{
								StaticVariableContent: "http://localhost:8000/ws",
							},
							Protocol:             common.GraphQLSubscriptionProtocol_GRAPHQL_SUBSCRIPTION_PROTOCOL_SSE.Enum(),
							WebsocketSubprotocol: common.GraphQLWebsocketSubprotocol_GRAPHQL_WEBSOCKET_SUBPROTOCOL_AUTO.Enum(),
						},
					},
				},
			},
		},
		Subgraphs: []*nodev1.Subgraph{
			{
				Id:         "some-subgraph",
				Name:       "some-subgraph",
				RoutingUrl: "http://localhost:8000",
			},
		},
	}

	subgraphs, err := configureSubgraphOverwrites(
		routerConfig.EngineConfig,
		routerConfig.Subgraphs,
		router.overrideRoutingURLConfiguration,
		router.overrides,
		false,
	)
	assert.Nil(t, err)

	parsedURL, err := url.Parse("http://localhost:8080")
	assert.Nil(t, err)

	assert.Equal(t, "http://localhost:8080", routerConfig.Subgraphs[0].RoutingUrl)
	assert.Equal(t, "http://localhost:8080", routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Fetch.Url.StaticVariableContent)
	assert.Equal(t, "http://localhost:8080/ws", routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Subscription.Url.StaticVariableContent)
	assert.Equal(t, common.GraphQLSubscriptionProtocol_GRAPHQL_SUBSCRIPTION_PROTOCOL_WS.Enum(), routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Subscription.Protocol)
	assert.Equal(t, common.GraphQLWebsocketSubprotocol_GRAPHQL_WEBSOCKET_SUBPROTOCOL_WS.Enum(), routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Subscription.WebsocketSubprotocol)
	assert.Equal(t, parsedURL, subgraphs[0].Url)
}

func TestOverridesPriority(t *testing.T) {
	options := []Option{
		WithOverrideRoutingURL(config.OverrideRoutingURLConfiguration{
			Subgraphs: map[string]string{
				"some-subgraph": "http://localhost:8081",
			},
		}),
		WithOverrides(config.OverridesConfiguration{
			Subgraphs: map[string]config.SubgraphOverridesConfiguration{
				"some-subgraph": {
					RoutingURL:                       "http://localhost:8080",
					SubscriptionURL:                  "http://localhost:8080/ws",
					SubscriptionProtocol:             "ws",
					SubscriptionWebsocketSubprotocol: "graphql-ws",
				},
			},
		}),
	}
	router, err := NewRouter(t.Context(), options...)
	assert.Nil(t, err)

	routerConfig := &nodev1.RouterConfig{
		EngineConfig: &nodev1.EngineConfiguration{
			DatasourceConfigurations: []*nodev1.DataSourceConfiguration{
				{
					Id: "some-subgraph",
					CustomGraphql: &nodev1.DataSourceCustom_GraphQL{
						Fetch: &nodev1.FetchConfiguration{
							Url: &nodev1.ConfigurationVariable{
								StaticVariableContent: "http://localhost:8000",
							},
						},
						Subscription: &nodev1.GraphQLSubscriptionConfiguration{
							Enabled: true,
							Url: &nodev1.ConfigurationVariable{
								StaticVariableContent: "http://localhost:8000/ws",
							},
							Protocol:             common.GraphQLSubscriptionProtocol_GRAPHQL_SUBSCRIPTION_PROTOCOL_SSE.Enum(),
							WebsocketSubprotocol: common.GraphQLWebsocketSubprotocol_GRAPHQL_WEBSOCKET_SUBPROTOCOL_AUTO.Enum(),
						},
					},
				},
			},
		},
		Subgraphs: []*nodev1.Subgraph{
			{
				Id:         "some-subgraph",
				Name:       "some-subgraph",
				RoutingUrl: "http://localhost:8000",
			},
		},
	}

	subgraphs, err := configureSubgraphOverwrites(
		routerConfig.EngineConfig,
		routerConfig.Subgraphs,
		router.overrideRoutingURLConfiguration,
		router.overrides,
		false,
	)
	assert.Nil(t, err)

	parsedURL, err := url.Parse("http://localhost:8080")
	assert.Nil(t, err)

	assert.Equal(t, "http://localhost:8080", routerConfig.Subgraphs[0].RoutingUrl)
	assert.Equal(t, "http://localhost:8080", routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Fetch.Url.StaticVariableContent)
	assert.Equal(t, "http://localhost:8080/ws", routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Subscription.Url.StaticVariableContent)
	assert.Equal(t, common.GraphQLSubscriptionProtocol_GRAPHQL_SUBSCRIPTION_PROTOCOL_WS.Enum(), routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Subscription.Protocol)
	assert.Equal(t, common.GraphQLWebsocketSubprotocol_GRAPHQL_WEBSOCKET_SUBPROTOCOL_WS.Enum(), routerConfig.EngineConfig.DatasourceConfigurations[0].CustomGraphql.Subscription.WebsocketSubprotocol)
	assert.Equal(t, parsedURL, subgraphs[0].Url)
}

func TestTrafficShapingRules(t *testing.T) {
	t.Run("loads defaults correctly when empty", func(t *testing.T) {
		config := config.TrafficShapingRules{
			All: config.GlobalSubgraphRequestRule{},
		}

		defaults := DefaultTransportRequestOptions()

		options := []Option{
			WithSubgraphTransportOptions(NewSubgraphTransportOptions(config)),
		}
		router, err := NewRouter(t.Context(), options...)
		assert.Nil(t, err)

		// Assert that configs are properly loaded from defaults when empty
		assert.Equal(t, defaults.RequestTimeout, router.subgraphTransportOptions.RequestTimeout)
		assert.Equal(t, defaults.TLSHandshakeTimeout, router.subgraphTransportOptions.TLSHandshakeTimeout)
		assert.Equal(t, defaults.ResponseHeaderTimeout, router.subgraphTransportOptions.ResponseHeaderTimeout)
		assert.Equal(t, defaults.ExpectContinueTimeout, router.subgraphTransportOptions.ExpectContinueTimeout)
		assert.Equal(t, defaults.KeepAliveProbeInterval, router.subgraphTransportOptions.KeepAliveProbeInterval)
		assert.Equal(t, defaults.KeepAliveIdleTimeout, router.subgraphTransportOptions.KeepAliveIdleTimeout)
		assert.Equal(t, defaults.DialTimeout, router.subgraphTransportOptions.DialTimeout)
		assert.Equal(t, defaults.MaxConnsPerHost, router.subgraphTransportOptions.MaxConnsPerHost)
		assert.Equal(t, defaults.MaxIdleConns, router.subgraphTransportOptions.MaxIdleConns)
		assert.Equal(t, defaults.MaxIdleConnsPerHost, router.subgraphTransportOptions.MaxIdleConnsPerHost)
	})

	t.Run("loads set values over defaults when populated", func(t *testing.T) {
		allRequestTimeout := 60 * time.Second
		allTLSHandshakeTimeout := 10 * time.Second
		allResponseHeaderTimeout := 0 * time.Second
		allExpectContinueTimeout := 0 * time.Second
		allKeepAliveProbeInterval := 30 * time.Second
		allKeepAliveIdleTimeout := 90 * time.Second
		allDialTimeout := 30 * time.Second
		allMaxConnsPerHost := 100
		allMaxIdleConns := 1024
		allMaxIdleConnsPerHost := 20

		config := config.TrafficShapingRules{
			All: config.GlobalSubgraphRequestRule{
				RequestTimeout:         &allRequestTimeout,
				TLSHandshakeTimeout:    &allTLSHandshakeTimeout,
				ResponseHeaderTimeout:  &allResponseHeaderTimeout,
				ExpectContinueTimeout:  &allExpectContinueTimeout,
				KeepAliveProbeInterval: &allKeepAliveProbeInterval,
				KeepAliveIdleTimeout:   &allKeepAliveIdleTimeout,
				DialTimeout:            &allDialTimeout,
				MaxConnsPerHost:        &allMaxConnsPerHost,
				MaxIdleConns:           &allMaxIdleConns,
				MaxIdleConnsPerHost:    &allMaxIdleConnsPerHost,
			},
		}

		options := []Option{
			WithSubgraphTransportOptions(NewSubgraphTransportOptions(config)),
		}

		router, err := NewRouter(t.Context(), options...)
		assert.Nil(t, err)

		// Assert that configs are properly loaded over defaults when populated
		assert.Equal(t, allRequestTimeout, router.subgraphTransportOptions.RequestTimeout)
		assert.Equal(t, allDialTimeout, router.subgraphTransportOptions.DialTimeout)
		assert.Equal(t, allMaxConnsPerHost, router.subgraphTransportOptions.MaxConnsPerHost)
		assert.Equal(t, allTLSHandshakeTimeout, router.subgraphTransportOptions.TLSHandshakeTimeout)
		assert.Equal(t, allResponseHeaderTimeout, router.subgraphTransportOptions.ResponseHeaderTimeout)
		assert.Equal(t, allExpectContinueTimeout, router.subgraphTransportOptions.ExpectContinueTimeout)
		assert.Equal(t, allKeepAliveProbeInterval, router.subgraphTransportOptions.KeepAliveProbeInterval)
		assert.Equal(t, allKeepAliveIdleTimeout, router.subgraphTransportOptions.KeepAliveIdleTimeout)
		assert.Equal(t, allMaxIdleConns, router.subgraphTransportOptions.MaxIdleConns)
		assert.Equal(t, allMaxIdleConnsPerHost, router.subgraphTransportOptions.MaxIdleConnsPerHost)
	})

	t.Run("falls through to defaults when partially populated", func(t *testing.T) {
		allRequestTimeout := 60 * time.Second

		config := config.TrafficShapingRules{
			All: config.GlobalSubgraphRequestRule{
				RequestTimeout: &allRequestTimeout,
			},
		}

		defaults := DefaultTransportRequestOptions()

		options := []Option{
			WithSubgraphTransportOptions(NewSubgraphTransportOptions(config)),
		}
		router, err := NewRouter(t.Context(), options...)
		assert.Nil(t, err)

		// Loads the populated value
		assert.Equal(t, allRequestTimeout, router.subgraphTransportOptions.RequestTimeout)

		// Falls through to defaults when not set
		assert.Equal(t, defaults.TLSHandshakeTimeout, router.subgraphTransportOptions.TLSHandshakeTimeout)
		assert.Equal(t, defaults.ResponseHeaderTimeout, router.subgraphTransportOptions.ResponseHeaderTimeout)
		assert.Equal(t, defaults.ExpectContinueTimeout, router.subgraphTransportOptions.ExpectContinueTimeout)
		assert.Equal(t, defaults.KeepAliveProbeInterval, router.subgraphTransportOptions.KeepAliveProbeInterval)
		assert.Equal(t, defaults.KeepAliveIdleTimeout, router.subgraphTransportOptions.KeepAliveIdleTimeout)
		assert.Equal(t, defaults.DialTimeout, router.subgraphTransportOptions.DialTimeout)
		assert.Equal(t, defaults.MaxConnsPerHost, router.subgraphTransportOptions.MaxConnsPerHost)
		assert.Equal(t, defaults.MaxIdleConns, router.subgraphTransportOptions.MaxIdleConns)
		assert.Equal(t, defaults.MaxIdleConnsPerHost, router.subgraphTransportOptions.MaxIdleConnsPerHost)
	})

	t.Run("loads subgraph specific options with fallback to all and defaults", func(t *testing.T) {
		allRequestTimeout := 10 * time.Second
		allDialTimeout := 0 * time.Second
		allMaxConnsPerHost := 1024

		subgraphRequestTimeout := 15 * time.Second
		subgraphDialTimeout := 0 * time.Second

		defaults := DefaultTransportRequestOptions()

		config := config.TrafficShapingRules{
			All: config.GlobalSubgraphRequestRule{
				RequestTimeout:  &allRequestTimeout,
				DialTimeout:     &allDialTimeout,
				MaxConnsPerHost: &allMaxConnsPerHost,
			},
			Subgraphs: map[string]config.GlobalSubgraphRequestRule{
				"some-subgraph": {
					RequestTimeout: &subgraphRequestTimeout,
					DialTimeout:    &subgraphDialTimeout,
				},
			},
		}

		options := []Option{
			WithSubgraphTransportOptions(NewSubgraphTransportOptions(config)),
		}
		router, err := NewRouter(t.Context(), options...)
		assert.Nil(t, err)

		// Assert that configs are loaded for real, zero and absent values.
		assert.Equal(t, allRequestTimeout, router.subgraphTransportOptions.RequestTimeout)
		assert.Equal(t, allDialTimeout, router.subgraphTransportOptions.DialTimeout)
		assert.Equal(t, allMaxConnsPerHost, router.subgraphTransportOptions.MaxConnsPerHost)
		assert.Equal(t, defaults.MaxIdleConns, router.subgraphTransportOptions.MaxIdleConns)

		subgraphRequestOptions := router.subgraphTransportOptions.SubgraphMap["some-subgraph"]

		// Subgraph specific configurations
		assert.Equal(t, subgraphRequestTimeout, subgraphRequestOptions.RequestTimeout)
		assert.Equal(t, subgraphDialTimeout, subgraphRequestOptions.DialTimeout)

		// Inherit from `all`
		assert.Equal(t, allMaxConnsPerHost, subgraphRequestOptions.MaxConnsPerHost)

		// Inherit from global defaults
		assert.Equal(t, defaults.MaxIdleConns, subgraphRequestOptions.MaxIdleConns)
	})
}

// Confirms that defaults and fallthrough works properly
func TestNewTransportRequestOptions(t *testing.T) {
	defaults := DefaultTransportRequestOptions()

	subgraphRequestTimeout := 10 * time.Second
	subgraphDialTimeout := 0 * time.Second
	subgraphConfig := config.GlobalSubgraphRequestRule{
		RequestTimeout: &subgraphRequestTimeout,
		DialTimeout:    &subgraphDialTimeout,
	}

	// Test that the defaults are set properly
	transportCfg := NewTransportRequestOptions(subgraphConfig, nil)

	// The two set values are preserved, including the manually specified zero
	assert.Equal(t, subgraphRequestTimeout, transportCfg.RequestTimeout)
	assert.Equal(t, subgraphDialTimeout, transportCfg.DialTimeout)

	// The rest of the values are set to the defaults
	assert.Equal(t, defaults.MaxIdleConns, transportCfg.MaxIdleConns)
	assert.Equal(t, defaults.MaxIdleConnsPerHost, transportCfg.MaxIdleConnsPerHost)
}

func TestApplyCosmoCloudTraceSamplingLimit(t *testing.T) {
	t.Parallel()

	core, logs := observer.New(zap.WarnLevel)
	traceConfig := &rtrace.Config{
		Sampler: 1,
		Exporters: []*rtrace.ExporterConfig{
			{Endpoint: "https://otel-collector.example.com"},
			{Endpoint: otelconfig.DefaultEndpoint()},
			{Endpoint: otelconfig.DefaultEndpoint(), Exporter: otelconfig.ExporterOTLPGRPC},
			{Endpoint: otelconfig.DefaultEndpoint(), SamplingRate: new(0.05)},
			{Endpoint: otelconfig.DefaultEndpoint(), Disabled: true},
		},
	}
	applyCosmoCloudTraceSamplingLimit(zap.New(core), traceConfig, 0.1)

	assert.Equal(t, 1.0, traceConfig.Sampler)
	assert.Nil(t, traceConfig.Exporters[0].SamplingRate)
	assert.Nil(t, traceConfig.Exporters[4].SamplingRate)
	// Every Cosmo Cloud exporter above the limit is lowered to it, and lower rates are kept.
	for i, want := range map[int]float64{1: 0.1, 2: 0.1, 3: 0.05} {
		require.NotNil(t, traceConfig.Exporters[i].SamplingRate)
		assert.Equal(t, want, *traceConfig.Exporters[i].SamplingRate)
	}
	assert.Equal(t, 2, logs.Len())

	// With a global rate below the limit, the exporter rate is still lowered for the traces sampled
	// upstream, without a warning.
	traceConfig = &rtrace.Config{
		Sampler:   0.05,
		Exporters: []*rtrace.ExporterConfig{{Endpoint: otelconfig.DefaultEndpoint()}},
	}
	applyCosmoCloudTraceSamplingLimit(zap.New(core), traceConfig, 0.1)

	require.NotNil(t, traceConfig.Exporters[0].SamplingRate)
	assert.Equal(t, 0.1, *traceConfig.Exporters[0].SamplingRate)
	assert.Equal(t, 2, logs.Len())
}
