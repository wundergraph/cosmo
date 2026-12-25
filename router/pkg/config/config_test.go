package config

import (
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"go.uber.org/zap/zapcore"

	"github.com/caarlos0/env/v11"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"github.com/sebdah/goldie/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

func TestTokenNotRequiredWhenPassingStaticConfig(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
`)
	_, err := LoadConfig([]string{f})

	require.NoError(t, err)
}

func TestDrainPeriod(t *testing.T) {
	t.Parallel()

	t.Run("unset drain period is derived from shutdown delay and grace period", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
shutdown_delay: 60s
grace_period: 20s
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Nil(t, cfg.Config.DrainPeriod)
		require.Equal(t, 40*time.Second, cfg.Config.EffectiveDrainPeriod())
	})

	t.Run("explicit zero disables the drain", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
drain_period: 0s
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.NotNil(t, cfg.Config.DrainPeriod)
		require.Zero(t, cfg.Config.EffectiveDrainPeriod())
	})

	t.Run("explicit drain period that fits the shutdown delay", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
shutdown_delay: 60s
grace_period: 30s
drain_period: 10s
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, 10*time.Second, cfg.Config.EffectiveDrainPeriod())
	})

	t.Run("explicit drain period that exceeds the shutdown delay", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
shutdown_delay: 60s
grace_period: 30s
drain_period: 31s
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "drain_period (31s) + grace_period (30s) must not exceed shutdown_delay (1m0s)")
	})

	t.Run("grace period at or above the shutdown delay leaves no drain", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
shutdown_delay: 15s
grace_period: 30s
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Zero(t, cfg.Config.EffectiveDrainPeriod())
	})
}

func TestDrainPeriodFromEnv(t *testing.T) {
	t.Setenv("DRAIN_PERIOD", "5s")

	f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
`)
	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)
	require.Equal(t, 5*time.Second, cfg.Config.EffectiveDrainPeriod())
}

func TestGraphQLOverHTTPStatusCodesFromEnv(t *testing.T) {
	f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
`)

	t.Run("loads a valid value", func(t *testing.T) {
		t.Setenv("GRAPHQL_OVER_HTTP_STATUS_CODES", "September2026")

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, GraphQLOverHTTPStatusCodesSeptember2026, cfg.Config.GraphQLOverHTTP.StatusCodes)
	})

	t.Run("falls back to legacy for an empty value", func(t *testing.T) {
		t.Setenv("GRAPHQL_OVER_HTTP_STATUS_CODES", "")

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, GraphQLOverHTTPStatusCodesLegacy, cfg.Config.GraphQLOverHTTP.StatusCodes)
	})

	t.Run("fails for an invalid value", func(t *testing.T) {
		t.Setenv("GRAPHQL_OVER_HTTP_STATUS_CODES", "september2026")

		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, `graphql_over_http.status_codes must be "legacy" or "September2026", got "september2026"`)
	})
}

func TestRouterTrafficTimeouts(t *testing.T) {
	t.Run("defaults keep the 60s read timeout", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, 60*time.Second, cfg.Config.TrafficShaping.Router.RequestReadTimeout)
		require.Zero(t, cfg.Config.TrafficShaping.Router.RequestHeaderReadTimeout)
		require.Zero(t, cfg.Config.TrafficShaping.Router.IdleTimeout)
		require.Zero(t, cfg.Config.TrafficShaping.Router.WriteTimeout)
	})

	t.Run("from yaml", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"

traffic_shaping:
  router:
    request_read_timeout: 30s
    request_header_read_timeout: 5s
    idle_timeout: 2m
    write_timeout: 3m
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, 30*time.Second, cfg.Config.TrafficShaping.Router.RequestReadTimeout)
		require.Equal(t, 5*time.Second, cfg.Config.TrafficShaping.Router.RequestHeaderReadTimeout)
		require.Equal(t, 2*time.Minute, cfg.Config.TrafficShaping.Router.IdleTimeout)
		require.Equal(t, 3*time.Minute, cfg.Config.TrafficShaping.Router.WriteTimeout)
	})

	t.Run("read timeout below minimum is rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"

traffic_shaping:
  router:
    request_read_timeout: 0s
`)
		_, err := LoadConfig([]string{f})
		var js *jsonschema.ValidationError
		require.ErrorAs(t, err, &js)
		require.Equal(t, "at '/traffic_shaping/router/request_read_timeout': duration must be greater or equal than 1s", js.Causes[0].Error())
	})
}

func TestRouterTrafficTimeoutsFromEnv(t *testing.T) {
	t.Setenv("TRAFFIC_SHAPING_ROUTER_REQUEST_READ_TIMEOUT", "20s")
	t.Setenv("TRAFFIC_SHAPING_ROUTER_REQUEST_HEADER_READ_TIMEOUT", "3s")
	t.Setenv("TRAFFIC_SHAPING_ROUTER_IDLE_TIMEOUT", "45s")
	t.Setenv("TRAFFIC_SHAPING_ROUTER_WRITE_TIMEOUT", "50s")

	f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
`)
	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)
	require.Equal(t, 20*time.Second, cfg.Config.TrafficShaping.Router.RequestReadTimeout)
	require.Equal(t, 3*time.Second, cfg.Config.TrafficShaping.Router.RequestHeaderReadTimeout)
	require.Equal(t, 45*time.Second, cfg.Config.TrafficShaping.Router.IdleTimeout)
	require.Equal(t, 50*time.Second, cfg.Config.TrafficShaping.Router.WriteTimeout)
}

// Environment variables don't go through the JSON schema validation, so negative durations are
// loaded as-is. The HTTP server guards against them, see TestNewServer_NegativeTimeoutsFromEnv in
// router/core.
func TestRouterTrafficTimeoutsFromEnvAreNotValidated(t *testing.T) {
	t.Setenv("TRAFFIC_SHAPING_ROUTER_REQUEST_READ_TIMEOUT", "-1s")
	t.Setenv("TRAFFIC_SHAPING_ROUTER_REQUEST_HEADER_READ_TIMEOUT", "-1s")
	t.Setenv("TRAFFIC_SHAPING_ROUTER_IDLE_TIMEOUT", "-1s")
	t.Setenv("TRAFFIC_SHAPING_ROUTER_WRITE_TIMEOUT", "-1s")

	f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
`)
	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)
	require.Equal(t, -time.Second, cfg.Config.TrafficShaping.Router.RequestReadTimeout)
	require.Equal(t, -time.Second, cfg.Config.TrafficShaping.Router.RequestHeaderReadTimeout)
	require.Equal(t, -time.Second, cfg.Config.TrafficShaping.Router.IdleTimeout)
	require.Equal(t, -time.Second, cfg.Config.TrafficShaping.Router.WriteTimeout)
}

func TestCustomBytesExtension(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
# yaml-language-server: $schema=../config.schema.json

version: "1"

graph:
  token: "token"

traffic_shaping:
  router:
    max_request_body_size: 1KB
`)
	_, err := LoadConfig([]string{f})

	var js *jsonschema.ValidationError
	require.ErrorAs(t, err, &js)

	require.Equal(t, []string{"traffic_shaping", "router", "max_request_body_size"}, js.Causes[0].InstanceLocation)
	require.Equal(t, "at '/traffic_shaping/router/max_request_body_size': bytes must be greater or equal than 1.0 MB", js.Causes[0].Error())
}

func TestVariableExpansion(t *testing.T) {
	t.Setenv("TEST_POLL_INTERVAL", "20s")

	f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

poll_interval: "${TEST_POLL_INTERVAL}"
`)

	cfg, err := LoadConfig([]string{f})

	require.NoError(t, err)

	require.Equal(t, time.Second*20, cfg.Config.PollInterval)
}

func TestLoadLogServiceNameFromEnv(t *testing.T) {
	t.Setenv("LOG_SERVICE_NAME", "my-custom-service")

	f := createTempFileFromFixture(t, `
version: "1"
`)

	cfg, err := LoadConfig([]string{f})

	require.NoError(t, err)

	require.Equal(t, "my-custom-service", cfg.Config.LogServiceName)
}

func TestLoadWatchCfgFromEnvars(t *testing.T) {
	t.Setenv("WATCH_CONFIG_ENABLED", "true")
	t.Setenv("WATCH_CONFIG_INTERVAL", "30s")
	t.Setenv("WATCH_CONFIG_STARTUP_DELAY_ENABLED", "true")
	t.Setenv("WATCH_CONFIG_STARTUP_DELAY_MAXIMUM", "20s")

	f := createTempFileFromFixture(t, `
version: "1"
`)

	cfg, err := LoadConfig([]string{f})

	require.NoError(t, err)

	require.True(t, cfg.Config.WatchConfig.Enabled)
	require.True(t, cfg.Config.WatchConfig.StartupDelay.Enabled)
	require.Equal(t, time.Second*30, cfg.Config.WatchConfig.Interval)
	require.Equal(t, time.Second*20, cfg.Config.WatchConfig.StartupDelay.Maximum)
}

func TestConfigHasPrecedence(t *testing.T) {
	t.Setenv("POLL_INTERVAL", "22s")

	f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

poll_interval: 11s
`)

	cfg, err := LoadConfig([]string{f})

	require.NoError(t, err)

	require.Equal(t, time.Second*11, cfg.Config.PollInterval)
}

func TestEntityReuseConfig(t *testing.T) {
	const base = `
version: "1"
router_config_path: "config.json"
`
	for _, tc := range []struct {
		name string
		yaml string
		env  string
		want bool
	}{
		{name: "entity reuse is enabled by default", want: true},
		{name: "YAML disables entity reuse", yaml: "engine:\n  enable_entity_reuse: false"},
		{name: "the environment variable disables entity reuse", env: "false"},
		{name: "YAML can enable entity reuse disabled by the environment", yaml: "engine:\n  enable_entity_reuse: true", env: "false", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ENGINE_ENABLE_ENTITY_REUSE", tc.env)
			f := createTempFileFromFixture(t, base+tc.yaml)
			cfg, err := LoadConfig([]string{f})
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.Config.EngineExecutionConfiguration.EnableEntityReuse)
		})
	}
}

func TestForceUnauthenticatedRequestTracingConfigLoading(t *testing.T) {
	t.Run("defaults to false", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.False(t, cfg.Config.EngineExecutionConfiguration.ForceUnauthenticatedRequestTracing)
	})

	t.Run("can be enabled from yaml", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

engine:
  force_unauthenticated_request_tracing: true
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.True(t, cfg.Config.EngineExecutionConfiguration.ForceUnauthenticatedRequestTracing)
	})

	t.Run("yaml value takes precedence over env", func(t *testing.T) {
		t.Setenv("ENGINE_FORCE_UNAUTHENTICATED_REQUEST_TRACING", "false")

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

engine:
  force_unauthenticated_request_tracing: true
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.True(t, cfg.Config.EngineExecutionConfiguration.ForceUnauthenticatedRequestTracing)
	})
}

func TestMetricAttributeExpressionConfigLoading(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

telemetry:
  metrics:
    attributes:
      - key: "cache"
        value_from:
          expression: "subgraph.response.cache.status"
`)

	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)
	require.Len(t, cfg.Config.Telemetry.Metrics.Attributes, 1)
	attr := cfg.Config.Telemetry.Metrics.Attributes[0]
	require.Equal(t, "subgraph.response.cache.status", attr.ValueFrom.Expression)
}

func TestEventsSkipUnavailableProvidersConfigLoading(t *testing.T) {
	t.Run("defaults to true", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.True(t, cfg.Config.Events.SkipUnavailableProviders)
	})

	t.Run("can be disabled from yaml", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

events:
  skip_unavailable_providers: false
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.False(t, cfg.Config.Events.SkipUnavailableProviders)
	})

	t.Run("can be disabled from env", func(t *testing.T) {
		t.Setenv("EVENTS_SKIP_UNAVAILABLE_PROVIDERS", "false")

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.False(t, cfg.Config.Events.SkipUnavailableProviders)
	})
}

