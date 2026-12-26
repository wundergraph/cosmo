package httpclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testTransport(t *testing.T, cfg DirectHTTP1Config) *DirectHTTP1Transport {
	t.Helper()
	tr := NewDirectHTTP1Transport(&http.Transport{}, cfg)
	t.Cleanup(tr.CloseIdleConnections)
	return tr
}

func TestDirectHTTP1KeepAlive(t *testing.T) {
	var conns atomic.Int32
	payload := strings.Repeat("1234567890", 8800)
	body := strings.Repeat("z", 64000)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "HTTP/1.1", r.Proto)
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/a%2Fb?q=abc", r.RequestURI)
		assert.Equal(t, []string{"first", `a\b`}, r.Header.Values("X-Name"))
		assert.Equal(t, []string{"gzip", "deflate"}, r.Header.Values("Accept-Encoding"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "application/json", r.Header.Get("Accept"))
		assert.Equal(t, int64(len(body)), r.ContentLength)
		in, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, body, string(in))
		w.Header().Set("Retry-After", "12")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(429)
		_, err = io.WriteString(w, payload)
		assert.NoError(t, err)
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1})
	headers := http.Header{"X-Name": {"first"}}
	ctx, rc := InjectResponseContext(t.Context())
	url := []byte(s.URL + "/a%2Fb?q=abc#ignored")
	var retained []byte
	for i := range 5 {
		data, handled, err := tr.DoDirect(ctx, headers, url, []byte("POST"), []byte(`{"X-Name":["a\\b"]}`), []byte(body), 5*time.Second)
		require.NoError(t, err)
		require.True(t, handled)
		require.Equal(t, 429, rc.StatusCode)
		require.Same(t, rc.Request, rc.Response.Request)
		require.Equal(t, "12", rc.Response.Header.Get("Retry-After"))
		require.Equal(t, payload, string(data))
		if i == 0 {
			retained = data
			retained[0] = 'x'
		} else {
			require.Equal(t, "x"+payload[1:], string(retained))
		}
	}

	require.Equal(t, int32(1), conns.Load())
	require.Equal(t, http.Header{"X-Name": {"first"}}, headers)
	p := tr.hosts[hostKey{addr: s.Listener.Addr().String()}]
	require.Len(t, p.idle, 1)
	require.Empty(t, p.slots)
	tr.CloseIdleConnections()
	require.Empty(t, p.idle)
}

func TestDirectHTTP1Fallbacks(t *testing.T) {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	for name, base := range map[string]*http.Transport{
		"proxy":              {Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.test"})},
		"custom dialer":      {DialContext: new(net.Dialer).DialContext},
		"legacy dialer":      {Dial: new(net.Dialer).Dial},
		"disabled keepalive": {DisableKeepAlives: true},
		"http1 disabled":     {Protocols: new(http.Protocols)},
		"cleartext http2":    {Protocols: protocols},
		"default clone":      http.DefaultTransport.(*http.Transport).Clone(),
	} {
		t.Run(name, func(t *testing.T) {
			tr := NewDirectHTTP1Transport(base, DirectHTTP1Config{})
			got, handled, err := tr.DoDirect(t.Context(), nil, []byte("http://127.0.0.1:99999"), []byte("POST"), nil, nil, 0)
			require.NoError(t, err)
			require.False(t, handled)
			require.Nil(t, got)
			require.Empty(t, tr.hosts)
		})
	}
	for _, tr := range []*DirectHTTP1Transport{nil, testTransport(t, DirectHTTP1Config{})} {
		got, handled, err := tr.DoDirect(t.Context(), nil, []byte("ftp://example.test"), nil, nil, nil, 0)
		require.NoError(t, err)
		require.False(t, handled)
		require.Nil(t, got)
	}
}

func TestDirectHTTP1ServerIdleTimeout(t *testing.T) {
	var calls, connections atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "mutation", string(data))
		calls.Add(1)
		_, err = io.WriteString(w, "ok")
		assert.NoError(t, err)
	}))
	s.Config.IdleTimeout = 50 * time.Millisecond
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	tr := testTransport(t, DirectHTTP1Config{})
	for i := range 20 {
		if i > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		data, handled, err := tr.DoDirect(t.Context(), nil, []byte(s.URL), []byte("POST"), nil, []byte("mutation"), time.Second)
		require.NoError(t, err, "POST %d", i)
		require.True(t, handled)
		require.Equal(t, "ok", string(data))
	}
	require.Equal(t, int32(20), calls.Load())
	require.Equal(t, int32(20), connections.Load())
}

func TestDirectHTTP1Idle(t *testing.T) {
	for _, name := range []string{"expiry", "EOF", "unsolicited data"} {
		t.Run(name, func(t *testing.T) {
			cfg := DirectHTTP1Config{}
			if name == "expiry" {
				cfg.IdleConnTimeout = time.Millisecond
			}
			tr := testTransport(t, cfg)
			client, server := net.Pipe()
			defer server.Close()
			queuedConn(tr, "host:80", client)
			switch name {
			case "EOF":
				require.NoError(t, server.Close())
			case "unsolicited data":
				require.NoError(t, server.SetWriteDeadline(time.Now().Add(time.Second)))
				_, err := io.WriteString(server, "HTTP/1.1 200 OK\r\n\r\n")
				require.NoError(t, err)
			}
			require.Eventually(t, func() bool {
				tr.mu.Lock()
				defer tr.mu.Unlock()
				return len(tr.hosts) == 0
			}, time.Second, time.Millisecond)
			if name != "EOF" {
				_, err := server.Read(make([]byte, 1))
				require.ErrorIs(t, err, io.EOF)
			}
		})
	}
}

func TestDirectHTTP1Settings(t *testing.T) {
	tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
	require.NotNil(t, tr.base)
	defaults := DirectHTTP1Config{Dialer: &directDialer, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, MaxIdleConnsPerHost: http.DefaultMaxIdleConnsPerHost, MaxResponseHeaderBytes: 10 << 20}
	require.Equal(t, defaults, tr.cfg)
	base := &http.Transport{MaxConnsPerHost: 6, MaxIdleConnsPerHost: 5, IdleConnTimeout: 4 * time.Second, ResponseHeaderTimeout: 3 * time.Second, MaxResponseHeaderBytes: 1234}
	tr = NewDirectHTTP1Transport(base, DirectHTTP1Config{})
	want := DirectHTTP1Config{Dialer: &directDialer, TLSHandshakeTimeout: 10 * time.Second, MaxConnsPerHost: 6, MaxIdleConnsPerHost: 5, IdleConnTimeout: 4 * time.Second, ResponseHeaderTimeout: 3 * time.Second, MaxResponseHeaderBytes: 1234}
	require.Equal(t, want, tr.cfg)
	base.MaxIdleConnsPerHost = 512
	require.Equal(t, 512, NewDirectHTTP1Transport(base, DirectHTTP1Config{}).cfg.MaxIdleConnsPerHost)
	cfg := DirectHTTP1Config{Dialer: &directDialer, TLSHandshakeTimeout: 10 * time.Second, MaxConnsPerHost: 2, MaxIdleConnsPerHost: 1, IdleConnTimeout: time.Minute, ResponseHeaderTimeout: time.Second, MaxResponseHeaderBytes: 4096}
	tr = NewDirectHTTP1Transport(base, cfg)
	t.Cleanup(tr.CloseIdleConnections)
	require.Equal(t, cfg, tr.cfg)
	require.Same(t, base, tr.base)
	require.Equal(t, &http.Transport{
		MaxConnsPerHost: 6, MaxIdleConnsPerHost: 512, IdleConnTimeout: 4 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second, MaxResponseHeaderBytes: 1234,
	}, base)
	p, release := tr.acquire(hostKey{addr: "host:80"})
	require.Equal(t, 2, cap(p.slots))
	a, b := &scriptedConn{}, &scriptedConn{}
	c := queuedConn(tr, "host:80", a)
	queuedConn(tr, "host:80", b)
	require.True(t, b.closed.Load())
	require.Same(t, c, tr.take(p, time.Time{}))
	require.Nil(t, tr.take(p, time.Time{}))
	require.False(t, a.closed.Load())
	require.Nil(t, p.idle[:1][0])
	tr.put(p, c)
	tr.CloseIdleConnections()
	require.Nil(t, p.idle)
	require.True(t, a.closed.Load())
	require.Same(t, p, tr.hosts[hostKey{addr: "host:80"}])
	release()
	require.Empty(t, tr.hosts)
}

