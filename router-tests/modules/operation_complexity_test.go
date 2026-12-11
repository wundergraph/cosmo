package module_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

type complexityMeasurement struct {
	complexity core.OperationComplexity
	measured   bool
}

type operationComplexityModule struct {
	results chan complexityMeasurement
}

func (m *operationComplexityModule) Module() core.ModuleInfo {
	return core.ModuleInfo{
		ID:  "operationComplexity",
		New: func() core.Module { return &operationComplexityModule{results: m.results} },
	}
}

func (m *operationComplexityModule) OnOriginRequest(req *http.Request, ctx core.RequestContext) (*http.Request, *http.Response) {
	complexity, measured := ctx.Operation().Complexity()
	select {
	case m.results <- complexityMeasurement{complexity, measured}:
	default:
	}
	return req, nil
}

func TestCustomModuleOperationComplexity(t *testing.T) {
	measured := core.OperationComplexity{Depth: 3, TotalFields: 7, RootFields: 1, RootFieldAliases: 2}
	testCases := []struct {
		name      string
		mode      config.ComplexityLimitsMode
		websocket bool
		want      core.OperationComplexity
	}{
		{"A module can read all four complexity measurements for an HTTP query in measure mode", config.ComplexityLimitsModeMeasure, false, measured},
		{"A module can read all four complexity measurements for a WebSocket query in enforce mode", config.ComplexityLimitsModeEnforce, true, measured},
		{"A module sees complexity as unavailable when complexity limits are disabled", "", false, core.OperationComplexity{}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			results := make(chan complexityMeasurement, 1)
			testenv.Run(t, &testenv.Config{
				RouterOptions: []core.Option{core.WithCustomModules(&operationComplexityModule{results: results})},
				ModifySecurityConfiguration: func(c *config.SecurityConfiguration) {
					if tc.mode != "" {
						c.ComplexityLimits = &config.ComplexityLimits{Mode: tc.mode}
					}
				},
			}, func(t *testing.T, env *testenv.Environment) {
				request := testenv.GraphQLRequest{Query: `{
					employee(id: 1) { details { forename } }
					second: employee(id: 2) { id }
					third: employee(id: 3) { id }
				}`}
				if tc.websocket {
					conn := env.InitGraphQLWebSocketConnection(nil, nil, nil)
					defer conn.Close()
					payload, err := json.Marshal(request)
					require.NoError(t, err)
					require.NoError(t, testenv.WSWriteJSON(t, conn, &testenv.WebSocketMessage{ID: "1", Type: "subscribe", Payload: payload}))
					var msg testenv.WebSocketMessage
					require.NoError(t, testenv.WSReadJSON(t, conn, &msg))
					require.Equal(t, "next", msg.Type)
				} else {
					env.MakeGraphQLRequestOK(request)
				}

				testenv.AwaitChannelWithT(t, 5*time.Second, results, func(t *testing.T, result complexityMeasurement) {
					require.Equal(t, tc.mode != "", result.measured)
					require.Equal(t, tc.want, result.complexity)
				})
			})
		})
	}
}