func TestEventsCursorResumeConfigLoading(t *testing.T) {
	t.Parallel()

	const secret32 = "0123456789abcdef0123456789abcdef"

	load := func(t *testing.T, cursorResume string) (*LoadResult, error) {
		t.Helper()

		content := `
version: "1"

graph:
  token: "token"
`
		if cursorResume != "" {
			content += `
events:
  delivery_guarantees:
    cursor_resume:
` + cursorResume
		}
		return LoadConfig([]string{createTempFileFromFixture(t, content)})
	}

	t.Run("valid", func(t *testing.T) {
		t.Parallel()

		t.Run("omitted block applies the defaults and has no keys", func(t *testing.T) {
			t.Parallel()

			res, err := load(t, "")
			require.NoError(t, err)

			cursorResume := res.Config.Events.DeliveryGuarantees.CursorResume
			require.Equal(t, "sub", cursorResume.IdentityClaim)
			require.Equal(t, 3*time.Hour, cursorResume.MaxResumeWindow)
			require.Empty(t, cursorResume.Keys)
		})

		t.Run("minimal key", func(t *testing.T) {
			t.Parallel()

			res, err := load(t, `
      keys:
        - id: 1
          secret: "`+secret32+`"
`)
			require.NoError(t, err)

			keys := res.Config.Events.DeliveryGuarantees.CursorResume.Keys
			require.Len(t, keys, 1)
			require.Equal(t, uint8(1), keys[0].ID)
			require.Equal(t, secret32, keys[0].Secret)
			require.True(t, keys[0].ExpiresAt.IsZero())
		})

		t.Run("expires_at as RFC 3339 timestamp", func(t *testing.T) {
			t.Parallel()

			cases := map[string]time.Time{
				"2026-12-31T00:00:00Z":      time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
				"2026-12-31T02:00:00+02:00": time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
			}
			for value, expected := range cases {
				t.Run(value, func(t *testing.T) {
					t.Parallel()

					res, err := load(t, `
      keys:
        - id: 1
          secret: "`+secret32+`"
          expires_at: `+value+`
`)
					require.NoError(t, err)

					keys := res.Config.Events.DeliveryGuarantees.CursorResume.Keys
					require.Len(t, keys, 1)
					require.True(t, expected.Equal(keys[0].ExpiresAt), "expected %s, got %s", expected, keys[0].ExpiresAt)
				})
			}
		})

		t.Run("multiple keys keep their order", func(t *testing.T) {
			t.Parallel()

			res, err := load(t, `
      keys:
        - id: 2
          secret: "`+secret32+`"
        - id: 1
          secret: "another-`+secret32+`"
`)
			require.NoError(t, err)

			keys := res.Config.Events.DeliveryGuarantees.CursorResume.Keys
			require.Len(t, keys, 2)
			require.Equal(t, uint8(2), keys[0].ID)
			require.Equal(t, secret32, keys[0].Secret)
			require.Equal(t, uint8(1), keys[1].ID)
			require.Equal(t, "another-"+secret32, keys[1].Secret)
		})

		t.Run("custom identity_claim", func(t *testing.T) {
			t.Parallel()

			res, err := load(t, `
      identity_claim: "https://example.com/user_id"
`)
			require.NoError(t, err)
			require.Equal(t, "https://example.com/user_id", res.Config.Events.DeliveryGuarantees.CursorResume.IdentityClaim)
		})
	})

	t.Run("invalid", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name         string
			cursorResume string
			errContains  string
		}{
			{
				name: "key without id",
				cursorResume: `
      keys:
        - secret: "` + secret32 + `"
`,
				errContains: "missing property 'id'",
			},
			{
				name: "key without secret",
				cursorResume: `
      keys:
        - id: 1
`,
				errContains: "missing property 'secret'",
			},
			{
				name: "key id below 0",
				cursorResume: `
      keys:
        - id: -1
          secret: "` + secret32 + `"
`,
				errContains: "cannot unmarshal -1 into Go value of type uint8",
			},
			{
				name: "key id above 255",
				cursorResume: `
      keys:
        - id: 256
          secret: "` + secret32 + `"
`,
				errContains: "cannot unmarshal 256 into Go value of type uint8",
			},
			{
				name: "secret one character short of 32",
				cursorResume: `
      keys:
        - id: 1
          secret: "` + secret32[:31] + `"
`,
				errContains: "/keys/0/secret': minLength: got 31, want 32",
			},
			{
				name: "empty secret",
				cursorResume: `
      keys:
        - id: 1
          secret: ""
`,
				errContains: "/keys/0/secret': minLength: got 0, want 32",
			},
			{
				name: "empty identity_claim",
				cursorResume: `
      identity_claim: ""
`,
				errContains: "/cursor_resume/identity_claim': minLength: got 0, want 1",
			},
			{
				name: "expires_at date without time",
				cursorResume: `
      keys:
        - id: 1
          secret: "` + secret32 + `"
          expires_at: "2026-12-31"
`,
				errContains: "/keys/0/expires_at': '2026-12-31' is not valid date-time",
			},
			{
				name: "expires_at in a non RFC 3339 format",
				cursorResume: `
      keys:
        - id: 1
          secret: "` + secret32 + `"
          expires_at: "31.12.2026"
`,
				errContains: "/keys/0/expires_at': '31.12.2026' is not valid date-time",
			},
			{
				name: "expires_at is not a timestamp",
				cursorResume: `
      keys:
        - id: 1
          secret: "` + secret32 + `"
          expires_at: "tomorrow"
`,
				errContains: "/keys/0/expires_at': 'tomorrow' is not valid date-time",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				_, err := load(t, tc.cursorResume)
				require.Error(t, err)
				require.ErrorContains(t, err, tc.errContains)
			})
		}
	})
}

// Confirms https://github.com/caarlos0/env/issues/354 is fixed
func TestConfigSlicesHaveDefaults(t *testing.T) {
	t.Parallel()

	type TestMetricsOTLPExporter struct {
		Value       string
		Exporter    string `envDefault:"http"`
		Temporality string `envDefault:"cumulative"`
	}

	type TestMetricsOTLP struct {
		RouterRuntime bool `envDefault:"true" env:"METRICS_OTLP_ROUTER_RUNTIME"`
		Exporters     []TestMetricsOTLPExporter
	}

	config := TestMetricsOTLP{
		Exporters: []TestMetricsOTLPExporter{
			{Value: "A"},
		},
	}

	require.NoError(t, env.Parse(&config))

	require.Equal(t, "A", config.Exporters[0].Value)
	require.Equal(t, "http", config.Exporters[0].Exporter)
	require.Equal(t, "cumulative", config.Exporters[0].Temporality)
}

func TestErrorWhenConfigNotExists(t *testing.T) {
	t.Parallel()

	_, err := LoadConfig([]string{"./fixtures/not_exists.yaml"})

	require.Error(t, err)
	require.ErrorContains(t, err, "could not read custom config file ./fixtures/not_exists.yaml: open ./fixtures/not_exists.yaml: no such file or directory")
}

func TestConfigIsOptional(t *testing.T) {
	t.Setenv("GRAPH_API_TOKEN", "XXX")

	// DefaultConfigPath will not exist for this test, so we expect
	// LoadConfig to load default values.
	result, err := LoadConfig([]string{DefaultConfigPath})

	require.NoError(t, err)
	require.True(t, result.DefaultLoaded)
}

func TestRegexDecoding(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: '1'

graph:
  token: "mytoken"

telemetry:
  metrics:
    prometheus:
      # Interpreted as RegEx
      exclude_metrics: []
      exclude_metric_labels: []
`)

	cfg, err := LoadConfig([]string{f})

	require.NoError(t, err)
	require.Empty(t, cfg.Config.Telemetry.Metrics.Prometheus.ExcludeMetrics)
	require.Empty(t, cfg.Config.Telemetry.Metrics.Prometheus.ExcludeMetricLabels)

	f = createTempFileFromFixture(t, `
version: '1'

graph:
  token: "mytoken"

telemetry:
  metrics:
    prometheus:
      # Interpreted as RegEx
      exclude_metrics: ["^go_.*", "^process_.*"]
      exclude_metric_labels: ["^instance"]
`)

	cfg, err = LoadConfig([]string{f})

	require.NoError(t, err)
	require.Len(t, cfg.Config.Telemetry.Metrics.Prometheus.ExcludeMetrics, 2)
	require.Len(t, cfg.Config.Telemetry.Metrics.Prometheus.ExcludeMetricLabels, 1)
	require.Equal(t, RegExArray{regexp.MustCompile("^go_.*"), regexp.MustCompile("^process_.*")}, cfg.Config.Telemetry.Metrics.Prometheus.ExcludeMetrics)
	require.Equal(t, RegExArray{regexp.MustCompile("^instance")}, cfg.Config.Telemetry.Metrics.Prometheus.ExcludeMetricLabels)
}

func TestLogExporterIncludeExcludeMetricsMutuallyExclusive(t *testing.T) {
	t.Parallel()

	t.Run("only exclude_metrics is valid", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: '1'

telemetry:
  metrics:
    otlp:
      log_exporter:
        enabled: true
        exclude_metrics: ["^runtime_.*"]
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("only include_metrics is valid", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: '1'

telemetry:
  metrics:
    otlp:
      log_exporter:
        enabled: true
        include_metrics: ["^router_http_.*"]
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("both include_metrics and exclude_metrics is rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: '1'

telemetry:
  metrics:
    otlp:
      log_exporter:
        enabled: true
        exclude_metrics: ["^runtime_.*"]
        include_metrics: ["^router_http_.*"]
`)
		_, err := LoadConfig([]string{f})
		require.Error(t, err)
		require.ErrorContains(t, err, "log_exporter")
	})
}