func TestDirectHTTP1FallbackSettings(t *testing.T) {
	require.Equal(t, 30*time.Second, directDialer.Timeout)
	require.Equal(t, 30*time.Second, directDialer.KeepAlive)
	for _, tc := range []struct {
		name string
		cfg  DirectHTTP1Config
		want DirectHTTP1Config
	}{
		{
			name: "defaults",
			want: DirectHTTP1Config{
				Dialer: &directDialer, TLSHandshakeTimeout: 10 * time.Second,
				IdleConnTimeout: 90 * time.Second, MaxIdleConnsPerHost: http.DefaultMaxIdleConnsPerHost,
				MaxResponseHeaderBytes: 10 << 20,
			},
		},
		{
			name: "overrides",
			cfg: DirectHTTP1Config{
				IdleConnTimeout: time.Minute, ResponseHeaderTimeout: 2 * time.Second,
				MaxConnsPerHost: 200, MaxIdleConnsPerHost: 512, MaxResponseHeaderBytes: 4096,
			},
			want: DirectHTTP1Config{
				Dialer: &directDialer, TLSHandshakeTimeout: 10 * time.Second,
				IdleConnTimeout: time.Minute, ResponseHeaderTimeout: 2 * time.Second,
				MaxConnsPerHost: 200, MaxIdleConnsPerHost: 512, MaxResponseHeaderBytes: 4096,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewDirectHTTP1Transport(nil, tc.cfg)
			require.Equal(t, tc.want, tr.cfg)
			base := tr.base
			require.Nil(t, base.Proxy)
			require.NotNil(t, base.DialContext)
			require.True(t, base.ForceAttemptHTTP2)
			require.Equal(t, 10*time.Second, base.TLSHandshakeTimeout)
			require.Equal(t, time.Second, base.ExpectContinueTimeout)
			require.Equal(t, tc.want.IdleConnTimeout, base.IdleConnTimeout)
			require.Equal(t, tc.want.ResponseHeaderTimeout, base.ResponseHeaderTimeout)
			require.Equal(t, tc.want.MaxConnsPerHost, base.MaxConnsPerHost)
			require.Equal(t, tc.want.MaxIdleConnsPerHost, base.MaxIdleConnsPerHost)
			require.Equal(t, tc.want.MaxResponseHeaderBytes, base.MaxResponseHeaderBytes)
		})
	}
}

func TestDirectHTTP1HeaderLimit(t *testing.T) {
	const interim = "HTTP/1.1 103 Early Hints\r\n\r\n"
	const header = "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\n"
	const limit = int64(len(interim + header))
	for _, tc := range []struct {
		name, frame string
		limit       int64
		wantErr     bool
	}{
		{"at limit", interim + header + "data", limit, false},
		{"one over", interim + header + "data", limit - 1, true},
		{"body crosses limit", interim + header + "data", limit + 1, false},
		{"larger than 64 KiB", "HTTP/1.1 200 OK\r\nX-Test: " + strings.Repeat("x", 70000) + "\r\nContent-Length: 4\r\n\r\ndata", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewDirectHTTP1Transport(&http.Transport{MaxResponseHeaderBytes: tc.limit}, DirectHTTP1Config{})
			t.Cleanup(tr.CloseIdleConnections)
			nc := &scriptedConn{src: strings.NewReader(tc.frame)}
			queuedConn(tr, "host:80", nc)
			data, handled, err := tr.DoDirect(t.Context(), nil, []byte("http://host"), []byte("POST"), nil, nil, time.Second)
			require.True(t, handled)
			if tc.wantErr {
				require.EqualError(t, err, `Post "http://host": httpclient: response headers exceed MaxResponseHeaderBytes`)
				require.True(t, nc.closed.Load())
				require.Nil(t, data)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "data", string(data))
		})
	}
}

func TestDirectHTTP1RedirectPolicy(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var starts, ends atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				if r.URL.Path == "/start" {
					starts.Add(1)
					assert.Equal(t, "POST", r.Method)
					assert.Equal(t, "payload", string(body))
					w.Header().Set("Location", "next")
					w.WriteHeader(status)
					return
				}
				ends.Add(1)
				assert.Equal(t, "/next", r.URL.Path)
				if status == 307 || status == 308 {
					assert.Equal(t, "POST", r.Method)
					assert.Equal(t, "payload", string(body))
				} else {
					assert.Equal(t, "GET", r.Method)
					assert.Empty(t, body)
				}
				w.Header().Set("X-Result", "final")
				w.WriteHeader(http.StatusAccepted)
				_, err = io.WriteString(w, "ok")
				assert.NoError(t, err)
			}))
			t.Cleanup(s.Close)
			client := &http.Client{Transport: testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1}), Timeout: 3 * time.Second}
			input := []byte(fmt.Sprintf(`{"url":"%s/start","method":"POST","body":"payload"}`, s.URL))
			ctx, rc := InjectResponseContext(t.Context())
			// A query_params field forces the ordinary path on the same client.
			for i, in := range [][]byte{input, SetInputQueryParams(input, []byte("[]"))} {
				got, err := Do(client, ctx, nil, in)
				require.NoError(t, err)
				require.Equal(t, "ok", string(got))
				require.Equal(t, http.StatusAccepted, rc.StatusCode)
				require.Equal(t, "/start", rc.Request.URL.Path)
				require.Equal(t, "/next", rc.Response.Request.URL.Path)
				require.Equal(t, "final", rc.Response.Header.Get("X-Result"))
				require.Equal(t, int32(i+1), starts.Load())
				require.Equal(t, int32(i+1), ends.Load())
			}
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			_, err := Do(client, ctx, nil, input)
			require.NoError(t, err)
			require.Equal(t, status, rc.StatusCode)
			require.Equal(t, "next", rc.Response.Header.Get("Location"))
			require.Equal(t, int32(3), starts.Load())
			require.Equal(t, int32(2), ends.Load())
		})
	}
}

