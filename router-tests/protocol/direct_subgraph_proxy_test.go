package integration

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/controlplane/configpoller"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
)

// A network can allow connections only through the proxy, so one that goes past it is a security problem.
func TestDirectHTTP1ProxyFromEnvironment(t *testing.T) {
	const variable = "TEST_DIRECT_PROXY"
	if mode := os.Getenv(variable); mode != "" {
		testProxyFromEnvironment(t, strings.HasPrefix(mode, "https"), strings.HasSuffix(mode, "middleware"))
		return
	}
	for _, mode := range []string{"http", "https", "http with middleware", "https with middleware"} {
		t.Run(mode, func(t *testing.T) {
			// net/http reads the variables only once in each process.
			cmd := exec.Command(os.Args[0], "-test.run=^TestDirectHTTP1ProxyFromEnvironment$", "-test.timeout=60s")
			cmd.Env = append(os.Environ(), variable+"="+mode)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, string(output))
		})
	}
}

func testProxyFromEnvironment(t *testing.T, secure, middleware bool) {
	// The first attempt of each request fails, so that all of them are sent twice.
	var mu sync.Mutex
	var proxied, requests, fromProxy, connections, direct []string
	add := func(list *[]string, value string) {
		mu.Lock()
		defer mu.Unlock()
		*list = append(*list, value)
	}
	attempts := make(map[string]int)
	start := func(connections, requests *[]string) *httptest.Server {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			add(requests, r.Host)
			mu.Lock()
			attempts[r.Host]++
			failed := attempts[r.Host]%2 == 1
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch {
			case failed:
				w.WriteHeader(http.StatusServiceUnavailable)
			case strings.Contains(string(body), "employee"):
				_, _ = io.WriteString(w, `{"data":{"employee":{"id":1}}}`)
			case strings.Contains(string(body), "productTypes"):
				_, _ = io.WriteString(w, `{"data":{"productTypes":[{"__typename":"Consultancy"}]}}`)
			default:
				_, _ = io.WriteString(w, `{"data":{"headerValue":"direct"}}`)
			}
		}))
		s.Config.ConnState = func(c net.Conn, state http.ConnState) {
			if state == http.StateNew {
				add(connections, c.RemoteAddr().String())
			}
		}
		if secure {
			s.StartTLS()
		} else {
			s.Start()
		}
		t.Cleanup(s.Close)
		return s
	}
	var directConnections []string
	subgraph, excluded := start(&connections, &requests), start(&directConnections, &direct)

	// The proxy sends everything to the one subgraph and remembers the connections that it opened.
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, subgraph.Listener.Addr().String())
		if err == nil {
			add(&fromProxy, c.LocalAddr().String())
		}
		return c, err
	}
	upstream := &http.Transport{DialContext: dial}
	defer upstream.CloseIdleConnections()
	forward := &httputil.ReverseProxy{Rewrite: func(*httputil.ProxyRequest) {}, Transport: upstream}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		add(&proxied, r.Method+" "+r.Host)
		if r.Method != http.MethodConnect {
			forward.ServeHTTP(w, r)
			return
		}
		out, err := dial(r.Context(), "tcp", "")
		if !assert.NoError(t, err) {
			return
		}
		in, _, err := w.(http.Hijacker).Hijack()
		if !assert.NoError(t, err) {
			return
		}
		_, _ = io.WriteString(in, "HTTP/1.1 200 OK\r\n\r\n")
		go func() {
			_, _ = io.Copy(out, in)
			_ = out.Close()
		}()
		_, _ = io.Copy(in, out)
		_ = in.Close()
	}))
	defer proxy.Close()

	// A loopback address never gets a proxy. 0.0.0.0 is none, and reaches the same listener.
	_, port, err := net.SplitHostPort(subgraph.Listener.Addr().String())
	require.NoError(t, err)
	_, excludedPort, err := net.SplitHostPort(excluded.Listener.Addr().String())
	require.NoError(t, err)
	const unknown = "employees.needs-proxy.test" // Only the proxy can resolve it.
	reachable, excludedHost := "0.0.0.0:"+port, "0.0.0.0:"+excludedPort
	scheme := "http"
	if secure {
		scheme = "https"
	}
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", excludedHost)

	options := []core.Option{
		core.WithProxy(http.ProxyFromEnvironment),
		core.WithTLSConfig(config.TLSConfiguration{Client: config.HTTPClientTLSConfiguration{All: config.HTTPTLSClientCertConfiguration{
			TLSClientCertConfiguration: config.TLSClientCertConfiguration{InsecureSkipCaVerification: true},
		}}}),
		core.WithSubgraphRetryOptions(true, "", 1, time.Millisecond, time.Millisecond, "true",
			func(int, *http.Request, *http.Response, time.Duration, error) {}),
	}
	if middleware {
		options = append(options, core.WithSubgraphCircuitBreakerOptions(core.NewSubgraphCircuitBreakerOptions(config.TrafficShapingRules{
			All: config.GlobalSubgraphRequestRule{CircuitBreaker: config.CircuitBreaker{
				Enabled: true, ErrorThresholdPercentage: 100, RequestThreshold: 1000, SleepWindow: time.Second, HalfOpenAttempts: 1,
				RequiredSuccessfulAttempts: 1, RollingDuration: 10 * time.Second, NumBuckets: 10, ExecutionTimeout: time.Minute, MaxConcurrentRequests: -1,
			}},
		})))
	}
	poller := ConfigPollerMock{ready: make(chan struct{})}
	testenv.Run(t, &testenv.Config{
		NoRetryClient:  true,
		RouterOptions:  options,
		LogObservation: testenv.LogObservationConfig{Enabled: true, LogLevel: zapcore.InfoLevel},
		ModifyRouterConfig: func(c *nodev1.RouterConfig) {
			hosts := map[string]string{"employees": unknown, "products": reachable, "test1": excludedHost}
			names := make(map[string]string)
			for _, s := range c.Subgraphs {
				names[s.Id] = s.Name
			}
			for _, d := range c.EngineConfig.DatasourceConfigurations {
				if host := hosts[names[d.Id]]; host != "" {
					d.CustomGraphql.Fetch.Url.StaticVariableContent = scheme + "://" + host + "/graphql"
				}
			}
		},
		RouterConfig: &testenv.RouterConfig{ConfigPollerFactory: func(c *nodev1.RouterConfig) configpoller.ConfigPoller {
			poller.initConfig = c
			return &poller
		}},
	}, func(t *testing.T, env *testenv.Environment) {
		var wantProxied, wantRequests, wantDirect []string
		check := func(muxes int) {
			t.Helper()
			for _, q := range [][2]string{
				{`{employee(id: 1) { id }}`, `{"data":{"employee":{"id":1}}}`},
				{`{productTypes { __typename }}`, `{"data":{"productTypes":[{"__typename":"Consultancy"}]}}`},
				{`{headerValue(name: "x")}`, `{"data":{"headerValue":"direct"}}`},
			} {
				require.Equal(t, q[1], env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: q[0]}).Body)
			}
			if secure {
				// Both attempts use the same tunnel.
				wantProxied = append(wantProxied, "CONNECT "+unknown+":443", "CONNECT "+reachable)
			} else {
				wantProxied = append(wantProxied, "POST "+unknown, "POST "+unknown, "POST "+reachable, "POST "+reachable)
			}
			wantRequests = append(wantRequests, unknown, unknown, reachable, reachable)
			wantDirect = append(wantDirect, excludedHost, excludedHost)
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, wantProxied, proxied)
			require.Equal(t, wantRequests, requests)
			require.Equal(t, fromProxy, connections)
			require.Equal(t, wantDirect, direct)
			require.Len(t, directConnections, muxes)
		}
		check(1)
		<-poller.ready
		poller.initConfig.Version = "updated"
		require.NoError(t, poller.updateConfig(&routerconfig.Response{Config: poller.initConfig}))
		check(2) // The new graph mux has its own connections.
		require.Zero(t, env.Observer().FilterMessage("Using standard HTTP transport for subgraph requests").Len())
	})
}
