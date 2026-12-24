package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestGraphServerLogsTheSuppliedRequestIDAndFirstForwardedAddress(t *testing.T) {
	logCore, logs := observer.New(zap.DebugLevel)
	r, err := NewRouter(t.Context(),
		WithListenerAddr("127.0.0.1:0"),
		WithDisableUsageTracking(),
		WithBatching(&BatchingConfig{}),
		WithStaticExecutionConfig(routerconfig.GetDefaultConfig()),
		WithAnonymization(&IPAnonymizationConfig{Enabled: false}),
		WithAccessLogs(&AccessLogsConfig{Logger: zap.New(logCore)}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Shutdown(context.Background())) })
	server, err := r.NewServer(t.Context())
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ __typename }"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", "client-request-123")
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 192.0.2.1")
	rec := httptest.NewRecorder()
	server.HttpServer().Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, logs.Len())
	fields := logs.All()[0].ContextMap()
	require.Equal(t, "client-request-123", fields["request_id"])
	require.Equal(t, "203.0.113.7", fields["ip"])
}
