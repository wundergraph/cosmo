package integration

import (
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"go.uber.org/goleak"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestRouterSupervisor(t *testing.T) {
	_, err := reloadAndStopRouter(t, &testenv.Config{})
	require.NoError(t, err)
}

type failingAccessLogSink struct {
	io.Writer
	err error
}

func (s failingAccessLogSink) Sync() error { return s.err }

func TestRouterSupervisorReloadAfterAccessLogFailure(t *testing.T) {
	sink := failingAccessLogSink{Writer: io.Discard, err: errors.New("access log unavailable")}
	env, err := reloadAndStopRouter(t, &testenv.Config{
		AccessLogger:   zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), sink, zap.InfoLevel)),
		LogObservation: testenv.LogObservationConfig{Enabled: true, LogLevel: zap.InfoLevel},
	})
	require.ErrorIs(t, err, sink.err)
	require.Equal(t, 2, env.Observer().FilterMessage("Router started").Len())
	warnings := env.Observer().FilterMessage("Failed to flush access logs").All()
	require.Len(t, warnings, 1)
	require.Equal(t, zap.WarnLevel, warnings[0].Level)
	require.Equal(t, "failed to flush access logs: access log unavailable", warnings[0].ContextMap()["error"])
}

func reloadAndStopRouter(t *testing.T, cfg *testenv.Config) (*testenv.Environment, error) {
	t.Helper()
	defer goleak.VerifyNone(t,
		// Freeport, spawned by init
		goleak.IgnoreTopFunction("github.com/wundergraph/cosmo/router-tests/freeport.checkFreedPorts"),
		// HTTPTest server I can't close if I want to keep the problematic goroutine open for the test
		goleak.IgnoreAnyFunction("net/http.(*conn).serve"),
	)

	xEnv, err := testenv.CreateTestSupervisorEnv(t, cfg)
	require.NoError(t, err)
	defer xEnv.Shutdown()

	stopped := make(chan error, 1)
	go func() {
		stopped <- xEnv.RouterSupervisor.Start()
	}()

	// Ready 1
	err = xEnv.WaitForServer(t.Context(), xEnv.RouterURL+"/health/ready", 2000, 30)
	require.NoError(t, err, "ready 1 timed out")

	// Reload the router
	xEnv.RouterSupervisor.Reload()
	if cfg.LogObservation.Enabled {
		// A readiness probe can still reach the old server during a reload.
		require.Eventually(t, func() bool {
			return len(stopped) > 0 || xEnv.Observer().FilterMessage("Router started").Len() == 2
		}, 10*time.Second, 10*time.Millisecond)
		select {
		case err := <-stopped:
			t.Fatalf("supervisor exited on reload: %v", err)
		default:
		}
	}

	// Ready 2
	err = xEnv.WaitForServer(t.Context(), xEnv.RouterURL+"/health/ready", 2000, 30)
	require.NoError(t, err, "ready 2 timed out")

	// Shutdown the router and all the httptest servers
	xEnv.RouterSupervisor.Stop()
	return xEnv, <-stopped
}