func TestDirectHTTP1RedirectReleasesHostSlot(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1})
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	origin := httptest.NewUnstartedServer(nil)
	originURL := "http://" + origin.Listener.Addr().String()
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Completing the redirect requires a second request to the original host.
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		got, err := Do(client, ctx, nil, []byte(fmt.Sprintf(`{"url":"%s/second"}`, originURL)))
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, err = w.Write(got)
		assert.NoError(t, err)
	}))
	t.Cleanup(destination.Close)
	origin.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/first" {
			http.Redirect(w, r, destination.URL, http.StatusFound)
			return
		}
		assert.Equal(t, "/second", r.URL.Path)
		_, err := io.WriteString(w, "ok")
		assert.NoError(t, err)
	})
	origin.Start()
	t.Cleanup(origin.Close)

	got, err := Do(client, t.Context(), nil, []byte(fmt.Sprintf(`{"url":"%s/first"}`, originURL)))
	require.NoError(t, err)
	require.Equal(t, "ok", string(got))
}

func TestDirectHTTP1RedirectHopError(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/next", http.StatusFound)
			return
		}
		w.Header().Set("X-Large", strings.Repeat("x", 1024))
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s.Close)
	tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{MaxResponseHeaderBytes: 512})
	t.Cleanup(tr.CloseIdleConnections)
	ctx, rc := InjectResponseContext(t.Context())
	data, handled, err := tr.DoDirect(ctx, nil, []byte(s.URL+"/start"), []byte("GET"), nil, nil, time.Second)
	require.True(t, handled)
	require.Nil(t, data)
	var hop *url.Error
	require.ErrorAs(t, err, &hop)
	require.Same(t, hop, err)
	require.Equal(t, "Get", hop.Op)
	require.Equal(t, s.URL+"/next", hop.URL)
	require.NotErrorAs(t, hop.Err, new(*url.Error))
	require.Zero(t, rc.StatusCode)
	require.Nil(t, rc.Response)
}

func TestDirectHTTP1RedirectLoop(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/again")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(s.Close)
	client := &http.Client{Transport: testTransport(t, DirectHTTP1Config{})}
	ctx, rc := InjectResponseContext(t.Context())
	_, err := Do(client, ctx, nil, []byte(fmt.Sprintf(`{"url":"%s"}`, s.URL)))
	require.EqualError(t, err, `Get "/again": stopped after 10 redirects`)
	require.Equal(t, int32(10), calls.Load())
	require.Zero(t, rc.StatusCode)
	require.Nil(t, rc.Response)
}

func TestDirectHTTP1FallbackRoundTrip(t *testing.T) {
	var connections atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		w.Header().Set("X-Response", "present")
		_, err := io.WriteString(w, "fallback")
		assert.NoError(t, err)
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	client := s.Client()
	base := &http.Transport{TLSClientConfig: client.Transport.(*http.Transport).TLSClientConfig}
	tr := NewDirectHTTP1Transport(base, DirectHTTP1Config{})
	client.Transport = tr
	client.Timeout = 5 * time.Second
	var first *http.Client
	defer client.CloseIdleConnections()
	ctx, rc := InjectResponseContext(t.Context())
	for i, want := range []int32{1, 1, 2} {
		if i == 2 {
			client.CloseIdleConnections()
			client.Timeout = 3 * time.Second
		}
		// A query_params field forces the ordinary path.
		got, err := Do(client, ctx, nil, SetInputQueryParams([]byte(fmt.Sprintf(`{"url":"%s","method":"POST"}`, s.URL)), []byte("[]")))
		require.NoError(t, err)
		require.Equal(t, "fallback", string(got))
		require.Equal(t, 200, rc.StatusCode)
		require.Equal(t, "present", rc.Response.Header.Get("X-Response"))
		require.Equal(t, want, connections.Load())
		require.Same(t, tr, client.Transport)
		fallback := tr.fallback.Load()
		require.NotNil(t, fallback)
		require.Same(t, base, fallback.Transport)
		require.Equal(t, client.Timeout, fallback.Timeout)
		switch i {
		case 0:
			first = fallback
		case 1:
			require.Same(t, first, fallback)
		case 2:
			require.NotSame(t, first, fallback)
			require.Equal(t, 5*time.Second, first.Timeout)
		}
	}
	require.Empty(t, tr.hosts)
}

type scriptedConn struct {
	net.Conn

	src           io.Reader
	dst           bytes.Buffer
	writes        []int
	writeErr      error
	closed        atomic.Bool
	closedReads   atomic.Int32
	deadlines     []time.Time
	failDeadline  int
	peer          net.Conn
	idle, started bool
}

func (c *scriptedConn) Read(p []byte) (int, error) {
	if c.closed.Load() {
		c.closedReads.Add(1)
		return 0, net.ErrClosed
	}
	// Idle reads block on a pipe until take interrupts them. The scripted
	// response becomes readable only after the request is written.
	if c.idle {
		return c.Conn.Read(p)
	}
	c.started = true
	return c.src.Read(p)
}
func (c *scriptedConn) Write(p []byte) (int, error) {
	c.idle, c.started = false, false
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	c.writes = append(c.writes, len(p))
	return c.dst.Write(p)
}
func (c *scriptedConn) Close() error {
	c.closed.Store(true)
	_ = c.peer.Close()
	return c.Conn.Close()
}
func (c *scriptedConn) SetDeadline(deadline time.Time) error { return c.SetReadDeadline(deadline) }
func (c *scriptedConn) SetReadDeadline(deadline time.Time) error {
	c.deadlines = append(c.deadlines, deadline)
	if len(c.deadlines) == c.failDeadline {
		return net.ErrClosed
	}
	if deadline.After(time.Now()) && c.started {
		c.idle = true
	}
	return c.Conn.SetReadDeadline(deadline)
}

func queuedConn(tr *DirectHTTP1Transport, addr string, nc net.Conn) *directConn {
	if mock, ok := nc.(*scriptedConn); ok {
		mock.Conn, mock.peer = net.Pipe()
		mock.idle = true
	}
	c := &directConn{Conn: nc, remaining: math.MaxInt64, ready: make(chan bool, 1), writer: bufio.NewWriter(nc)}
	c.reader = bufio.NewReader(c)
	p, release := tr.acquire(hostKey{addr: addr})
	tr.put(p, c)
	release()
	return c
}

const okFrame = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"

