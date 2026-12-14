package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	custompolicy "github.com/wundergraph/cosmo/router-tests/modules/custom-policy"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

const (
	webSocketPolicyTimeout = 5 * time.Second
	webSocketPolicySubject = "policy-client"
)

func TestWebSocketPolicyDecision(t *testing.T) {
	t.Parallel()

	readers := []struct {
		name    string
		netPoll bool
	}{
		{
			name:    "netpoll",
			netPoll: true,
		},
		{
			name:    "goroutine",
			netPoll: false,
		},
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			runWebSocketPolicyContextTest(t, reader.netPoll)
		})
	}
}

func runWebSocketPolicyContextTest(t *testing.T, netPoll bool) {
	t.Helper()

	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Policy-Subject") != webSocketPolicySubject {
			http.Error(w, "invalid subject", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/read:id", "/read:time":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(service.Close)
	client := service.Client()
	client.Timeout = webSocketPolicyTimeout
	upgrade := make(chan context.Context, 1)
	module := &custompolicy.PolicyModule{
		OnUpgrade: func(ctx context.Context) {
			select {
			case upgrade <- ctx:
			case <-ctx.Done():
				// A failed connection can leave a prior request in the channel.
			}
		},
		Decide: func(ctx core.RequestContext, required []string) ([]string, error) {
			if len(required) != 1 {
				return nil, fmt.Errorf("expected one policy, got %v", required)
			}
			auth := ctx.Authentication()
			if auth == nil {
				return nil, errors.New("policy request has no authentication")
			}
			subject, ok := auth.Claims()["sub"].(string)
			if !ok {
				return nil, errors.New("policy request has no subject")
			}
			req, err := http.NewRequestWithContext(ctx.Request().Context(), http.MethodGet, service.URL+"/"+required[0], nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("X-Policy-Subject", subject)
			res, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			err = res.Body.Close()
			if res.StatusCode != http.StatusNoContent {
				return nil, errors.Join(err, fmt.Errorf("policy service returned %d", res.StatusCode))
			}
			if err != nil {
				return nil, err
			}
			return required, nil
		},
	}
	authenticators, authServer := testutils.ConfigureAuth(t)
	access, err := core.NewAccessController(core.AccessControllerOptions{
		Authenticators:         authenticators,
		AuthenticationRequired: true,
	})
	require.NoError(t, err)
	token, err := authServer.Token(map[string]any{
		"sub": webSocketPolicySubject,
	})
	require.NoError(t, err)
	header := make(http.Header)
	header.Set("Authorization", "Bearer "+token)

	options := modulePolicySource(config.AuthorizationConfiguration{}, module)
	testenv.Run(t, &testenv.Config{
		RouterOptions: append(options, core.WithAccessController(access)),
		ModifyRouterConfig: withPolicyFields(
			policyField("Employee", "id", []string{"read:id"}),
			policyField("Time", "unixTime", []string{"read:time"}),
		),
		ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
			cfg.EnableNetPoll = netPoll
		},
		ShutdownDelay: webSocketPolicyTimeout,
	}, func(t *testing.T, env *testenv.Environment) {
		ctx, cancel := context.WithTimeout(t.Context(), webSocketPolicyTimeout)
		defer cancel()
		res, err := env.MakeGraphQLRequestWithContext(ctx, testenv.GraphQLRequest{
			Query:  employeesIDQuery,
			Header: header,
		})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.Response.StatusCode)
		require.Equal(t, testutils.EmployeesIDData, res.Body)

		conn := env.InitGraphQLWebSocketConnection(header, nil, nil)
		awaitWebSocketPolicyUpgrade(t, upgrade)
		writeWebSocketPolicyOperation(t, conn, "query", employeesIDQuery)
		next := readWebSocketPolicyMessage(t, conn, "next", "query")
		require.Equal(t, testutils.EmployeesIDData, string(next.Payload))
		readWebSocketPolicyMessage(t, conn, "complete", "query")

		writeWebSocketPolicyOperation(t, conn, "subscription", policyTimeSubscription)
		event := readPolicyTimeEvent(t, conn, "subscription")
		require.Contains(t, event, `"unixTime":`)
		require.NotContains(t, event, `"errors"`)
	})
}

func awaitWebSocketPolicyUpgrade(t *testing.T, upgrade <-chan context.Context) {
	t.Helper()

	testenv.AwaitChannelWithT(t, webSocketPolicyTimeout, upgrade, func(t *testing.T, ctx context.Context) {
		// The router can send the acknowledgement before the upgrade handler returns.
		testenv.AwaitChannelWithT(t, webSocketPolicyTimeout, ctx.Done(), func(t *testing.T, _ struct{}) {
			require.ErrorIs(t, ctx.Err(), context.Canceled)
		}, "the upgrade request did not end")
	}, "the module did not observe the upgrade request")
}

func writeWebSocketPolicyOperation(t *testing.T, conn *websocket.Conn, id, query string) {
	t.Helper()

	payload, err := json.Marshal(testenv.GraphQLRequest{
		Query: query,
	})
	require.NoError(t, err)
	require.NoError(t, testenv.WSWriteJSON(t, conn, &testenv.WebSocketMessage{
		ID:      id,
		Type:    "subscribe",
		Payload: payload,
	}))
}

func readWebSocketPolicyMessage(t *testing.T, conn *websocket.Conn, kind, id string) testenv.WebSocketMessage {
	t.Helper()

	var msg testenv.WebSocketMessage
	require.NoError(t, testenv.WSReadJSON(t, conn, &msg))
	require.Equal(t, kind, msg.Type, "WebSocket payload: %s", msg.Payload)
	require.Equal(t, id, msg.ID)
	return msg
}