func TestRemoveHeaderRuleNamedMatchingMutuallyExclusive(t *testing.T) {
	t.Parallel()

	t.Run("only named is valid", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: '1'

headers:
  all:
    request:
      - op: 'remove'
        named: 'X-Internal-Token'
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("only matching is valid", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: '1'

headers:
  subgraphs:
    products:
      request:
        - op: 'remove'
          matching: '(?i)^X-Internal-.*'
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("both named and matching is rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: '1'

headers:
  all:
    request:
      - op: 'remove'
        named: 'X-Internal-Token'
        matching: '(?i)^X-Internal-.*'
`)
		_, err := LoadConfig([]string{f})
		require.Error(t, err)
		require.ErrorContains(t, err, "headers")
	})
}

func TestLogLevels(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		logLevel string
		expected zapcore.Level
	}{
		{
			name:     "debug level",
			logLevel: "debug",
			expected: zapcore.DebugLevel,
		},
		{
			name:     "info level",
			logLevel: "info",
			expected: zapcore.InfoLevel,
		},
		{
			name:     "warn level",
			logLevel: "warn",
			expected: zapcore.WarnLevel,
		},
		{
			name:     "error level",
			logLevel: "error",
			expected: zapcore.ErrorLevel,
		},
		{
			name:     "panic level",
			logLevel: "panic",
			expected: zapcore.PanicLevel,
		},
		{
			name:     "fatal level",
			logLevel: "fatal",
			expected: zapcore.FatalLevel,
		},
	}

	for _, tt := range tests {
		t.Run("parses "+tt.name, func(t *testing.T) {
			f := createTempFileFromFixture(t, fmt.Sprintf(`
version: "1"
log_level: %s
`, tt.logLevel))

			cfg, err := LoadConfig([]string{f})

			require.NoError(t, err)
			require.Equal(t, tt.expected, cfg.Config.LogLevel)
		})
	}
}

func TestCustomGoDurationExtension(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

telemetry:
  tracing:
    exporters:
      - endpoint: https://my-otel-collector.example.com
        export_timeout: 1s
`)

	_, err := LoadConfig([]string{f})

	var js *jsonschema.ValidationError
	require.ErrorAs(t, err, &js)

	require.Equal(t, []string{"telemetry", "tracing", "exporters", "0", "export_timeout"}, js.Causes[0].InstanceLocation)
	require.Equal(t, "at '/telemetry/tracing/exporters/0/export_timeout': duration must be greater or equal than 5s", js.Causes[0].Error())

	f = createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

telemetry:
  tracing:
    exporters:
      - endpoint: https://my-otel-collector.example.com
        export_timeout: 5m
`)

	_, err = LoadConfig([]string{f})

	require.ErrorAs(t, err, &js)

	require.Equal(t, []string{"telemetry", "tracing", "exporters", "0", "export_timeout"}, js.Causes[0].InstanceLocation)
	require.Equal(t, "at '/telemetry/tracing/exporters/0/export_timeout': duration must be less or equal than 2m0s", js.Causes[0].Error())
}

func TestTracingExporterSamplingRate(t *testing.T) {
	t.Parallel()

	for _, rate := range []string{"-0.1", "1.5"} {
		f := createTempFileFromFixture(t, `
version: "1"

router_config_path: "config.json"
telemetry:
  tracing:
    exporters:
      - endpoint: https://otel-collector.example.com
        sampling_rate: `+rate+`
`)
		_, err := LoadConfig([]string{f})
		assert.ErrorContains(t, err, "/telemetry/tracing/exporters/0/sampling_rate", rate)
	}
}

func TestLoadFullConfig(t *testing.T) {
	t.Parallel()

	cfg, err := LoadConfig([]string{"./fixtures/full.yaml"})
	require.NoError(t, err)

	g := goldie.New(
		t,
		goldie.WithFixtureDir("testdata"),
		goldie.WithNameSuffix(".json"),
		goldie.WithDiffEngine(goldie.ClassicDiff),
	)

	g.AssertJson(t, "config_full", cfg.Config)
}

func TestDefaults(t *testing.T) {
	// Set in the CI to false. We need to unset it to test the default values
	t.Setenv("ROUTER_REGISTRATION", "")

	f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"
`)

	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)

	g := goldie.New(
		t,
		goldie.WithFixtureDir("testdata"),
		goldie.WithNameSuffix(".json"),
		goldie.WithDiffEngine(goldie.ClassicDiff),
	)

	g.AssertJson(t, "config_defaults", cfg.Config)
}

func TestJWTOnErrorRejectsInvalidYAML(t *testing.T) {
	t.Parallel()
	cases := []string{"unknown", "42"}
	for _, value := range cases {
		t.Run(value, func(t *testing.T) {
			var cfg JWTAuthenticationConfiguration
			err := yaml.Unmarshal([]byte("on_error: "+value), &cfg)
			require.ErrorContains(t, err, "authentication.jwt.on_error")
		})
	}
}

func TestOverrides(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

overrides:
  subgraphs:
    some-subgraph:
      routing_url: http://router:3002/graphql
      subscription_url: http://router:3002/graphql/ws
      subscription_protocol: ws
      subscription_websocket_subprotocol: graphql-ws
`)
	_, err := LoadConfig([]string{f})
	require.NoError(t, err)
}

func TestOverridesWithWrongValue(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

overrides:
  subgraphs:
    some-subgraph:
      routing_url: a
      subscription_url: http://router:3002/graphql/ws
      subscription_protocol: ws
      subscription_websocket_subprotocol: graphql-ws
`)
	_, err := LoadConfig([]string{f})
	var js *jsonschema.ValidationError
	require.ErrorAs(t, err, &js)
	require.Equal(t, "at '/overrides/subgraphs/some-subgraph/routing_url': 'a' is not valid http-url: invalid URL", js.Causes[0].Error())
}

func TestValidPersistedOperations(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  s3:
    - id: "s3"
      endpoint: "localhost:10000"
      bucket: "cosmo"
      access_key: "Pj6opX3288YukriGCzIr"
      secret_key: "WNMg9X4fzMva18henO6XLX4qRHEArwYdT7Yt84w9"
      secure: false

persisted_operations:
  cache:
    size: 100MB
  storage:
    provider_id: s3
    object_prefix: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/operations/foo"
`)
	_, err := LoadConfig([]string{f})
	var js *jsonschema.ValidationError
	require.NoError(t, err, &js)

	f = createTempFileFromFixture(t, `
version: "1"

storage_providers:
  cdn:
    - url: https://cosmo-cdn.wundergraph.com
      id: cdn

persisted_operations:
  cache:
    size: 100MB
  storage:
    provider_id: cdn
    object_prefix: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/operations/foo"
`)
	_, err = LoadConfig([]string{f})
	js = &jsonschema.ValidationError{}
	require.NoError(t, err, &js)
}

func TestPersistedOperationsStorageWithoutObjectPrefix(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  s3:
    - id: "s3"
      endpoint: "localhost:10000"
      bucket: "cosmo"
      access_key: "Pj6opX3288YukriGCzIr"
      secret_key: "WNMg9X4fzMva18henO6XLX4qRHEArwYdT7Yt84w9"
      secure: false

persisted_operations:
  cache:
    size: 100MB
  storage:
    provider_id: s3
`)
	_, err := LoadConfig([]string{f})
	require.NoError(t, err)
}

func TestValidExecutionConfig(t *testing.T) {
	t.Parallel()

	t.Run("s3 storage config", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  s3:
    - id: "s3"
      endpoint: "localhost:10000"
      bucket: "cosmo"
      access_key: "Pj6opX3288YukriGCzIr"
      secret_key: "WNMg9X4fzMva18henO6XLX4qRHEArwYdT7Yt84w9"
      secure: false

execution_config:
  storage:
    provider_id: s3
    object_path: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/routerconfigs/latest.json"
`)
		_, err := LoadConfig([]string{f})
		var js *jsonschema.ValidationError
		require.NoError(t, err, &js)
	})

	t.Run("cdn storage config", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  cdn:
    - url: https://cosmo-cdn.wundergraph.com
      id: cdn

execution_config:
  storage:
    provider_id: cdn
    object_path: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/routerconfigs/latest.json"
`)
		_, err := LoadConfig([]string{f})
		js := &jsonschema.ValidationError{}
		require.NoError(t, err, &js)

	})

	t.Run("file config", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

execution_config:
  file:
    path: "latest.json"
    watch: true
    watch_interval: "1s"
`)
		_, err := LoadConfig([]string{f})
		js := &jsonschema.ValidationError{}
		require.NoError(t, err, &js)
	})

	t.Run("storage config with fallback storage", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  s3:
    - id: "s3"
      endpoint: "localhost:10000"
      bucket: "cosmo"
      access_key: "Pj6opX3288YukriGCzIr"
      secret_key: "WNMg9X4fzMva18henO6XLX4qRHEArwYdT7Yt84w9"
      secure: false
  cdn:
    - url: https://cosmo-cdn.wundergraph.com
      id: cdn

execution_config:
  storage:
    provider_id: cdn
    object_path: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/routerconfigs/latest.json"
  fallback_storage:
    enabled: true
    provider_id: s3
    object_path: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/routerconfigs/latest.json"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, "cdn", cfg.Config.ExecutionConfig.Storage.ProviderID)
		require.True(t, cfg.Config.ExecutionConfig.FallbackStorage.Enabled)
		require.Equal(t, "s3", cfg.Config.ExecutionConfig.FallbackStorage.ProviderID)
	})

	t.Run("cdn storage config without object_path", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  cdn:
    - url: https://cosmo-cdn.wundergraph.com
      id: cdn

execution_config:
  storage:
    provider_id: cdn
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, "cdn", cfg.Config.ExecutionConfig.Storage.ProviderID)
		require.Empty(t, cfg.Config.ExecutionConfig.Storage.ObjectPath)
	})

	t.Run("fallback storage without primary storage config", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  s3:
    - id: "s3"
      endpoint: "localhost:10000"
      bucket: "cosmo"
      access_key: "Pj6opX3288YukriGCzIr"
      secret_key: "WNMg9X4fzMva18henO6XLX4qRHEArwYdT7Yt84w9"
      secure: false

execution_config:
  fallback_storage:
    enabled: true
    provider_id: s3
    object_path: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/routerconfigs/latest.json"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Empty(t, cfg.Config.ExecutionConfig.Storage.ProviderID)
		require.True(t, cfg.Config.ExecutionConfig.FallbackStorage.Enabled)
		require.Equal(t, "s3", cfg.Config.ExecutionConfig.FallbackStorage.ProviderID)
	})
}

func TestS3StorageProviderFromEnv(t *testing.T) {
	// First S3 provider
	t.Setenv("STORAGE_PROVIDER_S3_0_ID", "s3-one")
	t.Setenv("STORAGE_PROVIDER_S3_0_ENDPOINT", "s3-one.example.com:9000")
	t.Setenv("STORAGE_PROVIDER_S3_0_BUCKET", "bucket-one")
	t.Setenv("STORAGE_PROVIDER_S3_0_ACCESS_KEY", "accessKey1")
	t.Setenv("STORAGE_PROVIDER_S3_0_SECRET_KEY", "secretKey1")
	t.Setenv("STORAGE_PROVIDER_S3_0_REGION", "us-east-1")
	t.Setenv("STORAGE_PROVIDER_S3_0_SECURE", "true")

	// Second S3 provider
	t.Setenv("STORAGE_PROVIDER_S3_1_ID", "s3-two")
	t.Setenv("STORAGE_PROVIDER_S3_1_ENDPOINT", "s3-two.example.com:9000")
	t.Setenv("STORAGE_PROVIDER_S3_1_BUCKET", "bucket-two")
	t.Setenv("STORAGE_PROVIDER_S3_1_ACCESS_KEY", "accessKey2")
	t.Setenv("STORAGE_PROVIDER_S3_1_SECRET_KEY", "secretKey2")
	t.Setenv("STORAGE_PROVIDER_S3_1_REGION", "eu-west-1")
	t.Setenv("STORAGE_PROVIDER_S3_1_SECURE", "false")

	f := createTempFileFromFixture(t, `
version: "1"
`)
	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)

	require.Len(t, cfg.Config.StorageProviders.S3, 2)

	s3One := cfg.Config.StorageProviders.S3[0]
	require.Equal(t, "s3-one", s3One.ID)
	require.Equal(t, "s3-one.example.com:9000", s3One.Endpoint)
	require.Equal(t, "bucket-one", s3One.Bucket)
	require.Equal(t, "accessKey1", s3One.AccessKey)
	require.Equal(t, "secretKey1", s3One.SecretKey)
	require.Equal(t, "us-east-1", s3One.Region)
	require.True(t, s3One.Secure)

	s3Two := cfg.Config.StorageProviders.S3[1]
	require.Equal(t, "s3-two", s3Two.ID)
	require.Equal(t, "s3-two.example.com:9000", s3Two.Endpoint)
	require.Equal(t, "bucket-two", s3Two.Bucket)
	require.Equal(t, "accessKey2", s3Two.AccessKey)
	require.Equal(t, "secretKey2", s3Two.SecretKey)
	require.Equal(t, "eu-west-1", s3Two.Region)
	require.False(t, s3Two.Secure)
}

func TestCDNStorageProviderFromEnv(t *testing.T) {
	t.Setenv("STORAGE_PROVIDER_CDN_0_ID", "cdn-one")
	t.Setenv("STORAGE_PROVIDER_CDN_0_URL", "https://cdn-one.example.com")

	t.Setenv("STORAGE_PROVIDER_CDN_1_ID", "cdn-two")
	t.Setenv("STORAGE_PROVIDER_CDN_1_URL", "https://cdn-two.example.com")

	f := createTempFileFromFixture(t, `
version: "1"
`)
	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)

	require.Len(t, cfg.Config.StorageProviders.CDN, 2)

	cdnOne := cfg.Config.StorageProviders.CDN[0]
	require.Equal(t, "cdn-one", cdnOne.ID)
	require.Equal(t, "https://cdn-one.example.com", cdnOne.URL)

	cdnTwo := cfg.Config.StorageProviders.CDN[1]
	require.Equal(t, "cdn-two", cdnTwo.ID)
	require.Equal(t, "https://cdn-two.example.com", cdnTwo.URL)
}

func TestRedisStorageProviderFromEnv(t *testing.T) {
	t.Setenv("STORAGE_PROVIDER_REDIS_0_ID", "redis-one")
	t.Setenv("STORAGE_PROVIDER_REDIS_0_URLS", "redis://localhost:6379,redis://localhost:6380")
	t.Setenv("STORAGE_PROVIDER_REDIS_0_CLUSTER_ENABLED", "true")

	t.Setenv("STORAGE_PROVIDER_REDIS_1_ID", "redis-two")
	t.Setenv("STORAGE_PROVIDER_REDIS_1_URLS", "redis://localhost:7379")
	t.Setenv("STORAGE_PROVIDER_REDIS_1_CLUSTER_ENABLED", "false")

	f := createTempFileFromFixture(t, `
version: "1"
`)
	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)

	require.Len(t, cfg.Config.StorageProviders.Redis, 2)

	redisOne := cfg.Config.StorageProviders.Redis[0]
	require.Equal(t, "redis-one", redisOne.ID)
	require.Equal(t, []string{"redis://localhost:6379", "redis://localhost:6380"}, redisOne.URLs)
	require.True(t, redisOne.ClusterEnabled)

	redisTwo := cfg.Config.StorageProviders.Redis[1]
	require.Equal(t, "redis-two", redisTwo.ID)
	require.Equal(t, []string{"redis://localhost:7379"}, redisTwo.URLs)
	require.False(t, redisTwo.ClusterEnabled)
}

func TestFileSystemStorageProviderFromEnv(t *testing.T) {
	t.Setenv("STORAGE_PROVIDER_FS_0_ID", "fs-one")
	t.Setenv("STORAGE_PROVIDER_FS_0_PATH", "/data/configs")

	t.Setenv("STORAGE_PROVIDER_FS_1_ID", "fs-two")
	t.Setenv("STORAGE_PROVIDER_FS_1_PATH", "/data/backups")

	f := createTempFileFromFixture(t, `
version: "1"
`)
	cfg, err := LoadConfig([]string{f})
	require.NoError(t, err)

	require.Len(t, cfg.Config.StorageProviders.FileSystem, 2)

	fsOne := cfg.Config.StorageProviders.FileSystem[0]
	require.Equal(t, "fs-one", fsOne.ID)
	require.Equal(t, "/data/configs", fsOne.Path)

	fsTwo := cfg.Config.StorageProviders.FileSystem[1]
	require.Equal(t, "fs-two", fsTwo.ID)
	require.Equal(t, "/data/backups", fsTwo.Path)
}

// schemaErrors returns the flat list of jsonschema validation errors as
// "keywordLocation instanceLocation: message" strings. Property lists are
// sorted because the validator emits them in map order.
func schemaErrors(t *testing.T, err error) []string {
	t.Helper()

	var js *jsonschema.ValidationError
	require.ErrorAs(t, err, &js)

	printer := message.NewPrinter(language.English)
	var out []string
	for _, u := range js.BasicOutput().Errors {
		if ap, ok := u.Error.Kind.(*kind.AdditionalProperties); ok {
			slices.Sort(ap.Properties)
		}
		out = append(out, fmt.Sprintf("%s %s: %s", u.KeywordLocation, u.InstanceLocation, u.Error.Kind.LocalizedString(printer)))
	}
	return out
}

func TestInvalidExecutionConfig(t *testing.T) {
	t.Parallel()

	t.Run("too low watch interval", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

execution_config:
  file:
    path: "latest.json"
    watch: true
    watch_interval: "10ms"
`)

		_, err := LoadConfig([]string{f})
		require.Equal(t, []string{
			"/properties/execution_config/oneOf /execution_config: oneOf failed, none matched",
			"/properties/execution_config/oneOf/0/properties/file/properties/watch_interval/duration /execution_config/file/watch_interval: duration must be greater or equal than 100ms",
			"/properties/execution_config/oneOf/1/additionalProperties /execution_config: additional properties 'file' not allowed",
			"/properties/execution_config/oneOf/2/additionalProperties /execution_config: additional properties 'file' not allowed",
		}, schemaErrors(t, err))
	})

	t.Run("watch interval with watch disabled", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

execution_config:
  file:
    path: "latest.json"
    watch: false
    watch_interval: "1s"
`)
		_, err := LoadConfig([]string{f})
		require.Equal(t, []string{
			"/properties/execution_config/oneOf /execution_config: oneOf failed, none matched",
			"/properties/execution_config/oneOf/0/properties/file/dependentSchemas/watch_interval/properties/watch/const /execution_config/file/watch: value must be true",
			"/properties/execution_config/oneOf/1/additionalProperties /execution_config: additional properties 'file' not allowed",
			"/properties/execution_config/oneOf/2/additionalProperties /execution_config: additional properties 'file' not allowed",
		}, schemaErrors(t, err))
	})
}

func TestValidLocalExecutionConfig(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

execution_config:
  file:
    path: "router.json"
`)
	_, err := LoadConfig([]string{f})
	require.NoError(t, err)
}

