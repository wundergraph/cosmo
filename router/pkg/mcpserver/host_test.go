package mcpserver

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/cors"
	"go.uber.org/zap"
)

func TestHostStopsWhileAClientHoldsAConnectionThatItNeverUsed(t *testing.T) {
	t.Parallel()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())

	host := NewHost(addr, cors.Config{}, zap.NewNop())
	host.Start()
	var conn net.Conn
	require.Eventually(t, func() bool {
		conn, err = net.Dial("tcp", addr)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	defer func() { _ = conn.Close() }()

	require.NoError(t, host.Stop(context.Background()))
}
