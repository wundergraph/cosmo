package httpclient

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http/httpproxy"
)

func TestDirectHTTP1Proxy(t *testing.T) {
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "proxy")
	}))
	defer proxyServer.Close()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "http://subgraph.test/", http.StatusTemporaryRedirect)
		case "/fail":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = io.WriteString(w, "subgraph")
		}
	})
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	defer plain.Close()
	defer secure.Close()
	// A loopback address never gets a proxy. 0.0.0.0 reaches the same server and is none.
	plainURL := strings.Replace(plain.URL, "127.0.0.1", "0.0.0.0", 1)
	secureURL := strings.Replace(secure.URL, "127.0.0.1", "0.0.0.0", 1)
	names := map[string]string{port(t, proxyServer.URL): "proxy", port(t, plain.URL): "subgraph", port(t, secure.URL): "subgraph"}

	type result struct {
		body, err string
		dials     []string // Where connections went to, of the direct client and of the fallback.
		direct    int      // Idle connections of the direct client.
	}
	proxied := result{body: "proxy", dials: []string{"proxy"}}
	refused := result{err: "Forbidden", dials: []string{"proxy"}}
	direct := result{body: "subgraph", dials: []string{"subgraph"}, direct: 1}
	env := func(c httpproxy.Config) func(*http.Request) (*url.URL, error) {
		f := c.ProxyFunc()
		return func(r *http.Request) (*url.URL, error) { return f(r.URL) }
	}
	calls := 0
	for _, tc := range []struct {
		name  string
		proxy func(*http.Request) (*url.URL, error)
		url   string
		want  result
	}{
		{"HTTP with HTTP_PROXY", env(httpproxy.Config{HTTPProxy: proxyServer.URL}), plainURL, proxied},
		{"HTTPS with HTTPS_PROXY", env(httpproxy.Config{HTTPSProxy: proxyServer.URL}), secureURL, refused},
		{"HTTP with only HTTPS_PROXY", env(httpproxy.Config{HTTPSProxy: proxyServer.URL}), plainURL, direct},
		{"HTTPS with only HTTP_PROXY", env(httpproxy.Config{HTTPProxy: proxyServer.URL}), secureURL, direct},
		{"only NO_PROXY", env(httpproxy.Config{NoProxy: "example.com"}), plainURL, direct},
		{"an address in NO_PROXY", env(httpproxy.Config{HTTPProxy: proxyServer.URL, NoProxy: "0.0.0.0"}), plainURL, direct},
		{"a network in NO_PROXY", env(httpproxy.Config{HTTPSProxy: proxyServer.URL, NoProxy: "0.0.0.0/8"}), secureURL, direct},
		{"another port in NO_PROXY", env(httpproxy.Config{HTTPProxy: proxyServer.URL, NoProxy: "0.0.0.0:1"}), plainURL, proxied},
		{"a loopback address", env(httpproxy.Config{HTTPProxy: proxyServer.URL}), plain.URL, direct},
		{"a redirect to a host with a proxy", env(httpproxy.Config{HTTPProxy: proxyServer.URL, NoProxy: "0.0.0.0"}), plainURL + "/redirect", result{body: "proxy", dials: []string{"subgraph", "proxy"}}},
		{"a function that fails", func(*http.Request) (*url.URL, error) { return nil, errors.New("unclear") }, plainURL, result{err: "unclear"}},
		{"a function that reads a header", func(r *http.Request) (*url.URL, error) {
			if r.Header.Get("X-Proxy") == "" {
				return nil, nil
			}
			return url.Parse(proxyServer.URL)
		}, plainURL, proxied},
		{"a proxy only for the retry", func(*http.Request) (*url.URL, error) {
			if calls++; calls == 1 {
				return nil, nil
			}
			return url.Parse(proxyServer.URL)
		}, plainURL + "/fail", result{err: errRetryDeclined.Error(), dials: []string{"subgraph"}, direct: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			got := result{}
			tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{
				Proxy: tc.proxy,
				TLS:   &tls.Config{InsecureSkipVerify: true},
				Dialer: &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
					_, p, err := net.SplitHostPort(address)
					mu.Lock()
					defer mu.Unlock()
					got.dials = append(got.dials, names[p])
					return err
				}},
				Retry: func(*http.Request) func(*http.Response, error) (time.Duration, bool) {
					return func(resp *http.Response, _ error) (time.Duration, bool) {
						return 0, resp != nil && resp.StatusCode == http.StatusInternalServerError
					}
				},
			})
			defer tr.CloseIdleConnections()
			body, err := Do(&http.Client{Transport: tr}, t.Context(), nil, fmt.Appendf(nil, `{"url":%q,"header":{"X-Proxy":["yes"]}}`, tc.url))
			got.body = string(body)
			if err != nil {
				var wrapped *url.Error
				require.ErrorAs(t, err, &wrapped)
				got.err = wrapped.Err.Error()
			}
			tr.mu.Lock()
			got.direct = tr.idle
			tr.mu.Unlock()
			require.Equal(t, tc.want, got)
		})
	}
}

// Middleware can change the URL, so the end of the chain has to ask with the request that it gets.
func TestDirectHTTP1ProxyBelowMiddleware(t *testing.T) {
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "proxy got %s for %s", body, r.URL)
	}))
	defer proxyServer.Close()
	f := (&httpproxy.Config{HTTPProxy: proxyServer.URL}).ProxyFunc()
	proxy := func(r *http.Request) (*url.URL, error) { return f(r.URL) }
	tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{Proxy: proxy})
	defer tr.CloseIdleConnections()
	base := &http.Transport{Proxy: proxy}
	defer base.CloseIdleConnections()
	end := tr.RoundTripper(base)
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Host, r.Host = "subgraph.test", ""
		return end.RoundTrip(r)
	})}
	body, err := Do(client, t.Context(), nil, []byte(`{"url":"http://127.0.0.1:1/","body":{"query":"{a}"}}`))
	require.NoError(t, err)
	require.Equal(t, `proxy got {"query":"{a}"} for http://subgraph.test/`, string(body))
}

func BenchmarkProxyDecision(b *testing.B) {
	for _, tc := range []struct {
		name string
		cfg  httpproxy.Config
	}{
		{"only NO_PROXY", httpproxy.Config{NoProxy: "10.0.0.0/8,.svc,.cluster.local"}},
		{"excluded host", httpproxy.Config{HTTPProxy: "http://proxy:3128", NoProxy: "169.254.169.254,10.0.0.0/8,.svc,.cluster.local"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			f := tc.cfg.ProxyFunc()
			u, _ := url.Parse("http://products.shop.svc.cluster.local:4001/graphql")
			b.ReportAllocs()
			for b.Loop() {
				if p, err := f(u); p != nil || err != nil {
					b.Fatal(p, err)
				}
			}
		})
	}
}

func port(t *testing.T, rawURL string) string {
	u, err := url.Parse(rawURL)
	require.NoError(t, err)
	return u.Port()
}