func TestInvalidFileExecutionConfig(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  s3:
    - id: "s3"
      endpoint: "localhost:10000"
      bucket: "cosmo"
      access_key: "Pj6opX3288YukriGCzIr"
      secret_key: "WNMg9X4fzMva18henO6XLX4qRHEArwYdT7Yt84w9"
      secure: false

execution_config:
  file:
    path: "router.json"
  storage: # Cannot have both local and storage
    provider_id: s3
    object_path: "5ef73d80-cae4-4d0e-98a7-1e9fa922c1a4/92c25b45-a75b-4954-b8f6-6592a9b203eb/routerconfigs/latest.json"
`)
	_, err := LoadConfig([]string{f})
	require.Equal(t, []string{
		"/properties/execution_config/oneOf /execution_config: oneOf failed, none matched",
		"/properties/execution_config/oneOf/0/additionalProperties /execution_config: additional properties 'storage' not allowed",
		"/properties/execution_config/oneOf/1/additionalProperties /execution_config: additional properties 'file' not allowed",
		"/properties/execution_config/oneOf/2/additionalProperties /execution_config: additional properties 'file', 'storage' not allowed",
	}, schemaErrors(t, err))
}

func TestClientHeaderConfig(t *testing.T) {
	t.Parallel()

	f := createTempFileFromFixture(t, `
version: "1"

client_header:
  name: "Client_Name"
  version: "Client_Version"
`)
	_, err := LoadConfig([]string{f})
	require.NoError(t, err)
}

func TestLoadPrometheusSchemaUsageConfig(t *testing.T) {
	t.Run("from file", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

telemetry:
  metrics:
    prometheus:
      schema_usage:
        enabled: true
        include_operation_sha: true
`)
		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.True(t, c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Enabled)
		require.True(t, c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.IncludeOperationSha)
	})

	t.Run("from environment", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
`)

		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.False(t, c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Enabled)

		t.Setenv("PROMETHEUS_SCHEMA_FIELD_USAGE_ENABLED", "true")

		c, err = LoadConfig([]string{f})
		require.NoError(t, err)

		require.True(t, c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Enabled)
	})

	t.Run("exporter defaults", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

telemetry:
  metrics:
    prometheus:
      schema_usage:
        enabled: true
`)
		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		exporter := c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Exporter
		require.Equal(t, 4096, exporter.BatchSize)
		require.Equal(t, 12800, exporter.QueueSize)
		require.Equal(t, 2*time.Second, exporter.Interval)
		require.Equal(t, 10*time.Second, exporter.ExportTimeout)
	})

	t.Run("exporter custom config from file", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

telemetry:
  metrics:
    prometheus:
      schema_usage:
        enabled: true
        include_operation_sha: true
        exporter:
          batch_size: 4096
          queue_size: 12800
          interval: 30s
          export_timeout: 15s
`)
		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.True(t, c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Enabled)
		require.True(t, c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.IncludeOperationSha)

		exporter := c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Exporter
		require.Equal(t, 4096, exporter.BatchSize)
		require.Equal(t, 12800, exporter.QueueSize)
		require.Equal(t, 30*time.Second, exporter.Interval)
		require.Equal(t, 15*time.Second, exporter.ExportTimeout)
	})

	t.Run("exporter config from environment", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

telemetry:
  metrics:
    prometheus:
      schema_usage:
        enabled: true
`)

		t.Setenv("PROMETHEUS_SCHEMA_FIELD_USAGE_EXPORTER_BATCH_SIZE", "2048")
		t.Setenv("PROMETHEUS_SCHEMA_FIELD_USAGE_EXPORTER_QUEUE_SIZE", "4096")
		t.Setenv("PROMETHEUS_SCHEMA_FIELD_USAGE_EXPORTER_INTERVAL", "20s")
		t.Setenv("PROMETHEUS_SCHEMA_FIELD_USAGE_EXPORTER_EXPORT_TIMEOUT", "25s")

		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		exporter := c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Exporter
		require.Equal(t, 2048, exporter.BatchSize)
		require.Equal(t, 4096, exporter.QueueSize)
		require.Equal(t, 20*time.Second, exporter.Interval)
		require.Equal(t, 25*time.Second, exporter.ExportTimeout)
	})

	t.Run("file config takes precedence over environment", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

telemetry:
  metrics:
    prometheus:
      schema_usage:
        enabled: true
        exporter:
          batch_size: 1024
          interval: 5s
`)

		t.Setenv("PROMETHEUS_SCHEMA_FIELD_USAGE_EXPORTER_BATCH_SIZE", "9999")
		t.Setenv("PROMETHEUS_SCHEMA_FIELD_USAGE_EXPORTER_INTERVAL", "99s")

		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		exporter := c.Config.Telemetry.Metrics.Prometheus.SchemaFieldUsage.Exporter
		require.Equal(t, 1024, exporter.BatchSize)
		require.Equal(t, 5*time.Second, exporter.Interval)
	})
}

func TestPrefixedMetricEngineConfig(t *testing.T) {
	f := createTempFileFromFixture(t, `
version: "1"
`)
	c, err := LoadConfig([]string{f})
	require.NoError(t, err)

	require.False(t, c.Config.Telemetry.Metrics.Prometheus.EngineStats.Subscriptions)
	require.False(t, c.Config.Telemetry.Metrics.OTLP.EngineStats.Subscriptions)

	t.Setenv("PROMETHEUS_ENGINE_STATS_SUBSCRIPTIONS", "true")
	t.Setenv("METRICS_OTLP_ENGINE_STATS_SUBSCRIPTIONS", "true")

	c, err = LoadConfig([]string{f})
	require.NoError(t, err)

	require.True(t, c.Config.Telemetry.Metrics.Prometheus.EngineStats.Subscriptions)
	require.True(t, c.Config.Telemetry.Metrics.OTLP.EngineStats.Subscriptions)
}

func TestPrefixedTelemetryCategoryConfig(t *testing.T) {
	f := createTempFileFromFixture(t, `
version: "1"
`)
	c, err := LoadConfig([]string{f})
	require.NoError(t, err)

	require.False(t, c.Config.Telemetry.Metrics.Prometheus.Network.Enabled)
	require.False(t, c.Config.Telemetry.Metrics.Prometheus.Resolver.Enabled)
	require.False(t, c.Config.Telemetry.Metrics.OTLP.Network.Enabled)
	require.False(t, c.Config.Telemetry.Metrics.OTLP.Resolver.Enabled)

	t.Setenv("PROMETHEUS_NETWORK_ENABLED", "true")
	t.Setenv("PROMETHEUS_RESOLVER_ENABLED", "true")
	t.Setenv("METRICS_OTLP_NETWORK_ENABLED", "true")
	t.Setenv("METRICS_OTLP_RESOLVER_ENABLED", "true")

	c, err = LoadConfig([]string{f})
	require.NoError(t, err)

	require.True(t, c.Config.Telemetry.Metrics.Prometheus.Network.Enabled)
	require.True(t, c.Config.Telemetry.Metrics.Prometheus.Resolver.Enabled)
	require.True(t, c.Config.Telemetry.Metrics.OTLP.Network.Enabled)
	require.True(t, c.Config.Telemetry.Metrics.OTLP.Resolver.Enabled)
}

func TestMatchAndNegateMatch(t *testing.T) {
	t.Parallel()

	t.Run("for request", func(t *testing.T) {
		t.Run("when only the matching attribute is defined", func(t *testing.T) {
			f := createTempFileFromFixture(t, `
version: "1"

headers:
  all:
    request:
      - op: propagate
        matching: .*
`)
			_, err := LoadConfig([]string{f})
			require.NoError(t, err)
		})

		t.Run("when matching is not defined but negate_match is defined", func(t *testing.T) {
			f := createTempFileFromFixture(t, `
version: "1"

headers:
  all:
    request:
      - op: propagate
        negate_match: true
`)
			_, err := LoadConfig([]string{f})
			var js *jsonschema.ValidationError
			require.ErrorAs(t, err, &js)
			require.ErrorContains(t, js.Causes[0], "at '/headers/all/request/0': properties 'matching' required, if 'negate_match' exists")
		})

		t.Run("when matching and negate_match is defined", func(t *testing.T) {
			f := createTempFileFromFixture(t, `
version: "1"

headers:
  all:
    request:
      - op: propagate
        matching: .*
        negate_match: true
`)
			_, err := LoadConfig([]string{f})
			require.NoError(t, err)
		})
	})

	t.Run("for response", func(t *testing.T) {
		t.Run("when only the matching attribute is defined", func(t *testing.T) {
			f := createTempFileFromFixture(t, `
version: "1"

headers:
  all:
    response:
      - op: propagate
        algorithm: first_write
        matching: .*
`)
			_, err := LoadConfig([]string{f})
			require.NoError(t, err)
		})

		t.Run("when matching is not defined but negate_match is defined", func(t *testing.T) {
			f := createTempFileFromFixture(t, `
version: "1"

headers:
  all:
    response:
      - op: propagate
        algorithm: first_write
        negate_match: true
`)
			_, err := LoadConfig([]string{f})
			var js *jsonschema.ValidationError
			require.ErrorAs(t, err, &js)
			require.ErrorContains(t, js.Causes[0], "at '/headers/all/response/0': properties 'matching' required, if 'negate_match' exists")
		})

		t.Run("when matching and negate_match is defined", func(t *testing.T) {
			f := createTempFileFromFixture(t, `
version: "1"

headers:
  all:
    response:
      - op: propagate
        algorithm: first_write
        matching: .*
        negate_match: true
`)
			_, err := LoadConfig([]string{f})
			require.NoError(t, err)
		})
	})

}

func TestConfigMerging(t *testing.T) {
	t.Parallel()

	getBaseConfigWithDefaults := func() Config {
		return Config{
			WatchConfig: WatchConfig{
				Interval: 6 * time.Second,
				StartupDelay: WatchConfigStartupDelay{
					Maximum: 6 * time.Second,
				},
			},
			ListenAddr:      "localhost:3007",
			ControlplaneURL: "http://localhost:3008",
			ShutdownDelay:   20 * time.Second,
			HealthCheckPath: "/health",
			PersistedOperationsConfig: PersistedOperationsConfig{
				Storage: PersistedOperationsStorageConfig{
					ProviderID:   "s3",
					ObjectPrefix: "ee",
				},
				Manifest: PQLManifestConfig{
					FileName:     "manifest.json",
					PollInterval: 10 * time.Second,
					PollJitter:   5 * time.Second,
					Warmup: PQLManifestWarmupConfig{
						Enabled: true,
						Workers: 4,
						Timeout: 30 * time.Second,
					},
				},
			},
			AutomaticPersistedQueries: AutomaticPersistedQueriesConfig{
				Storage: AutomaticPersistedQueriesStorageConfig{
					ProviderID:   "s3",
					ObjectPrefix: "ee",
				},
			},
			LivenessCheckPath: "/liveness",
			PollInterval:      6 * time.Second,
			GraphQLPath:       "/graphql",
			PlaygroundPath:    "/playground",
			EngineExecutionConfiguration: EngineExecutionConfiguration{
				Debug: EngineDebugConfiguration{
					PrintIntermediateQueryPlans: false,
				},
			},
			ReadinessCheckPath: "/readiness",
			SubgraphErrorPropagation: SubgraphErrorPropagationConfiguration{
				Mode: "wrapped",
			},
			GraphQLOverHTTP: GraphQLOverHTTPConfiguration{
				StatusCodes: GraphQLOverHTTPStatusCodesLegacy,
			},
			ExecutionConfig: ExecutionConfig{
				File: ExecutionConfigFile{
					Path: "ee",
				},
			},
		}
	}

	t.Run("without conflicts", func(t *testing.T) {
		t.Parallel()

		base := createTempFileFromFixtureWithPattern(t, "config_test_1", `
version: "1"

readiness_check_path: "http://someurl"

headers:
  all:
    request:
      - op: propagate
        matching: .*
`)

		override1 := createTempFileFromFixtureWithPattern(t, "config_test_2", `
version: "1"

listen_addr: "localhost:3007"
`)

		override2 := createTempFileFromFixtureWithPattern(t, "config_test_3", `
version: "1"

health_check_path: "/health2"

listen_addr: "localhost:3007"
`)

		paths := []string{base, override1, override2}
		configWrapper, err := LoadConfig(paths)
		require.NoError(t, err)

		require.False(t, configWrapper.DefaultLoaded)

		config := configWrapper.Config
		require.Equal(t, "http://someurl", config.ReadinessCheckPath)
		require.Equal(t, "localhost:3007", config.ListenAddr)
		require.Equal(t, "/health2", config.HealthCheckPath)
		require.Len(t, config.Headers.All.Request, 1)

		require.Equal(t, RequestHeaderRule{
			Operation: "propagate",
			Matching:  ".*",
		}, *config.Headers.All.Request[0])
	})

	t.Run("handle conflicts", func(t *testing.T) {
		t.Parallel()

		base := createTempFileFromFixtureWithPattern(t, "config_test_1", `
version: "1"

readiness_check_path: "http://someurl"

headers:
  all:
    request:
      - op: propagate
        matching: baseList.*
`)

		override1 := createTempFileFromFixtureWithPattern(t, "config_test_2", `
version: "1"

readiness_check_path: "http://there.testing"

headers:
  all:
    request:
      - op: propagate
        matching: updatedList.*

      - op: propagate
        matching: updatedList2.*

    response:
      - op: propagate
        algorithm: first_write
        matching: updatedList.*
`)

		override2 := createTempFileFromFixtureWithPattern(t, "config_test_3", `
version: "1"

headers:
  all:
    request:
      - op: propagate
        matching: thereList1.*


    response:
      - op: propagate
        algorithm: first_write
        matching: testing1.*

      - op: propagate
        algorithm: first_write
        matching: testing2.*
`)

		paths := []string{base, override1, override2}
		configWrapper, err := LoadConfig(paths)
		require.NoError(t, err)

		require.False(t, configWrapper.DefaultLoaded)

		config := configWrapper.Config
		require.Equal(t, "http://there.testing", config.ReadinessCheckPath)
		require.Len(t, config.Headers.All.Request, 1)
		require.Len(t, config.Headers.All.Response, 2)

		require.Equal(t, RequestHeaderRule{
			Operation: "propagate",
			Matching:  "thereList1.*",
		}, *config.Headers.All.Request[0])

		require.Equal(t, ResponseHeaderRule{
			Operation: "propagate",
			Algorithm: "first_write",
			Matching:  "testing1.*",
		}, *config.Headers.All.Response[0])

		require.Equal(t, ResponseHeaderRule{
			Operation: "propagate",
			Algorithm: "first_write",
			Matching:  "testing2.*",
		}, *config.Headers.All.Response[1])
	})

	t.Run("validation errors for each config", func(t *testing.T) {
		t.Parallel()

		base := createTempFileFromFixtureWithPattern(t, "config_test_1", `
version: "1"

readiness_check_path: "http://someurl"

headers:
  all:
    request:
      - op: propagate
        matching: .*
`)

		override1 := createTempFileFromFixtureWithPattern(t, "config_test_2", `
version: "1"

listen_ad_dr: "localhost:3007"
`)

		override2 := createTempFileFromFixtureWithPattern(t, "config_test_3", `
version: "1"

health_chec_k_path: "/health2"

listen_addr: "localhost:3007"
`)

		paths := []string{base, override1, override2}
		_, err := LoadConfig(paths)
		require.Error(t, err)

		// We check given parts of the error separately since the file path is not predictable
		require.ErrorContains(t, err, "router config validation error for")
		require.ErrorContains(t, err, "config_test_")
		require.ErrorContains(t, err, "jsonschema validation failed with 'https://raw.githubusercontent.com/wundergraph/cosmo/main/router/pkg/config/config.schema.json#'\n- at '': ")

		require.ErrorContains(t, err, "additional properties 'listen_ad_dr' not allowed")
		require.ErrorContains(t, err, "additional properties 'health_chec_k_path' not allowed")
	})

	t.Run("process entire base config successfully", func(t *testing.T) {
		t.Parallel()

		config1 := getBaseConfigWithDefaults()
		config1Bytes, err := yaml.Marshal(&config1)
		require.NoError(t, err)

		config2 := getBaseConfigWithDefaults()
		config2Bytes, err := yaml.Marshal(&config2)
		require.NoError(t, err)

		config3 := getBaseConfigWithDefaults()
		config3Bytes, err := yaml.Marshal(&config3)
		require.NoError(t, err)

		base := createTempFileFromFixtureWithPattern(t, "testing_config_1", string(config1Bytes))
		override1 := createTempFileFromFixtureWithPattern(t, "testing_config_2", string(config2Bytes))
		override2 := createTempFileFromFixtureWithPattern(t, "testing_config_3", string(config3Bytes))

		paths := []string{base, override1, override2}
		_, err = LoadConfig(paths)
		require.NoError(t, err)
	})

	t.Run("merge full.yaml with itself successfully", func(t *testing.T) {
		t.Parallel()

		paths := []string{"./fixtures/full.yaml", "./fixtures/full.yaml", "./fixtures/full.yaml", "./fixtures/full.yaml", "./fixtures/full.yaml"}
		cfg, err := LoadConfig(paths)
		require.NoError(t, err)

		g := goldie.New(
			t,
			goldie.WithFixtureDir("testdata"),
			goldie.WithNameSuffix(".json"),
			goldie.WithDiffEngine(goldie.ClassicDiff),
		)

		g.AssertJson(t, "config_full", cfg.Config)
	})

	t.Run("attempt to bypass validations with merge", func(t *testing.T) {
		t.Parallel()

		base := createTempFileFromFixtureWithPattern(t, "config_test_1", `
version: "1"

execution_config:
  file:
    path: 'somePath'
`)

		override1 := createTempFileFromFixtureWithPattern(t, "config_test_2", `
version: "1"

execution_config:
  storage:
    provider_id: 'id'
    object_path: 'there'

`)

		override2 := createTempFileFromFixtureWithPattern(t, "config_test_2", `
version: "1"

listen_addr: "localhost:3007"
`)

		// Some validations like oneOf can be bypassed by a merge
		paths := []string{base, override1, override2}
		_, err := LoadConfig(paths)
		require.Error(t, err)

		require.ErrorContains(t, err, "router config validation error when combined")
		require.ErrorContains(t, err, "jsonschema validation failed with")
		require.ErrorContains(t, err, "- at '/execution_config': oneOf failed, none matched")
		require.ErrorContains(t, err, "- at '/execution_config': additional properties 'storage' not allowed")
		require.ErrorContains(t, err, "- at '/execution_config': additional properties 'file' not allowed")
	})

}

func TestCircuitBreakerConfig(t *testing.T) {
	t.Parallel()

	t.Run("verify max exceeding", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

traffic_shaping:
  all:
    circuit_breaker:
      enabled: true
      request_threshold: 900000
      error_threshold_percentage: 50000
      sleep_window: 3m
      half_open_attempts: 9000
      required_successful: 700
      rolling_duration: 6m
      num_buckets: 170
`)
		_, err := LoadConfig([]string{f})
		require.Error(t, err)
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/request_threshold': maximum: got 900,000, want 10,000")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/error_threshold_percentage': maximum: got 50,000, want 100")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/sleep_window': duration must be less or equal than 2m0s")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/half_open_attempts': maximum: got 9,000, want 100")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/required_successful': maximum: got 700, want 100")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/rolling_duration': duration must be less or equal than 2m0s")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/num_buckets': maximum: got 170, want 120")
	})

	t.Run("verify min not exceeding", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

traffic_shaping:
  all:
    circuit_breaker:
      enabled: true
      request_threshold: 0
      error_threshold_percentage: 0
      sleep_window: 100ms
      half_open_attempts: 0
      required_successful: 0
      rolling_duration: 2s
      num_buckets: 0
`)
		_, err := LoadConfig([]string{f})
		require.Error(t, err)
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/request_threshold': minimum: got 0, want 1")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/error_threshold_percentage': minimum: got 0, want 1")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/sleep_window': duration must be greater or equal than 250ms")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/half_open_attempts': minimum: got 0, want 1")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/required_successful': minimum: got 0, want 1")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/rolling_duration': duration must be greater or equal than 5s")
		require.ErrorContains(t, err, "'/traffic_shaping/all/circuit_breaker/num_buckets': minimum: got 0, want 1")
	})

	t.Run("verify valid configuration", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

traffic_shaping:
  all:
    circuit_breaker:
      enabled: true
      request_threshold: 5
      error_threshold_percentage: 5
      sleep_window: 500ms
      half_open_attempts: 5
      required_successful: 5
      rolling_duration: 7s
      num_buckets: 5
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})
}

func TestValidateJwksConfiguration(t *testing.T) {
	t.Parallel()

	t.Run("verify valid url config", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

authentication:
  jwt:
    jwks:
      - url: "http://url/valid.json"

`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("verify valid secret config", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

authentication:
  jwt:
    jwks:
      - header_key_id: "givenKID"
        secret: "example secret"
        symmetric_algorithm: HS512

`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("scope claim can be configured", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

authentication:
  jwt:
    scope_claim: "scp"
    jwks:
      - url: "http://url/valid.json"

`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, "scp", cfg.Config.Authentication.JWT.ScopeClaim)
	})

	t.Run("verify scope claim defaults to scope", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

authentication:
  jwt:
    jwks:
      - url: "http://url/valid.json"

`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, "scope", cfg.Config.Authentication.JWT.ScopeClaim)
	})

	t.Run("verify both secret and url are not allowed together", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

authentication:
  jwt:
    jwks:
      - header_key_id: "givenKID"
        url: "http://url/valid.json"
        algorithms: []
        secret: "example secret"
        symmetric_algorithm: HS512
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/authentication/jwt/jwks/")
		require.ErrorContains(t, err, "oneOf failed, none matched")

	})

	t.Run("verify secret parameters mandatory", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

authentication:
  jwt:
    jwks:
      - secret: "example secret"
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/authentication/jwt/jwks/")
		require.ErrorContains(t, err, "missing properties 'symmetric_algorithm', 'header_key_id'")

	})

	t.Run("verify url parameter is mandatory", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

authentication:
  jwt:
    jwks:
      - algorithms: []

`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/authentication/jwt/jwks/")
		require.ErrorContains(t, err, "oneOf failed, none matched")

	})

}

