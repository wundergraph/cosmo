package grpcremote

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/subgraphtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func TestSubgraphTimeUnaryClientInterceptor(t *testing.T) {
	t.Parallel()

	t.Run("records the duration of a successful unary call on the request tracker", func(t *testing.T) {
		t.Parallel()

		tracker := subgraphtime.NewTracker()
		ctx := subgraphtime.WithTracker(context.Background(), tracker)
		interceptor := subgraphTimeUnaryClientInterceptor()

		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			time.Sleep(5 * time.Millisecond)
			return nil
		}
		require.NoError(t, interceptor(ctx, "/service/Method", nil, nil, nil, invoker))

		require.GreaterOrEqual(t, tracker.Stop(time.Now()), 5*time.Millisecond)
	})

	t.Run("records the duration of a failed unary call and preserves its error code", func(t *testing.T) {
		t.Parallel()

		tracker := subgraphtime.NewTracker()
		ctx := subgraphtime.WithTracker(context.Background(), tracker)
		interceptor := subgraphTimeUnaryClientInterceptor()

		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			time.Sleep(5 * time.Millisecond)
			return status.Error(codes.Unavailable, "down")
		}
		err := interceptor(ctx, "/service/Method", nil, nil, nil, invoker)

		require.Equal(t, codes.Unavailable, status.Code(err))
		require.GreaterOrEqual(t, tracker.Stop(time.Now()), 5*time.Millisecond)
	})

	t.Run("invokes the unary call when the context has no tracker", func(t *testing.T) {
		t.Parallel()

		called := false
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			called = true
			return nil
		}
		require.NoError(t, subgraphTimeUnaryClientInterceptor()(context.Background(), "/service/Method", nil, nil, nil, invoker))
		require.True(t, called)
	})
}

func TestRemoteGRPCProviderTracksUnaryCallsOnlyWhenRouterOverheadIsEnabled(t *testing.T) {
	t.Parallel()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		time.Sleep(5 * time.Millisecond)
		return handler(ctx, req)
	}))
	healthpb.RegisterHealthServer(server, health.NewServer())
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{"the default provider leaves the request tracker untouched", false},
		{"the provider records unary call time when router overhead is enabled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider, err := NewRemoteGRPCProvider(RemoteGRPCProviderConfig{
				Endpoint:            listener.Addr().String(),
				TrackRouterOverhead: tc.enabled,
			})
			require.NoError(t, err)
			require.NoError(t, provider.Start(context.Background()))
			t.Cleanup(func() { _ = provider.Stop() })

			tracker := subgraphtime.NewTracker()
			ctx := subgraphtime.WithTracker(context.Background(), tracker)

			_, err = healthpb.NewHealthClient(provider.GetClient()).Check(ctx, &healthpb.HealthCheckRequest{})
			require.NoError(t, err)

			if tc.enabled {
				require.GreaterOrEqual(t, tracker.Stop(time.Now()), 5*time.Millisecond)
			} else {
				require.Zero(t, tracker.Stop(time.Now()))
			}
		})
	}
}
