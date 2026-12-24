package core

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
)

func TestConnectionLimitsAcrossReload(t *testing.T) {
	options := DefaultSubgraphTransportOptions()
	options.MaxConnsPerHost = 20
	options.SubgraphMap["stock"] = &TransportRequestOptions{MaxConnsPerHost: 7}
	options.SubgraphMap["cart"] = &TransportRequestOptions{MaxConnsPerHost: 6}
	r, registry := newMetricsRouter(t, routerconfig.GetDefaultConfig(), WithSubgraphTransportOptions(options))
	limits := func() []promSample { return scrapeSamples(t, registry, "router_http_client_max_connections") }
	initial := []promSample{
		{map[string]string{}, 20},
		{map[string]string{"wg_subgraph_name": "stock"}, 7},
		{map[string]string{"wg_subgraph_name": "cart"}, 6},
	}
	require.ElementsMatch(t, initial, limits())

	// Keep a connection open on a transport that the next build removes.
	conn, peer := net.Pipe()
	t.Cleanup(func() { require.NoError(t, peer.Close()) })
	dial := r.traceDialer.WrapDial(func(context.Context, string, string) (net.Conn, error) {
		return conn, nil
	}, "cart")
	tracked, err := dial(t.Context(), "tcp", "cart.local:8080")
	require.NoError(t, err)
	active := func(want float64) {
		t.Helper()
		labels := map[string]string{"wg_subgraph_name": "cart", "server_address": "cart.local", "server_port": "8080"}
		require.Equal(t, []promSample{{labels, want}}, scrapeSamples(t, registry, "router_http_client_active_connections"))
	}
	active(1)

	options.MaxConnsPerHost = 15
	options.SubgraphMap["stock"].MaxConnsPerHost = 0
	delete(options.SubgraphMap, "cart")
	invalid := routerconfig.GetDefaultConfig()
	invalid.Subgraphs = []*nodev1.Subgraph{{Id: "1", Name: "stock", RoutingUrl: "http://stock:bad"}}
	require.EqualError(t, r.newServer(t.Context(), &routerconfig.Response{Config: invalid}), `failed to parse subgraph url 'http://stock:bad': parse "http://stock:bad": invalid port ":bad" after host`)
	require.ElementsMatch(t, initial, limits())
	active(1)

	reload := func() {
		t.Helper()
		require.NoError(t, r.newServer(t.Context(), &routerconfig.Response{Config: routerconfig.GetDefaultConfig()}))
	}
	reload()
	require.Equal(t, []promSample{{map[string]string{}, 15}}, limits())
	active(1)
	options.MaxConnsPerHost = 0
	reload()
	require.Empty(t, limits())
	active(1)
	require.NoError(t, tracked.Close())
	active(0)
	options.SubgraphMap["stock"].MaxConnsPerHost = 4
	reload()
	require.Equal(t, []promSample{{map[string]string{"wg_subgraph_name": "stock"}, 4}}, limits())
}