func TestValidateIntrospectionAuthConfig(t *testing.T) {
	t.Parallel()

	t.Run("verify authentication can be skipped for introspection queries", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

introspection:
  enabled: true

authentication:
  ignore_introspection: true
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("verify a secret can be set for introspection query authentication skip", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

introspection:
  enabled: true
  secret: dedicated_secret_for_introspection

authentication:
  ignore_introspection: true
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("A secret too short is invalid", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

introspection:
  enabled: true
  secret: too_short_token

authentication:
  ignore_introspection: true
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/introspection/secret': minLength: got 15, want 32")
	})
}

func TestValidateAccessLogFileMode(t *testing.T) {
	t.Parallel()

	t.Run("verify file mode is parsed correctly", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

access_logs:
  enabled: true
  output:
    file:
      enabled: true
      path: ./access.log
      mode: "640"
`)
		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, FileMode(0640), c.Config.AccessLogs.Output.File.Mode)
	})

	t.Run("verify file mode is parsed correctly with leading zero", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

access_logs:
  enabled: true
  output:
    file:
      enabled: true
      path: ./access.log
      mode: "0640"
`)
		c, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, FileMode(0640), c.Config.AccessLogs.Output.File.Mode)
	})

	t.Run("verify file mode throws an error when pattern is not matched", func(t *testing.T) {
		t.Parallel()

		invalidPatterns := []string{
			// Too few digits
			"0",
			"00",
			"64",

			// Too many digits
			"6440",
			"06440",
			"64400",
			"640000",
			"0640000",

			// Invalid octal digits (8, 9)
			"648",
			"0648",
			"659",
			"0659",
			"688",
			"0688",
			"789",
			"0789",
			"888",
			"0888",
			"999",
			"0999",

			// Non-numeric characters
			"64A",
			"064A",
			"6BC",
			"0ABC",
			"invalid",
			"abc",
			"",

			// Special characters
			"64-",
			"64+",
			"64.",
			"64/",
			"64 ",
			" 640",
			"6 40",

			// Leading zeros in wrong position
			"6040",
			"6400",
			"64000",
		}

		for _, pattern := range invalidPatterns {
			f := createTempFileFromFixture(t, `
version: "1"

access_logs:
  enabled: true
  output:
    file:
      enabled: true
      path: ./access.log
      mode: "`+pattern+`"
`)
			_, err := LoadConfig([]string{f})
			require.Error(t, err, "Pattern '%s' should be invalid but was accepted", pattern)
		}
	})

	t.Run("verify file mode accepts valid octal patterns", func(t *testing.T) {
		t.Parallel()

		validPatterns := []struct {
			pattern string
			mode    FileMode
		}{
			// 3 digits without leading zero
			{"000", FileMode(0000)},
			{"001", FileMode(0001)},
			{"644", FileMode(0644)},
			{"640", FileMode(0640)},
			{"755", FileMode(0755)},
			{"777", FileMode(0777)},
			{"600", FileMode(0600)},
			{"700", FileMode(0700)},
			{"666", FileMode(0666)},
			{"111", FileMode(0111)},

			// 3 digits with leading zero
			{"0000", FileMode(0000)},
			{"0001", FileMode(0001)},
			{"0644", FileMode(0644)},
			{"0640", FileMode(0640)},
			{"0755", FileMode(0755)},
			{"0777", FileMode(0777)},
			{"0600", FileMode(0600)},
			{"0700", FileMode(0700)},
			{"0666", FileMode(0666)},
			{"0111", FileMode(0111)},
		}

		for _, tc := range validPatterns {
			f := createTempFileFromFixture(t, `
version: "1"

access_logs:
  enabled: true
  output:
    file:
      enabled: true
      path: ./access.log
      mode: "`+tc.pattern+`"
`)
			c, err := LoadConfig([]string{f})
			require.NoError(t, err, "Pattern '%s' should be valid but was rejected", tc.pattern)
			require.Equal(t, tc.mode, c.Config.AccessLogs.Output.File.Mode, "Pattern '%s' should parse to mode %o but got %o", tc.pattern, tc.mode, c.Config.AccessLogs.Output.File.Mode)
		}
	})
}