func TestDirectHTTP1Framing(t *testing.T) {
	const payload = `{"ok":1}`
	gz := compressedBody(t, EncodingGzip, payload)
	df := compressedBody(t, EncodingDeflate, payload)
	for _, tc := range []struct {
		name, method, frame string
		code                int
		want                string
		keep                bool
	}{
		{"fixed", "POST", okFrame, 200, "ok", true},
		{"chunk extensions and trailers", "GET", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: X-End\r\n\r\n2;ext=x\r\nhi\r\n3\r\nabc\r\n0\r\nX-End: yes\r\n\r\n", 200, "hiabc", true},
		{"interim gzip", "GET", fmt.Sprintf("HTTP/1.1 103 Early Hints\r\n\r\nHTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 201 Created\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", len(gz), gz), 201, payload, true},
		{"deflate", "POST", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Encoding: deflate\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(df), df), 200, payload, true},
		{"close delimited", "GET", "HTTP/1.1 200 OK\r\n\r\nlast", 200, "last", false},
		{"close", "POST", "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2\r\n\r\nok", 200, "ok", false},
		{"HTTP 1.0", "GET", "HTTP/1.0 200 OK\r\nContent-Length: 2\r\n\r\nok", 200, "ok", false},
		{"HTTP 1.0 keep alive", "GET", "HTTP/1.0 200 OK\r\nConnection: keep-alive\r\nContent-Length: 2\r\n\r\nok", 200, "ok", true},
		{"head", "HEAD", "HTTP/1.1 200 OK\r\nContent-Length: 200\r\n\r\n", 200, "", true},
		{"empty", "GET", "HTTP/1.1 204 No Content\r\n\r\n", 204, "", true},
		{"unchanged", "GET", "HTTP/1.1 304 Not Modified\r\nContent-Length: 200\r\n\r\n", 304, "", true},
		{"excess fixed", "POST", okFrame + "unexpected", 200, "ok", false},
		{"excess empty", "GET", "HTTP/1.1 204 No Content\r\n\r\nx", 204, "", false},
		{"excess chunked", "POST", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\nextra", 200, "", false},
		{"redirect without location", "POST", "HTTP/1.1 302 Found\r\nContent-Length: 0\r\n\r\n", 302, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := testTransport(t, DirectHTTP1Config{ResponseHeaderTimeout: time.Minute})
			var src io.Reader = strings.NewReader(tc.frame)
			if tc.keep {
				src = io.MultiReader(iotest.OneByteReader(src), strings.NewReader(okFrame))
			}
			nc := &scriptedConn{src: src}
			c := queuedConn(tr, "example.test:80", nc)
			ctx, rc := InjectResponseContext(t.Context())
			data, handled, err := tr.DoDirect(ctx, nil, []byte("http://example.test?test"), []byte(tc.method), nil, nil, 0)
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, tc.want, string(data))
			require.Equal(t, !tc.keep, nc.closed.Load())
			require.Equal(t, tc.code, rc.StatusCode)
			require.Equal(t, "/?test", rc.Request.URL.RequestURI())
			if tc.name == "chunk extensions and trailers" {
				require.Equal(t, "yes", rc.Response.Trailer.Get("X-End"))
			}
			if !tc.keep {
				require.Empty(t, tr.hosts)
				return
			}
			p := tr.hosts[hostKey{addr: "example.test:80"}]
			require.Len(t, p.idle, 1)
			require.Same(t, c, p.idle[0])
			next, err := Do(&http.Client{Transport: tr}, ctx, nil, []byte(`{"url":"http://example.test","method":"POST"}`))
			require.NoError(t, err)
			require.Equal(t, "ok", string(next))
			require.Equal(t, tc.want, string(data))
			require.Same(t, c, p.idle[0])
		})
	}
}

func TestDirectHTTP1IncompleteResponse(t *testing.T) {
	// A partial response on a reused connection must close the socket.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.WriteString(w, "fresh")
		assert.NoError(t, err)
	}))
	t.Cleanup(s.Close)
	addr := s.Listener.Addr().String()
	const chunked = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n"
	df := compressedBody(t, EncodingDeflate, "ok")
	for _, tc := range []struct {
		name, frame string
		code        int
		wantErr     string
	}{
		{"status", "HTTP/1.", 0, `malformed HTTP response "HTTP/1."`},
		{"partial headers", "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n", 0, "unexpected EOF"},
		{"interim", "HTTP/1.1 100 Continue\r\n\r\n", 0, "unexpected EOF"},
		{"oversize", "HTTP/1.1 200 OK\r\nX: " + strings.Repeat("x", 512) + "\r\n\r\n", 0, "httpclient: response headers exceed MaxResponseHeaderBytes"},
		{"disagreeing lengths", "HTTP/1.1 200 OK\r\nContent-Length: 1\r\nContent-Length: 3\r\n\r\nabc", 0, `http: message cannot contain multiple Content-Length headers; got ["1" "3"]`},
		{"upgrade", "HTTP/1.1 101 Switching Protocols\r\n\r\n", 0, "httpclient: unexpected response protocol"},
		{"unknown protocol", "HTTP/2.0 200 OK\r\n\r\n", 0, "httpclient: unexpected response protocol"},
		{"invalid status", "HTTP/1.1 099 Bad\r\n\r\n", 0, "httpclient: unexpected response protocol"},
		{"fixed", "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nabc", 200, "unexpected EOF"},
		{"partial chunk", chunked + "5\r\nabc", 200, "unexpected EOF"},
		{"unterminated chunk", chunked + "3\r\nabc\r\n", 200, "unexpected EOF"},
		{"truncated trailer", chunked + "0\r\n", 200, "http: unexpected EOF reading trailer"},
		{"gzip", "HTTP/1.1 200 OK\r\nContent-Length: 300\r\nContent-Encoding: gzip\r\n\r\nnot compressed", 200, "gzip: invalid header"},
		{"deflate missing last chunk", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Encoding: deflate\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", len(df), df), 200, "unexpected EOF"},
		{"deflate missing trailer", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Encoding: deflate\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n", len(df), df), 200, "http: unexpected EOF reading trailer"},
		{"deflate before end", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Encoding: deflate\r\nContent-Length: %d\r\n\r\n%s", len(df)+10, df), 200, "unexpected EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1, MaxResponseHeaderBytes: 512})
			nc := &scriptedConn{src: strings.NewReader(tc.frame)}
			queuedConn(tr, addr, nc)
			ctx, rc := InjectResponseContext(t.Context())
			data, handled, err := tr.DoDirect(ctx, nil, []byte(s.URL), []byte("POST"), nil, nil, time.Second)
			var ue *url.Error
			require.ErrorAs(t, err, &ue)
			require.Equal(t, "Post", ue.Op)
			require.Equal(t, s.URL, ue.URL)
			require.EqualError(t, ue.Err, tc.wantErr)
			require.Equal(t, tc.code, rc.StatusCode)
			require.True(t, handled)
			require.Nil(t, data)
			require.True(t, nc.closed.Load())
			require.Empty(t, tr.hosts)
			data, handled, err = tr.DoDirect(ctx, nil, []byte(s.URL), []byte("POST"), nil, nil, time.Second)
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, 200, rc.StatusCode)
			require.Equal(t, "fresh", string(data))
		})
	}
}