func TestComplexityLimitsModeConfig(t *testing.T) {
	t.Run("valid mode values are accepted", func(t *testing.T) {
		t.Parallel()

		for _, mode := range []string{"measure", "enforce"} {
			f := createTempFileFromFixture(t, `
version: "1"

security:
  complexity_limits:
    mode: `+mode+`
    depth:
      enabled: true
      limit: 5
`)
			_, err := LoadConfig([]string{f})
			require.NoError(t, err, "mode %q should be valid", mode)
		}
	})

	t.Run("invalid mode is rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  complexity_limits:
    mode: invalid
    depth:
      enabled: true
      limit: 5
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/security/complexity_limits/mode'")
		require.ErrorContains(t, err, "value must be one of")
	})

	t.Run("mode is unset when omitted from YAML", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  complexity_limits:
    depth:
      enabled: true
      limit: 5
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		// When mode is omitted, it remains unset. The runtime check in
		// ValidateQueryComplexity only skips enforcement for explicit "measure",
		// so unset is treated as enforce
		require.Equal(t, ComplexityLimitsModeUnset, cfg.Config.SecurityConfiguration.ComplexityLimits.Mode)
	})

	t.Run("measure mode is set correctly", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  complexity_limits:
    mode: measure
    depth:
      enabled: true
      limit: 5
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, ComplexityLimitsModeMeasure, cfg.Config.SecurityConfiguration.ComplexityLimits.Mode)
	})

}

func TestCostControlConfig(t *testing.T) {
	t.Parallel()

	t.Run("valid config with estimated_list_size when enabled", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
    estimated_list_size: 10
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("estimated_list_size is required when enabled", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/security/cost_control'")
		require.ErrorContains(t, err, "missing property 'estimated_list_size'")
	})

	t.Run("estimated_list_size not required when disabled", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: false
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("estimated_list_size must be positive", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
    estimated_list_size: 0
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/security/cost_control/estimated_list_size'")
		require.ErrorContains(t, err, "minimum")
	})

	t.Run("valid mode values are accepted", func(t *testing.T) {
		t.Parallel()

		for _, mode := range []string{"measure", "enforce"} {
			f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
    estimated_list_size: 10
    mode: `+mode+`
`)
			_, err := LoadConfig([]string{f})
			require.NoError(t, err, "mode %q should be valid", mode)
		}
	})

	t.Run("invalid mode is rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
    estimated_list_size: 10
    mode: invalid
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/security/cost_control/mode'")
		require.ErrorContains(t, err, "value must be one of")
	})

	t.Run("max_estimated_limit must be positive when mode is enforce", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
    estimated_list_size: 10
    mode: enforce
    max_estimated_limit: 0
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/security/cost_control/max_estimated_limit'")
		require.ErrorContains(t, err, "minimum")
	})

	t.Run("max_estimated_limit zero is allowed when mode is measure", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
    estimated_list_size: 10
    mode: measure
    max_estimated_limit: 0
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})

	t.Run("valid enforce config", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

security:
  cost_control:
    enabled: true
    estimated_list_size: 10
    mode: enforce
    max_estimated_limit: 100
`)
		_, err := LoadConfig([]string{f})
		require.NoError(t, err)
	})
}