func TestDirectHTTP1SetupErrors(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{})
	ctx, rc := InjectResponseContext(t.Context())
	rc.StatusCode, rc.Response = 200, &http.Response{StatusCode: 200}
	url := []byte("http://127.0.0.1:99999")
	data, handled, err := tr.DoDirect(ctx, nil, url, []byte("POST"), nil, nil, time.Second)
	require.EqualError(t, err, `Post "http://127.0.0.1:99999": dial tcp: address 99999: invalid port`)
	require.Zero(t, rc.StatusCode)
	require.Nil(t, rc.Response)
	require.Equal(t, string(url), rc.Request.URL.String())
	require.Nil(t, data)
	require.True(t, handled)
	for _, tc := range []struct {
		name   string
		body   []byte
		conn   *scriptedConn
		want   error
		status int
	}{
		{"write", make([]byte, 8192), &scriptedConn{writeErr: io.ErrClosedPipe}, io.ErrClosedPipe, 0},
		{"coalesced write", nil, &scriptedConn{writeErr: io.ErrShortWrite}, io.ErrShortWrite, 0},
		{"set deadline", nil, &scriptedConn{failDeadline: 4}, net.ErrClosed, 0},
		{"clear deadline", nil, &scriptedConn{failDeadline: 5, src: strings.NewReader(okFrame)}, net.ErrClosed, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := testTransport(t, DirectHTTP1Config{ResponseHeaderTimeout: time.Minute})
			queuedConn(tr, "host:80", tc.conn)
			ctx, rc := InjectResponseContext(t.Context())
			data, handled, err := tr.DoDirect(ctx, nil, []byte("http://host"), []byte("POST"), nil, tc.body, time.Second)
			require.EqualError(t, err, `Post "http://host": `+tc.want.Error())
			require.Nil(t, data)
			require.True(t, handled)
			require.Equal(t, tc.status, rc.StatusCode)
			require.True(t, tc.conn.closed.Load())
			require.Empty(t, tr.hosts)
		})
	}
}

func TestDirectHTTP1Deadlines(t *testing.T) {
	t.Run("header timeout before any response bytes", func(t *testing.T) {
		tr := testTransport(t, DirectHTTP1Config{ResponseHeaderTimeout: time.Second})
		nc := &scriptedConn{src: iotest.ErrReader(os.ErrDeadlineExceeded)}
		queuedConn(tr, "127.0.0.1:99999", nc)
		ctx, rc := InjectResponseContext(t.Context())
		data, handled, err := tr.DoDirect(ctx, nil, []byte("http://127.0.0.1:99999"), []byte("GET"), nil, nil, 0)
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
		require.True(t, handled)
		require.Zero(t, rc.StatusCode)
		require.Nil(t, data)
		require.True(t, nc.closed.Load())
	})
	t.Run("cancel before reuse", func(t *testing.T) {
		tr := testTransport(t, DirectHTTP1Config{})
		conn := &scriptedConn{src: strings.NewReader(okFrame)}
		queuedConn(tr, "[::1]:80", conn)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, handled, err := tr.DoDirect(ctx, nil, []byte("http://[::1]"), nil, nil, nil, 0)
		require.True(t, handled)
		require.ErrorIs(t, err, context.Canceled)
		require.Zero(t, conn.dst.Len())
		require.Len(t, tr.hosts[hostKey{addr: "[::1]:80"}].idle, 1)
		require.Len(t, tr.hosts, 1)
	})
	t.Run("budget includes waiting for admission", func(t *testing.T) {
		tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1})
		p, release := tr.acquire(hostKey{addr: "host:80"})
		defer release()
		p.slots <- struct{}{}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, handled, err := tr.DoDirect(ctx, nil, []byte("http://host"), nil, nil, nil, 10*time.Millisecond)
		require.True(t, handled)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, ctx.Err())
		require.Len(t, p.slots, 1)
		<-p.slots
	})
	for _, name := range []string{"header", "body", "cancel", "write"} {
		t.Run(name, func(t *testing.T) {
			cfg := DirectHTTP1Config{MaxConnsPerHost: 1}
			timeout := 2 * time.Second
			want := context.DeadlineExceeded
			switch name {
			case "header":
				cfg.ResponseHeaderTimeout = 100 * time.Millisecond
				want = os.ErrDeadlineExceeded
			case "body", "write":
				timeout = 100 * time.Millisecond
			case "cancel":
				want = context.Canceled
			}
			tr := testTransport(t, cfg)
			client, server := net.Pipe()
			defer server.Close()
			queuedConn(tr, "host:80", client)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, _, err := tr.DoDirect(ctx, nil, []byte("http://host"), []byte("POST"), nil, nil, timeout)
				done <- err
			}()
			if name != "write" {
				require.NoError(t, server.SetDeadline(time.Now().Add(time.Second)))
				req, err := http.ReadRequest(bufio.NewReader(server))
				require.NoError(t, err)
				require.Equal(t, "POST", req.Method)
				require.NoError(t, req.Body.Close())
				switch name {
				case "body":
					_, err = io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nx")
				case "header":
					_, err = io.WriteString(server, "HTTP/1.1 100 Continue\r\n\r\n")
				case "cancel":
					cancel()
				}
				require.NoError(t, err)
			}
			require.ErrorIs(t, <-done, want)
			require.Empty(t, tr.hosts)
			_, err := server.Read(make([]byte, 1))
			require.ErrorIs(t, err, io.EOF)
		})
	}
}

func TestDirectHTTP1Concurrent(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.WriteString(w, r.Header.Get("X-Request"))
		assert.NoError(t, err)
	}))
	t.Cleanup(s.Close)
	tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 2})
	headers := http.Header{"X-Base": {"shared"}}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			id := strconv.Itoa(i)
			ctx, rc := InjectResponseContext(t.Context())
			got, handled, err := tr.DoDirect(ctx, headers, []byte(s.URL), nil, []byte(`{"X-Request":["`+id+`"]}`), nil, 3*time.Second)
			assert.NoError(t, err)
			assert.True(t, handled)
			assert.Equal(t, 200, rc.StatusCode)
			assert.Equal(t, id, string(got))
		})
	}
	wg.Wait()
	require.Equal(t, http.Header{"X-Base": {"shared"}}, headers)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	p := tr.hosts[hostKey{addr: s.Listener.Addr().String()}]
	require.NotNil(t, p)
	require.Zero(t, p.users)
	require.Len(t, p.slots, 0)
}

func TestDirectHTTP1ExactDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const idle = 22 * time.Second
		const header = 3 * time.Second
		tr := NewDirectHTTP1Transport(&http.Transport{ResponseHeaderTimeout: header, IdleConnTimeout: idle}, DirectHTTP1Config{})
		defer tr.CloseIdleConnections()
		now := time.Now()
		nc := &scriptedConn{src: strings.NewReader(okFrame)}
		queuedConn(tr, "host:80", nc)
		data, handled, err := tr.DoDirect(t.Context(), nil, []byte("http://host"), []byte("POST"), nil, nil, 0)
		require.NoError(t, err)
		require.True(t, handled)
		require.Equal(t, "ok", string(data))
		require.Equal(t, []time.Time{now.Add(idle), now, {}, now.Add(header), {}, now.Add(idle)}, nc.deadlines)
	})
}

// The server closes an idle connection at the moment the next request arrives.
func TestDirectHTTP1StaleAfterWrite(t *testing.T) {
	for _, tc := range []struct {
		method, headers string
		retried         bool
	}{
		{"GET", "{}", true},
		{"POST", `{"Idempotency-Key":["a"]}`, true},
		{"POST", "{}", false},
	} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })
		var requests atomic.Int32
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				reader := bufio.NewReader(conn)
				for answer := true; ; answer = false {
					req, err := http.ReadRequest(reader)
					if err != nil {
						break
					}
					_, _ = io.Copy(io.Discard, req.Body)
					requests.Add(1)
					if !answer {
						break
					}
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
				}
				_ = conn.Close()
			}
		}()
		tr := testTransport(t, DirectHTTP1Config{})
		do := func() (string, error) {
			data, handled, err := tr.DoDirect(t.Context(), nil, []byte("http://"+ln.Addr().String()), []byte(tc.method), []byte(tc.headers), []byte("{}"), 5*time.Second)
			require.True(t, handled)
			return string(data), err
		}
		data, err := do()
		require.NoError(t, err)
		require.Equal(t, "ok", data)
		data, err = do()
		if tc.retried {
			require.NoError(t, err)
			require.Equal(t, "ok", data)
			require.Equal(t, int32(3), requests.Load())
		} else {
			require.Error(t, err)
			require.Equal(t, "", data)
			require.Equal(t, int32(2), requests.Load())
		}
	}
}

func TestDirectHTTP1StaleBeforeWrite(t *testing.T) {
	for _, failure := range []int{1, 2, 3} {
		tr := testTransport(t, DirectHTTP1Config{})
		p, release := tr.acquire(hostKey{addr: "host:80"})
		mock := &scriptedConn{failDeadline: failure}
		queuedConn(tr, "host:80", mock)
		require.Nil(t, tr.take(p, time.Time{}))
		require.True(t, mock.closed.Load())
		require.Zero(t, mock.dst.Len())
		release()
		require.Empty(t, tr.hosts)
	}
}

func TestDirectHTTP1TimeoutStatus(t *testing.T) {
	for _, partial := range []bool{false, true} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if partial {
				w.Header().Set("Content-Length", "4")
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(http.StatusTooManyRequests)
				_, err := io.WriteString(w, "x")
				assert.NoError(t, err)
				w.(http.Flusher).Flush()
			}
			<-r.Context().Done()
		}))
		t.Cleanup(s.Close)
		client := &http.Client{Transport: testTransport(t, DirectHTTP1Config{}), Timeout: 250 * time.Millisecond}
		input := []byte(fmt.Sprintf(`{"url":"%s","method":"POST"}`, s.URL))
		ctx, rc := InjectResponseContext(t.Context())
		for _, in := range [][]byte{input, SetInputQueryParams(input, []byte("[]"))} {
			*rc = ResponseContext{StatusCode: 404, Request: &http.Request{}, Response: &http.Response{StatusCode: 404}}
			got, err := Do(client, ctx, nil, in)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Nil(t, got)
			require.Equal(t, "POST", rc.Request.Method)
			if partial {
				require.Equal(t, 429, rc.StatusCode)
				require.Equal(t, "3", rc.Response.Header.Get("Retry-After"))
			} else {
				require.Zero(t, rc.StatusCode)
				require.Nil(t, rc.Response)
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			got, err = Do(client, canceled, nil, in)
			require.ErrorIs(t, err, context.Canceled)
			require.Nil(t, got)
			require.Zero(t, rc.StatusCode)
			require.Nil(t, rc.Response)
			require.Equal(t, s.URL, rc.Request.URL.String())
		}
	}
}

func TestDirectHTTP1CancelDuringBody(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{})
	client, server := net.Pipe()
	defer server.Close()
	queuedConn(tr, "host:80", client)
	require.NoError(t, server.SetDeadline(time.Now().Add(2*time.Second)))
	ctx, rc := InjectResponseContext(t.Context())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Do(&http.Client{Transport: tr}, ctx, nil, []byte(`{"url":"http://host"}`))
		done <- err
	}()
	req, err := http.ReadRequest(bufio.NewReader(server))
	require.NoError(t, err)
	require.NoError(t, req.Body.Close())
	_, err = io.WriteString(server, "HTTP/1.1 503 Busy\r\nContent-Length: 3\r\nRetry-After: 6\r\n\r\n")
	require.NoError(t, err)
	// A separate write to the pipe completes only once the body read starts.
	_, err = io.WriteString(server, "x")
	require.NoError(t, err)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.Equal(t, 503, rc.StatusCode)
	require.Equal(t, "6", rc.Response.Header.Get("Retry-After"))
	require.Same(t, rc.Request, rc.Response.Request)
}

func TestDirectHTTP1OrdinaryClient(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s.Close)
	tr := testTransport(t, DirectHTTP1Config{})
	client := &http.Client{Transport: tr}
	resp, err := client.Get(s.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Empty(t, tr.hosts)
}

func TestDirectHTTP1FastDecline(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{})
	ctx := t.Context()
	headers := http.Header{"X-Base": {"value"}}
	for _, tc := range []struct{ url, method string }{
		{"ftp://example.test/graphql", "POST"},
		{"http://example.test/graphql", "PATCH"},
	} {
		rawURL, method := []byte(tc.url), []byte(tc.method)
		allocs := testing.AllocsPerRun(100, func() {
			data, handled, err := tr.DoDirect(ctx, headers, rawURL, method, nil, nil, time.Second)
			if data != nil || handled || err != nil {
				t.Fatalf("unexpected result: %v, %v, %v", data, handled, err)
			}
		})
		require.Zero(t, allocs)
	}
}

func TestDirectHTTP1HeaderWriteError(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{})
	nc := &scriptedConn{writeErr: io.ErrClosedPipe}
	queuedConn(tr, "host:80", nc)
	headers := http.Header{"X-Long": {strings.Repeat("x", 8192)}}
	data, handled, err := tr.DoDirect(t.Context(), headers, []byte("http://host"), []byte("POST"), nil, nil, time.Second)
	require.Nil(t, data)
	require.True(t, handled)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.True(t, nc.closed.Load())
	require.Empty(t, tr.hosts)
}

func TestDirectHTTP1RequestBytes(t *testing.T) {
	for _, tc := range []struct {
		name, method, body string
		agents             []string
		agent              string
	}{
		{"default", "GET", "", nil, "Go-http-client/1.1"},
		{"suppressed", "HEAD", "", []string{""}, ""},
		{"zero length", "POST", "", []string{"agent", "ignored"}, "agent"},
		{"small", "POST", "small", []string{"agent"}, "agent"},
		{"large", "POST", strings.Repeat("x", maxDirectBody), nil, "Go-http-client/1.1"},
		{"get with body", "GET", "payload", nil, "Go-http-client/1.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nc := &scriptedConn{src: strings.NewReader(okFrame)}
			tr := testTransport(t, DirectHTTP1Config{})
			queuedConn(tr, "[::1]:8080", nc)
			headers := http.Header{"X-Name": {"  value  ", "another"}}
			if tc.agents != nil {
				headers["User-Agent"] = tc.agents
			}
			body := []byte(tc.body)
			ctx, rc := InjectResponseContext(t.Context())
			_, handled, err := tr.DoDirect(ctx, headers, []byte("http://[::1]:8080/a%2Fb?raw=1#fragment"), []byte(tc.method), nil, body, time.Second)
			require.True(t, handled)
			require.NoError(t, err)
			require.Equal(t, tc.body, string(body))
			require.Equal(t, http.NoBody, rc.Request.Body)
			require.Nil(t, rc.Request.GetBody)
			if tc.name == "large" {
				require.Equal(t, []int{4096, nc.dst.Len() - 4096}, nc.writes)
			} else {
				require.Equal(t, []int{nc.dst.Len()}, nc.writes)
			}
			reader := bufio.NewReader(&nc.dst)
			req, err := http.ReadRequest(reader)
			require.NoError(t, err)
			require.Equal(t, tc.method, req.Method)
			require.Equal(t, "HTTP/1.1", req.Proto)
			require.Equal(t, "[::1]:8080", req.Host)
			require.Equal(t, "/a%2Fb?raw=1", req.RequestURI)
			expected := http.Header{
				"X-Name":          {"value", "another"},
				"Content-Type":    {"application/json"},
				"Accept":          {"application/json"},
				"Accept-Encoding": {"gzip", "deflate"},
			}
			if tc.agent != "" {
				expected.Set("User-Agent", tc.agent)
			}
			if tc.method == "POST" || len(body) > 0 {
				expected.Set("Content-Length", strconv.Itoa(len(body)))
			}
			require.Equal(t, expected, req.Header)
			got, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.NoError(t, req.Body.Close())
			require.Equal(t, tc.body, string(got))
			require.Zero(t, reader.Buffered())
			require.Zero(t, nc.dst.Len())
		})
	}
}