func TestPQLManifestConfig(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.False(t, cfg.Config.PersistedOperationsConfig.Manifest.Enabled)
		require.Equal(t, 10*time.Second, cfg.Config.PersistedOperationsConfig.Manifest.PollInterval)
		require.Equal(t, 5*time.Second, cfg.Config.PersistedOperationsConfig.Manifest.PollJitter)
	})

	t.Run("yaml config", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

persisted_operations:
  manifest:
    enabled: true
    poll_interval: 60s
    poll_jitter: 15s
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.True(t, cfg.Config.PersistedOperationsConfig.Manifest.Enabled)
		require.Equal(t, 60*time.Second, cfg.Config.PersistedOperationsConfig.Manifest.PollInterval)
		require.Equal(t, 15*time.Second, cfg.Config.PersistedOperationsConfig.Manifest.PollJitter)
	})

	t.Run("env variables", func(t *testing.T) {
		t.Setenv("PERSISTED_OPERATIONS_MANIFEST_ENABLED", "true")
		t.Setenv("PERSISTED_OPERATIONS_MANIFEST_POLL_INTERVAL", "45s")
		t.Setenv("PERSISTED_OPERATIONS_MANIFEST_POLL_JITTER", "8s")

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.True(t, cfg.Config.PersistedOperationsConfig.Manifest.Enabled)
		require.Equal(t, 45*time.Second, cfg.Config.PersistedOperationsConfig.Manifest.PollInterval)
		require.Equal(t, 8*time.Second, cfg.Config.PersistedOperationsConfig.Manifest.PollJitter)
	})

	t.Run("poll_interval below minimum rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

persisted_operations:
  manifest:
    enabled: true
    poll_interval: 5s
`)
		_, err := LoadConfig([]string{f})

		var js *jsonschema.ValidationError
		require.ErrorAs(t, err, &js)
		require.Equal(t, []string{"persisted_operations", "manifest", "poll_interval"}, js.Causes[0].InstanceLocation)
		require.Equal(t, "at '/persisted_operations/manifest/poll_interval': duration must be greater or equal than 10s", js.Causes[0].Error())
	})

	t.Run("poll_jitter below minimum rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

persisted_operations:
  manifest:
    enabled: true
    poll_jitter: 500ms
`)
		_, err := LoadConfig([]string{f})

		var js *jsonschema.ValidationError
		require.ErrorAs(t, err, &js)
		require.Equal(t, []string{"persisted_operations", "manifest", "poll_jitter"}, js.Causes[0].InstanceLocation)
		require.Equal(t, "at '/persisted_operations/manifest/poll_jitter': duration must be greater or equal than 1s", js.Causes[0].Error())
	})
}

func TestMCPServerConfig(t *testing.T) {
	t.Run("reads discover instructions from yaml", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  server:
    discover:
      instructions: "Use the search tools before executing operations."
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, "Use the search tools before executing operations.", cfg.Config.MCP.Server.Discover.Instructions)
	})

	t.Run("leaves discover instructions empty when unset", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Empty(t, cfg.Config.MCP.Server.Discover.Instructions)
	})

	t.Run("reads discover instructions from env", func(t *testing.T) {
		t.Setenv("MCP_SERVER_DISCOVER_INSTRUCTIONS", "Env-provided guidance.")

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, "Env-provided guidance.", cfg.Config.MCP.Server.Discover.Instructions)
	})

	t.Run("reads the server version from yaml", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  server:
    version: "1.4.0"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, "1.4.0", cfg.Config.MCP.Server.Version)
	})

	t.Run("reads the server title and description from yaml", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  server:
    title: "My Commerce API"
    description: "Query products, orders and customers."
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, "My Commerce API", cfg.Config.MCP.Server.Title)
		require.Equal(t, "Query products, orders and customers.", cfg.Config.MCP.Server.Description)
	})

	t.Run("rejects a manifest poll interval below one second", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  storage:
    provider_id: mcp
    object_path: manifest.json
    poll_interval: 500ms
`)
		_, err := LoadConfig([]string{f})

		var js *jsonschema.ValidationError
		require.ErrorAs(t, err, &js)
		require.Equal(t, "at '/mcp/storage/poll_interval': duration must be greater or equal than 1s", js.Causes[0].Error())
	})
}

func TestMCPOAuthAuthorizationServerURLs(t *testing.T) {
	t.Run("reads multiple authorization server urls from yaml", func(t *testing.T) {

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  server:
    base_url: "https://router.example.com"
  oauth:
    enabled: true
    jwks:
      - url: "https://auth-a.example.com/.well-known/jwks.json"
    authorization_server_urls:
      - "https://auth-a.example.com"
      - "https://auth-b.example.com"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, []string{
			"https://auth-a.example.com",
			"https://auth-b.example.com",
		}, cfg.Config.MCP.OAuth.AuthorizationServerURLs)
	})

	t.Run("reads multiple authorization server urls from the environment", func(t *testing.T) {
		t.Setenv("MCP_OAUTH_AUTHORIZATION_SERVER_URLS", "https://auth-a.example.com,https://auth-b.example.com")

		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  server:
    base_url: "https://router.example.com"
  oauth:
    enabled: true
    jwks:
      - url: "https://auth-a.example.com/.well-known/jwks.json"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, []string{
			"https://auth-a.example.com",
			"https://auth-b.example.com",
		}, cfg.Config.MCP.OAuth.AuthorizationServerURLs)
	})

	t.Run("keeps the single authorization server url working", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  server:
    base_url: "https://router.example.com"
  oauth:
    enabled: true
    jwks:
      - url: "https://auth-a.example.com/.well-known/jwks.json"
    authorization_server_url: "https://auth-a.example.com"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, "https://auth-a.example.com", cfg.Config.MCP.OAuth.AuthorizationServerURL)
		require.Equal(t, []string{"https://auth-a.example.com"}, cfg.Config.MCP.OAuth.AuthorizationServers())
	})
}

func TestMCPOAuthAuthorizationServersAccessor(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		config   MCPOAuthConfiguration
		expected []string
	}{
		{
			name:     "empty config returns nil",
			config:   MCPOAuthConfiguration{},
			expected: nil,
		},
		{
			name: "single url only",
			config: MCPOAuthConfiguration{
				AuthorizationServerURL: "https://auth-a.example.com",
			},
			expected: []string{"https://auth-a.example.com"},
		},
		{
			name: "multiple urls only",
			config: MCPOAuthConfiguration{
				AuthorizationServerURLs: []string{"https://auth-a.example.com", "https://auth-b.example.com"},
			},
			expected: []string{"https://auth-a.example.com", "https://auth-b.example.com"},
		},
		{
			name: "single url comes first and duplicates are removed",
			config: MCPOAuthConfiguration{
				AuthorizationServerURL:  "https://auth-a.example.com",
				AuthorizationServerURLs: []string{"https://auth-b.example.com", "https://auth-a.example.com"},
			},
			expected: []string{"https://auth-a.example.com", "https://auth-b.example.com"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.expected, tc.config.AuthorizationServers())
		})
	}
}

func TestResponseCacheStorageConfig(t *testing.T) {
	t.Parallel()

	t.Run("the storage provider defaults to redis", func(t *testing.T) {
		t.Parallel()

		// The default is the one of the two that must never be arrived at by
		// accident: caching in memory means a cache per replica, so it is only
		// ever reached by naming it.
		f := createTempFileFromFixture(t, `
version: "1"

storage_providers:
  redis:
    - id: my_redis
      urls:
        - "redis://localhost:6379"

response_cache:
  enabled: true
  storage:
    provider_id: my_redis
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, ResponseCacheStorageProviderRedis, cfg.Config.ResponseCache.Storage.Provider)
		require.Equal(t, int64(10000), cfg.Config.ResponseCache.Storage.MaxEntries)
	})

	t.Run("the memory provider needs no provider_id", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: true
  storage:
    provider: memory
    max_entries: 2048
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, ResponseCacheStorageProviderMemory, cfg.Config.ResponseCache.Storage.Provider)
		require.Equal(t, int64(2048), cfg.Config.ResponseCache.Storage.MaxEntries)
	})

	t.Run("enabling the cache requires a storage block", func(t *testing.T) {
		t.Parallel()

		// Turning the cache on without saying where entries go has no reading
		// that is safe to guess at: the provider defaults to redis, which cannot
		// work without a provider_id, so the whole block has to be demanded
		// rather than half of it defaulted.
		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: true
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache'")
		require.ErrorContains(t, err, "missing property 'storage'")
	})

	t.Run("a disabled cache needs no storage block", func(t *testing.T) {
		t.Parallel()

		// The storage requirement hangs off enabled, so the block a user leaves
		// behind while the cache is off must still load.
		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: false
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.False(t, cfg.Config.ResponseCache.Enabled)
	})

	t.Run("the redis provider requires a provider_id", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: true
  storage:
    provider: redis
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache/storage'")
		require.ErrorContains(t, err, "missing property 'provider_id'")
	})

	t.Run("an unnamed provider requires a provider_id", func(t *testing.T) {
		t.Parallel()

		// An absent provider is redis, so leaving both out has to be refused
		// rather than quietly caching in memory.
		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: true
  storage:
    max_entries: 2048
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache/storage'")
		require.ErrorContains(t, err, "missing property 'provider_id'")
	})

	t.Run("an unknown storage provider is rejected", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: true
  storage:
    provider: memcached
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache/storage/provider'")
	})

	t.Run("max_entries must be positive", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: true
  storage:
    provider: memory
    max_entries: 0
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache/storage/max_entries'")
	})

	t.Run("max_entries is capped", func(t *testing.T) {
		t.Parallel()

		// Mirrors the in memory adapter's own limit. The adapter stays the
		// enforcement; this is here so the yaml path fails with a precise message
		// instead of at startup.
		f := createTempFileFromFixture(t, `
version: "1"

response_cache:
  enabled: true
  storage:
    provider: memory
    max_entries: 200000
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache/storage/max_entries'")
	})

}

// TestLoadResponseCacheStorageCfgFromEnvars asserts the RESPONSE_CACHE_ + STORAGE_
// envPrefix pair composes down to the leaf env names, which is the only way to
// reach the storage configuration without a yaml file.
func TestLoadResponseCacheStorageCfgFromEnvars(t *testing.T) {
	t.Setenv("RESPONSE_CACHE_ENABLED", "true")
	t.Setenv("RESPONSE_CACHE_STORAGE_PROVIDER", "memory")
	t.Setenv("RESPONSE_CACHE_STORAGE_MAX_ENTRIES", "4096")

	f := createTempFileFromFixture(t, `
version: "1"
`)

	cfg, err := LoadConfig([]string{f})

	require.NoError(t, err)
	require.True(t, cfg.Config.ResponseCache.Enabled)
	require.Equal(t, ResponseCacheStorageProviderMemory, cfg.Config.ResponseCache.Storage.Provider)
	require.Equal(t, int64(4096), cfg.Config.ResponseCache.Storage.MaxEntries)
}

// TestResponseCacheSubgraphConfig covers the all/subgraphs split: a subgraphs
// entry never passes through env parsing, so it is explicit, and nothing under
// all leaks into it.
func TestResponseCacheSubgraphConfig(t *testing.T) {
	t.Run("explicit zero survives loading from YAML and env", func(t *testing.T) {
		cases := []struct{ env, all string }{
			{"0s", "{}"},
			{"30s", "{fallback_ttl: 0s}"},
		}

		for _, tc := range cases {
			t.Setenv("RESPONSE_CACHE_ALL_FALLBACK_TTL", tc.env)
			f := createTempFileFromFixture(t, `version: "1"
response_cache:
  all: `+tc.all+`
  subgraphs:
    mood: {enabled: true, fallback_ttl: 0s}
    employees: {enabled: true}
`)
			cfg, err := LoadConfig([]string{f})
			require.NoError(t, err)
			assert.Equal(t, new(time.Duration), cfg.Config.ResponseCache.All.FallbackTTL)
			assert.Equal(t, new(time.Duration), cfg.Config.ResponseCache.Subgraphs["mood"].FallbackTTL)
			assert.Nil(t, cfg.Config.ResponseCache.Subgraphs["employees"].FallbackTTL)
		}
	})

	t.Run("a map entry is explicit, nothing is defaulted or taken from all", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  all:
    fallback_ttl: 2m
    private_id: "request.auth.claims.sub"
  subgraphs:
    products:
      fallback_ttl: 5m
    inventory:
      enabled: false
    reviews:
      enabled: true
      fallback_ttl: 10s
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		rc := cfg.Config.ResponseCache
		assert.True(t, rc.All.Enabled)
		assert.Equal(t, new(2*time.Minute), rc.All.FallbackTTL)

		products := rc.Subgraphs["products"]
		assert.False(t, products.Enabled, "a fallback_ttl alone does not enable an entry")
		assert.Equal(t, new(5*time.Minute), products.FallbackTTL)
		assert.Empty(t, products.PrivateID, "nothing is inherited from all")

		inventory := rc.Subgraphs["inventory"]
		assert.False(t, inventory.Enabled)
		assert.Nil(t, inventory.FallbackTTL, "no default, and not all's 2m")

		reviews := rc.Subgraphs["reviews"]
		assert.True(t, reviews.Enabled)
		assert.Equal(t, new(10*time.Second), reviews.FallbackTTL)

	})

	t.Run("an all block that omits a key keeps the env value", func(t *testing.T) {
		t.Setenv("RESPONSE_CACHE_ALL_FALLBACK_TTL", "5m")
		f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  all:
    private_id: "request.auth.claims.sub"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		assert.Equal(t, new(5*time.Minute), cfg.Config.ResponseCache.All.FallbackTTL)
		assert.Equal(t, "request.auth.claims.sub", cfg.Config.ResponseCache.All.PrivateID)
	})

	t.Run("all is reachable from env", func(t *testing.T) {
		t.Setenv("RESPONSE_CACHE_ALL_ENABLED", "false")
		t.Setenv("RESPONSE_CACHE_ALL_PRIVATE_ID", "request.header.Get('X-User-Id')")
		f := createTempFileFromFixture(t, `
version: "1"
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.False(t, cfg.Config.ResponseCache.All.Enabled)
		require.Equal(t, "request.header.Get('X-User-Id')", cfg.Config.ResponseCache.All.PrivateID)
	})

	t.Run("a top level fallback_ttl is refused", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  fallback_ttl: 30s
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache'")
	})

	t.Run("sub-second fallback TTLs are accepted", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  all:
    fallback_ttl: 0.5s
  subgraphs:
    products:
      enabled: true
      fallback_ttl: 1ns
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		assert.Equal(t, new(500*time.Millisecond), cfg.Config.ResponseCache.All.FallbackTTL)
		assert.Equal(t, new(time.Nanosecond), cfg.Config.ResponseCache.Subgraphs["products"].FallbackTTL)
	})

	t.Run("negative fallback TTLs are rejected", func(t *testing.T) {
		cases := []struct{ settings, path string }{
			{"all: {fallback_ttl: -1ns}", "/response_cache/all/fallback_ttl"},
			{"subgraphs: {products: {fallback_ttl: -1ns}}", "/response_cache/subgraphs/products/fallback_ttl"},
		}

		for _, tc := range cases {
			f := createTempFileFromFixture(t, `version: "1"
response_cache:
  `+tc.settings)
			_, err := LoadConfig([]string{f})
			assert.ErrorContains(t, err, tc.path)
		}
	})

	t.Run("an unknown key in a subgraph entry is refused", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  subgraphs:
    products:
      ttl: 5m
`)
		_, err := LoadConfig([]string{f})
		require.ErrorContains(t, err, "at '/response_cache/subgraphs/products'")
	})
}

func TestSplitConfigPollerFetchRetry(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, SplitConfigFetchRetry{
			MaxAttempts: 3,
			Interval:    100 * time.Millisecond,
			MaxDuration: 2 * time.Second,
		}, cfg.Config.SplitConfigPoller.FetchRetry)
	})

	t.Run("from yaml", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

split_config_poller:
  fetch_retry:
    max_attempts: 5
    interval: 250ms
    max_duration: 1s
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, SplitConfigFetchRetry{
			MaxAttempts: 5,
			Interval:    250 * time.Millisecond,
			MaxDuration: time.Second,
		}, cfg.Config.SplitConfigPoller.FetchRetry)
	})

	t.Run("from env", func(t *testing.T) {
		t.Setenv("SPLIT_CONFIG_POLLER_FETCH_RETRY_MAX_ATTEMPTS", "7")
		t.Setenv("SPLIT_CONFIG_POLLER_FETCH_RETRY_INTERVAL", "50ms")
		t.Setenv("SPLIT_CONFIG_POLLER_FETCH_RETRY_MAX_DURATION", "3s")

		f := createTempFileFromFixture(t, `
version: "1"
`)

		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)

		require.Equal(t, SplitConfigFetchRetry{
			MaxAttempts: 7,
			Interval:    50 * time.Millisecond,
			MaxDuration: 3 * time.Second,
		}, cfg.Config.SplitConfigPoller.FetchRetry)
	})

	t.Run("max_attempts below 1 is rejected", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

split_config_poller:
  fetch_retry:
    max_attempts: 0
`)

		_, err := LoadConfig([]string{f})

		var js *jsonschema.ValidationError
		require.ErrorAs(t, err, &js)
		require.Equal(t, []string{"split_config_poller", "fetch_retry", "max_attempts"}, js.Causes[0].InstanceLocation)
	})

	t.Run("interval below 1ms is rejected", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"

split_config_poller:
  fetch_retry:
    interval: 0s
`)

		_, err := LoadConfig([]string{f})

		var js *jsonschema.ValidationError
		require.ErrorAs(t, err, &js)
		require.Equal(t, []string{"split_config_poller", "fetch_retry", "interval"}, js.Causes[0].InstanceLocation)
	})
}

func TestAccessLogFiltersConfig(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
access_logs:
  enabled: true
  router:
    filter: "log.status >= 400"
  subgraphs:
    enabled: true
    filter: "subgraph.name == 'products'"
`)
		c, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, "log.status >= 400", c.Config.AccessLogs.Router.Filter)
		require.Equal(t, "subgraph.name == 'products'", c.Config.AccessLogs.Subgraphs.Filter)
	})
	t.Run("environment", func(t *testing.T) {
		t.Setenv("ACCESS_LOGS_ROUTER_FILTER", "request.error != nil")
		t.Setenv("ACCESS_LOGS_SUBGRAPH_FILTER", "subgraph.request.error != nil")
		f := createTempFileFromFixture(t, `version: "1"`)
		c, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, "request.error != nil", c.Config.AccessLogs.Router.Filter)
		require.Equal(t, "subgraph.request.error != nil", c.Config.AccessLogs.Subgraphs.Filter)
	})
	t.Run("non string rejected", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: "1"
access_logs:
  router:
    filter: false
`)
		_, err := LoadConfig([]string{f})
		require.Error(t, err)
	})
}

func TestResponseCacheTagHeaderConfig(t *testing.T) {
	t.Parallel()

	t.Run("tiers default to every tier and overflow to truncate", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  cache_tag_header:
    enabled: true
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, []string{"subgraph", "type", "cache_tag"}, cfg.Config.ResponseCache.TagHeader.Tiers)
		require.Equal(t, ResponseCacheTagHeaderOverflowTruncate, cfg.Config.ResponseCache.TagHeader.OnOverflow)
	})

	t.Run("tiers replace the default", func(t *testing.T) {
		t.Parallel()

		f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  cache_tag_header:
    enabled: true
    tiers: [cache_tag]
    on_overflow: private
`)
		cfg, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.Equal(t, []string{"cache_tag"}, cfg.Config.ResponseCache.TagHeader.Tiers)
		require.Equal(t, ResponseCacheTagHeaderOverflowPrivate, cfg.Config.ResponseCache.TagHeader.OnOverflow)
	})

	for name, fragment := range map[string]string{
		"an unknown tier":     "tiers: [entity]",
		"no tiers":            "tiers: []",
		"a repeated tier":     "tiers: [type, type]",
		"an unknown overflow": "on_overflow: drop",
	} {
		t.Run(name+" fails validation", func(t *testing.T) {
			t.Parallel()

			f := createTempFileFromFixture(t, `
version: "1"
response_cache:
  cache_tag_header:
    enabled: true
    `+fragment+`
`)
			_, err := LoadConfig([]string{f})
			require.ErrorContains(t, err, "/response_cache/cache_tag_header/")
		})
	}
}