func TestDirectHTTP1DecodedInput(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{})
	client := &http.Client{Transport: tr}
	conn := &scriptedConn{src: strings.NewReader(okFrame)}
	queuedConn(tr, "example.test:80", conn)
	data, err := Do(client, t.Context(), nil, []byte(`{"url":"http://example.test/invalid\q"}`))
	require.ErrorIs(t, err, jsonparser.MalformedValueError)
	require.Nil(t, data)
	require.Zero(t, conn.dst.Len())

	const input = `{"method":"\u0050OST","url":"http://example.test/with\u0020space","header":{"X-Key":["a\\b"]},"body":"say \"hi\""}`
	data, err = Do(client, t.Context(), nil, []byte(input))
	require.NoError(t, err)
	require.Equal(t, "ok", string(data))
	req, err := http.ReadRequest(bufio.NewReader(&conn.dst))
	require.NoError(t, err)
	require.Equal(t, "POST", req.Method)
	require.Equal(t, "/with%20space", req.RequestURI)
	require.Equal(t, `a\b`, req.Header.Get("X-Key"))
	body, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.NoError(t, req.Body.Close())
	require.Equal(t, `say "hi"`, string(body))
}

func TestDirectHTTP1HeaderOrder(t *testing.T) {
	for _, sz := range []int{1, 8192} {
		t.Run(strconv.Itoa(sz), func(t *testing.T) {
			conn := &scriptedConn{}
			c := &directConn{Conn: conn, writer: bufio.NewWriter(conn)}
			req, ok := buildDirectHTTPRequest(t.Context(), http.Header{
				"Z-Last": {"a", "b"}, "A-First": {"leading"}, "X-Long": {strings.Repeat("x", sz)},
			}, []byte("http://example.test/"), []byte("POST"), nil, nil)
			require.True(t, ok)
			for range 3 {
				conn.dst.Reset()
				require.NoError(t, c.writeRequest(req, nil))
				require.Equal(t, "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 0\r\n"+
					"User-Agent: Go-http-client/1.1\r\nA-First: leading\r\nAccept: application/json\r\n"+
					"Accept-Encoding: gzip\r\nAccept-Encoding: deflate\r\nContent-Type: application/json\r\n"+
					"X-Long: "+strings.Repeat("x", sz)+"\r\nZ-Last: a\r\nZ-Last: b\r\n\r\n", conn.dst.String())
			}
		})
	}
}

func TestDirectHTTP1WriteBoundary(t *testing.T) {
	body := []byte("payload")
	req, ok := buildDirectHTTPRequest(t.Context(), nil, []byte("http://example.test/"), []byte("POST"), nil, body)
	require.True(t, ok)
	want := append(appendDirectHeader(nil, req), body...)
	for _, delta := range []int{0, 1} {
		nc := &scriptedConn{}
		size := len(want) - delta
		c := &directConn{Conn: nc, writer: bufio.NewWriterSize(nc, size)}
		require.NoError(t, c.writeRequest(req, body))
		require.Equal(t, want, nc.dst.Bytes())
		require.Zero(t, c.writer.Buffered())
		if delta == 0 {
			require.Equal(t, []int{size}, nc.writes)
		} else {
			require.Equal(t, []int{size, 1}, nc.writes)
		}
	}
}

func TestDirectHTTP1WithFallback(t *testing.T) {
	var direct atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		_, _ = io.WriteString(w, r.Header.Get("X-Name"))
	}))
	t.Cleanup(s.Close)
	var fallback []string
	client := &http.Client{Transport: testTransport(t, DirectHTTP1Config{}).WithFallback(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		fallback = append(fallback, req.URL.Scheme)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("fallback")), Request: req}, nil
	}))}
	input := func(url string) []byte { return []byte(`{"method":"POST","url":"` + url + `","body":{}}`) }

	headers := http.Header{"X-Name": {"value"}}
	data, err := Do(client, t.Context(), headers, input(s.URL))
	require.NoError(t, err)
	require.Equal(t, "value", string(data))
	require.Equal(t, http.Header{"X-Name": {"value"}, "Accept": {"application/json"}, "Content-Type": {"application/json"}, "Accept-Encoding": {"gzip", "deflate"}}, headers)

	data, err = Do(client, t.Context(), make(http.Header), input("ftp://example.test"))
	require.NoError(t, err)
	require.Equal(t, "fallback", string(data))
	require.Equal(t, []string{"ftp"}, fallback)
	require.Equal(t, int32(1), direct.Load())
}

// The deadline of a request must not end a later one on the same connection.
func TestDirectHTTP1DeadlineEndsWithTheRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := NewDirectHTTP1Transport(&http.Transport{IdleConnTimeout: time.Hour}, DirectHTTP1Config{})
		defer tr.CloseIdleConnections()
		client, server := net.Pipe()
		defer server.Close()
		queuedConn(tr, "host:80", client)
		go func() {
			reader := bufio.NewReader(server)
			for {
				if _, err := http.ReadRequest(reader); err != nil {
					return
				}
				time.Sleep(2 * time.Second)
				_, _ = io.WriteString(server, okFrame)
			}
		}()
		for _, timeout := range []time.Duration{3 * time.Second, 0} {
			data, handled, err := tr.DoDirect(t.Context(), nil, []byte("http://host"), nil, nil, nil, timeout)
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, "ok", string(data))
			time.Sleep(5 * time.Second)
		}
		_, _, err := tr.DoDirect(t.Context(), nil, []byte("http://host"), nil, nil, nil, time.Second)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		time.Sleep(5 * time.Second) // The server still waits.
	})
}

func TestDirectHTTP1WithFallbackClosesIdleConnectionsOfBoth(t *testing.T) {
	closed := make(chan struct{}, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	client := &http.Client{Transport: testTransport(t, DirectHTTP1Config{}).WithFallback(&http.Transport{})}
	resp, err := client.Get(s.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	client.CloseIdleConnections()
	<-closed
}

func TestDirectHTTP1Retry(t *testing.T) {
	type attempt struct {
		status int
		failed bool
	}
	for _, tc := range []struct {
		name     string
		answers  []string // raw responses, one for each connection
		timeout  time.Duration
		delay    time.Duration
		maxRetry int
		want     string
		err      error
		status   int
		attempts []attempt // what the retry function saw
	}{
		{
			name:    "a status and a closed connection are sent again until one succeeds",
			answers: []string{"HTTP/1.1 503 Busy\r\nConnection: close\r\nContent-Length: 4\r\n\r\nbusy", "", okFrame}, maxRetry: 5,
			want: "ok", status: 200, attempts: []attempt{{503, false}, {0, true}},
		},
		{
			name:    "the last failed response is returned",
			answers: []string{"HTTP/1.1 503 Busy\r\nConnection: close\r\nContent-Length: 4\r\n\r\nbusy", "HTTP/1.1 502 Bad\r\nConnection: close\r\nContent-Length: 3\r\n\r\nbad"}, maxRetry: 1,
			want: "bad", status: 502, attempts: []attempt{{503, false}, {502, false}},
		},
		{
			name:    "an incomplete body of a successful response is not sent again",
			answers: []string{"HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nok"}, maxRetry: 5,
			err: io.ErrUnexpectedEOF, status: 200,
		},
		{
			name:    "the timeout ends the wait for the next attempt",
			answers: []string{"HTTP/1.1 503 Busy\r\nConnection: close\r\nContent-Length: 4\r\n\r\nbusy"}, maxRetry: 5, timeout: 200 * time.Millisecond, delay: time.Minute,
			err: context.DeadlineExceeded, attempts: []attempt{{503, false}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer listener.Close()
			go func() {
				for _, answer := range tc.answers {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					_, _ = http.ReadRequest(bufio.NewReader(conn))
					_, _ = io.WriteString(conn, answer)
					_ = conn.Close()
				}
			}()
			var seen []attempt
			tr := testTransport(t, DirectHTTP1Config{Retry: func(*http.Request) func(*http.Response, error) (time.Duration, bool) {
				return func(resp *http.Response, err error) (time.Duration, bool) {
					a := attempt{failed: err != nil}
					if resp != nil {
						a.status = resp.StatusCode
					}
					seen = append(seen, a)
					return tc.delay, len(seen) <= tc.maxRetry
				}
			}})
			ctx, rc := InjectResponseContext(t.Context())
			data, handled, err := tr.DoDirect(ctx, nil, []byte("http://"+listener.Addr().String()), []byte("POST"), nil, []byte("{}"), tc.timeout)
			require.True(t, handled)
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.want, string(data))
			require.Equal(t, tc.status, rc.StatusCode)
			require.Equal(t, tc.attempts, seen)
		})
	}
}

func TestDirectHTTP1RetryEndsWithTheRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer s.Close()
	tr := testTransport(t, DirectHTTP1Config{Retry: func(*http.Request) func(*http.Response, error) (time.Duration, bool) {
		return func(*http.Response, error) (time.Duration, bool) {
			cancel()
			return time.Hour, true
		}
	}})
	ctx, rc := InjectResponseContext(ctx)
	_, handled, err := tr.DoDirect(ctx, nil, []byte(s.URL), []byte("POST"), nil, nil, 0)
	require.True(t, handled)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 0, rc.StatusCode) // The caller gets nothing of the failed attempt.
}

func TestDirectHTTP1MaxIdleConnsOfAllHosts(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{MaxIdleConns: 1})
	idle := func() (hosts []string) {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		for addr, p := range tr.hosts {
			for range p.idle {
				hosts = append(hosts, addr.addr)
			}
		}
		return hosts
	}
	for range 3 {
		s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer s.Close()
		_, handled, err := tr.DoDirect(t.Context(), nil, []byte(s.URL), []byte("POST"), nil, nil, 0)
		require.NoError(t, err)
		require.True(t, handled)
		// The connection that was used last stays.
		require.Equal(t, []string{s.Listener.Addr().String()}, idle())
	}
	tr.CloseIdleConnections()
	require.Empty(t, idle())
}

func TestDirectHTTP1NegativeMaxIdleConnsKeepsNoConnection(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer s.Close()
	tr := testTransport(t, DirectHTTP1Config{MaxIdleConns: -1})
	_, handled, err := tr.DoDirect(t.Context(), nil, []byte(s.URL), []byte("POST"), nil, nil, 0)
	require.NoError(t, err)
	require.True(t, handled)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	require.Equal(t, 0, tr.idle)
}

func TestDirectHTTP1Declines(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	refused := "http://" + listener.Addr().String()
	require.NoError(t, listener.Close())
	for _, tc := range []struct {
		name     string
		fallback bool
		body     []byte
		handled  bool
	}{
		{"a refused connection to a local host is an error", false, nil, true},
		{"the fallback gets a refused connection to a local host", true, nil, false},
		{"the fallback gets a large body", false, make([]byte, maxDirectBody+1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			running := 0
			tr := testTransport(t, DirectHTTP1Config{LocalhostFallback: tc.fallback, AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
				running++
				return req.Context(), attemptFinishFunc(func(int, int64, error) { running-- }), true
			})})
			defer func() { require.Equal(t, 0, running) }()
			_, handled, err := tr.DoDirect(t.Context(), nil, []byte(refused), []byte("POST"), nil, tc.body, 0)
			require.Equal(t, tc.handled, handled)
			require.Equal(t, tc.handled, err != nil)
		})
	}
}

// A hop needs the retries and the hooks of the fallback, like the first request.
func TestDirectHTTP1FallbackFollowsRedirects(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://other.test/", http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	var hops []string
	client := &http.Client{Transport: testTransport(t, DirectHTTP1Config{}).WithFallback(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		hops = append(hops, req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("other")), Request: req}, nil
	}))}
	data, err := Do(client, t.Context(), nil, []byte(`{"method":"POST","url":"`+s.URL+`","body":{}}`))
	require.NoError(t, err)
	require.Equal(t, "other", string(data))
	require.Equal(t, []string{"http://other.test/"}, hops)
}

func tlsTestTransport(t *testing.T, s *httptest.Server, cfg DirectHTTP1Config) *DirectHTTP1Transport {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	cfg.TLS = &tls.Config{RootCAs: pool}
	return testTransport(t, cfg)
}

func TestDirectHTTP1TLS(t *testing.T) {
	var conns, requests atomic.Int32
	payload := strings.Repeat("a", 50000)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, "HTTP/1.1", r.Proto)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		_, _ = w.Write(body)
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	s.StartTLS()
	defer s.Close()
	tr := tlsTestTransport(t, s, DirectHTTP1Config{})
	for range 3 {
		data, handled, err := tr.DoDirect(t.Context(), nil, []byte(s.URL), []byte("POST"), nil, []byte(payload), 5*time.Second)
		require.NoError(t, err)
		require.True(t, handled)
		require.Equal(t, payload, string(data))
	}
	require.Equal(t, int32(3), requests.Load())
	require.Equal(t, int32(1), conns.Load())
}

func TestDirectHTTP1TLSErrors(t *testing.T) {
	secure := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer secure.Close()
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer plain.Close()
	send := func(url string) error {
		_, handled, err := testTransport(t, DirectHTTP1Config{}).DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, nil, 0)
		require.True(t, handled)
		return err
	}
	var untrusted *tls.CertificateVerificationError
	require.ErrorAs(t, send(secure.URL), &untrusted)
	require.ErrorIs(t, send(strings.Replace(plain.URL, "http", "https", 1)), http.ErrSchemeMismatch)
}