func TestMCPServers(t *testing.T) {
	t.Parallel()

	load := func(t *testing.T, servers string) (*LoadResult, error) {
		t.Helper()
		return LoadConfig([]string{createTempFileFromFixture(t, `
version: "1"

graph:
  token: "token"

mcp:
  enabled: true
  servers:
`+servers)})
	}

	rejected := map[string]string{
		"rejects a server name that contains a slash":         "    support/admin: {}",
		"rejects a server option that only the top level has": "    support:\n      graph_name: helpdesk",
	}
	for name, servers := range rejected {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := load(t, servers)
			var js *jsonschema.ValidationError
			require.ErrorAs(t, err, &js)
		})
	}
}

func TestMCPServersByPath(t *testing.T) {
	t.Parallel()

	t.Run("returns the top-level options on /mcp when servers has no entries", func(t *testing.T) {
		t.Parallel()

		cfg := MCPConfiguration{GraphName: "mygraph", Storage: MCPStorageConfig{ProviderID: "ops"}}

		require.Equal(t, map[string]MCPConfiguration{"/mcp": cfg}, cfg.ServersByPath())
	})

	t.Run("returns each server on /mcp/<name> next to the top-level options on /mcp when servers has entries", func(t *testing.T) {
		t.Parallel()

		cfg := MCPConfiguration{
			Storage: MCPStorageConfig{ProviderID: "ops"},
			Servers: map[string]MCPServerEntry{"support": {}, "billing": {}},
		}
		servers := cfg.ServersByPath()

		require.Len(t, servers, 3)
		require.Equal(t, cfg, servers["/mcp"])
		require.Contains(t, servers, "/mcp/support")
		require.Contains(t, servers, "/mcp/billing")
	})

	t.Run("returns no server on /mcp when servers only is set", func(t *testing.T) {
		t.Parallel()

		servers := MCPConfiguration{
			ServersOnly: true,
			Servers:     map[string]MCPServerEntry{"support": {}},
		}.ServersByPath()

		require.Len(t, servers, 1)
		require.Contains(t, servers, "/mcp/support")
	})

	t.Run("replaces the top-level value of each option that a server has", func(t *testing.T) {
		t.Parallel()

		server := MCPConfiguration{
			GraphName: "mygraph",
			Storage:   MCPStorageConfig{ProviderID: "ops", ObjectPath: "manifest.json", PollInterval: 10 * time.Second},
			OAuth:     MCPOAuthConfiguration{Enabled: true, MaxScopeCombinations: 2048},
			Servers: map[string]MCPServerEntry{
				"support": {Storage: MCPStorageConfig{ProviderID: "support-ops"}},
			},
		}.ServersByPath()["/mcp/support"]

		require.Equal(t, "support", server.GraphName)
		require.Equal(t, MCPStorageConfig{ProviderID: "support-ops", PollInterval: 10 * time.Second}, server.Storage)
		require.Equal(t, MCPOAuthConfiguration{MaxScopeCombinations: 2048}, server.OAuth)
	})

	t.Run("keeps the top-level value of each option that a server does not have", func(t *testing.T) {
		t.Parallel()

		server := MCPConfiguration{
			ExcludeMutations: true,
			Session:          MCPSessionConfig{Stateless: true},
			Server:           MCPServer{Title: "My Graph"},
			Servers:          map[string]MCPServerEntry{"support": {}},
		}.ServersByPath()["/mcp/support"]

		require.True(t, server.ExcludeMutations)
		require.True(t, server.Session.Stateless)
		require.Equal(t, "My Graph", server.Server.Title)
	})
}
