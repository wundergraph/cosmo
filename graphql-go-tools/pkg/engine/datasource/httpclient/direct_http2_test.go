package httpclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func http2Server(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(handler)
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func TestDirectHTTP2SameResultAsTheStandardClient(t *testing.T) {
	s := http2Server(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		status, err := strconv.Atoi(r.URL.Query().Get("status"))
		assert.NoError(t, err)
		w.Header().Set("Date", "today")
		w.Header().Add("X-Many", "a")
		w.Header().Add("X-Many", "b")
		if r.URL.Query().Get("trailer") != "" {
			w.Header().Set("Trailer", "X-End")
			defer w.Header().Set("X-End", "end")
		}
		if r.URL.Query().Get("early") != "" {
			w.WriteHeader(http.StatusEarlyHints)
		}
		out := io.Writer(w)
		if r.URL.Query().Get("gzip") != "" {
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			defer z.Close()
			out = z
		}
		w.WriteHeader(status)
		if status != http.StatusNoContent {
			fmt.Fprintf(out, "%s %s %s %q %q %q %d\n", r.Proto, r.Method, r.URL, r.Header["X-Name"], r.Header["Authorization"], r.UserAgent(), r.ContentLength)
			_, _ = out.Write(body)
		}
	})
	direct := &http.Client{Transport: tlsTestTransport(t, s, DirectHTTP1Config{})}
	for _, tc := range []struct{ name, query, method, body string }{
		{"a small request", "status=200", "POST", "{}"},
		{"no request body", "status=200", "POST", ""},
		{"GET", "status=200", "GET", ""},
		{"no response body", "status=204", "POST", "{}"},
		{"an error", "status=503", "POST", "{}"},
		{"a compressed response", "status=200&gzip=1", "POST", "{}"},
		{"trailers", "status=200&trailer=1", "POST", "{}"},
		{"early hints", "status=200&early=1", "POST", "{}"},
		{"bodies of several frames", "status=200", "POST", strings.Repeat("0123456789", 6000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				Body, Status, Proto string
				Header, Trailer     http.Header
				Length              int64
			}
			send := func(client *http.Client) result {
				ctx, rc := InjectResponseContext(t.Context())
				headers := http.Header{"X-Name": {"a", "b"}, "Authorization": {"secret"}}
				data, err := Do(client, ctx, headers, fmt.Appendf(nil, `{"method":%q,"url":"%s/a?%s","body":%q}`, tc.method, s.URL, tc.query, tc.body))
				require.NoError(t, err)
				return result{string(data), rc.Response.Status, rc.Response.Proto, rc.Response.Header, rc.Response.Trailer, rc.Response.ContentLength}
			}
			want := send(s.Client())
			want.Body = strings.ReplaceAll(want.Body, "Go-http-client/1.1", "Go-http-client/2.0")
			require.Equal(t, want, send(direct))
		})
	}
}

func TestDirectHTTP2ManyRequestsOnFewConnections(t *testing.T) {
	var conns atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		_, _ = w.Write(body)
	}))
	s.EnableHTTP2 = true
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	s.StartTLS()
	defer s.Close()
	tr := tlsTestTransport(t, s, DirectHTTP1Config{})
	send := func(i int) {
		// The bodies together are larger than the window of the connection.
		body := strings.Repeat(strconv.Itoa(i%10), 1+i*97%60000)
		ctx, rc := InjectResponseContext(t.Context())
		rc.PoolBody = true
		data, handled, err := tr.DoDirect(ctx, nil, []byte(s.URL), []byte("POST"), nil, []byte(body), time.Minute)
		if assert.NoError(t, err) && assert.True(t, handled) {
			assert.Equal(t, body, string(data))
			rc.Body.Release()
		}
	}
	send(1)
	var group sync.WaitGroup
	for i := range 64 {
		group.Go(func() {
			for j := range 50 {
				send(i*50 + j)
			}
		})
	}
	group.Wait()
	require.LessOrEqual(t, conns.Load(), int32(h2ConnsPerHost))
}

func TestDirectHTTP2CancelAndTimeout(t *testing.T) {
	ended := make(chan struct{}, 3)
	s := http2Server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = io.WriteString(w, "ok")
			return
		case "/headers":
			w.WriteHeader(http.StatusAccepted)
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
		ended <- struct{}{}
	})
	for _, tc := range []struct {
		name, path      string
		cancel          bool
		timeout, header time.Duration
		status          int
		want            error
	}{
		{"canceled", "/", true, 0, 0, 0, context.Canceled},
		{"timeout", "/", false, 100 * time.Millisecond, 0, 0, context.DeadlineExceeded},
		{"timeout while reading the body", "/headers", false, 100 * time.Millisecond, 0, http.StatusAccepted, context.DeadlineExceeded},
		{"timeout of the headers", "/", false, time.Minute, 100 * time.Millisecond, 0, headerTimeoutError{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := tlsTestTransport(t, s, DirectHTTP1Config{ResponseHeaderTimeout: tc.header})
			// Without an open connection, a slow handshake can use up the time before the server gets the request.
			_, _, err := tr.DoDirect(t.Context(), nil, []byte(s.URL+"/ok"), []byte("POST"), nil, []byte("{}"), time.Minute)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				time.AfterFunc(100*time.Millisecond, cancel)
			}
			ctx, rc := InjectResponseContext(ctx)
			_, handled, err := tr.DoDirect(ctx, nil, []byte(s.URL+tc.path), []byte("POST"), nil, []byte("{}"), tc.timeout)
			require.True(t, handled)
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.status, rc.StatusCode)
			<-ended // The server learns about it.
			data, _, err := tr.DoDirect(t.Context(), nil, []byte(s.URL+"/ok"), []byte("POST"), nil, []byte("{}"), time.Minute)
			require.NoError(t, err)
			require.Equal(t, "ok", string(data))
		})
	}
}

// h2Peer is a server that sends exactly the frames of the test.
type h2Peer struct {
	*http2.Framer

	conn net.Conn
	enc  *hpack.Encoder
	buf  bytes.Buffer
}

func (p *h2Peer) headers(id uint32, end bool, fields ...string) {
	p.buf.Reset()
	for i := 0; i < len(fields); i += 2 {
		_ = p.enc.WriteField(hpack.HeaderField{Name: fields[i], Value: fields[i+1]})
	}
	_ = p.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: p.buf.Bytes(), EndHeaders: true, EndStream: end})
}

// request returns the ID of the next complete request.
func (p *h2Peer) request() uint32 {
	for {
		f, err := p.ReadFrame()
		if err != nil {
			return 0
		}
		switch f := f.(type) {
		case *http2.HeadersFrame:
			if f.StreamEnded() {
				return f.StreamID
			}
		case *http2.DataFrame:
			if f.StreamEnded() {
				return f.StreamID
			}
		}
	}
}

// startH2Peer runs serve for each connection with its number, starting at one.
func startH2Peer(t *testing.T, settings []http2.Setting, serve func(p *h2Peer, conn int)) (*DirectHTTP1Transport, string) {
	t.Helper()
	s := httptest.NewUnstartedServer(nil)
	s.StartTLS()
	t.Cleanup(s.Close)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: s.TLS.Certificates, NextProtos: []string{"h2"}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for n := 1; ; n++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := io.ReadFull(conn, make([]byte, len(http2.ClientPreface))); err != nil {
					return
				}
				p := &h2Peer{Framer: http2.NewFramer(conn, conn), conn: conn}
				p.enc = hpack.NewEncoder(&p.buf)
				_ = p.WriteSettings(settings...)
				serve(p, n)
			}()
		}
	}()
	return tlsTestTransport(t, s, DirectHTTP1Config{MaxConnsPerHost: 1}), "https://" + listener.Addr().String()
}

func TestDirectHTTP2SendsUnprocessedRequestsAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		refuse func(p *h2Peer, id uint32)
	}{
		{"GOAWAY before the request", func(p *h2Peer, _ uint32) { _ = p.WriteGoAway(0, http2.ErrCodeNo, nil) }},
		{"refused stream", func(p *h2Peer, id uint32) { _ = p.WriteRSTStream(id, http2.ErrCodeRefusedStream) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			tr, url := startH2Peer(t, nil, func(p *h2Peer, _ int) {
				for {
					id := p.request()
					if id == 0 {
						return
					}
					if requests.Add(1) == 1 {
						tc.refuse(p, id)
						continue
					}
					p.headers(id, false, ":status", "200")
					_ = p.WriteData(id, true, []byte("ok"))
				}
			})
			data, _, err := tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, []byte("{}"), 5*time.Second)
			require.NoError(t, err)
			require.Equal(t, "ok", string(data))
			require.Equal(t, int32(2), requests.Load())
		})
	}
}

func TestDirectHTTP2BadResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(p *h2Peer, id uint32)
		want   string
	}{
		{"the connection closes", func(p *h2Peer, _ uint32) { _ = p.conn.Close() }, "unexpected EOF"},
		{"reset", func(p *h2Peer, id uint32) { _ = p.WriteRSTStream(id, http2.ErrCodeInternal) }, "stream error: stream ID 1; INTERNAL_ERROR"},
		{"the body is too short", func(p *h2Peer, id uint32) {
			p.headers(id, false, ":status", "200", "content-length", "3")
			_ = p.WriteData(id, true, []byte("ok"))
		}, "unexpected EOF"},
		{"the body is too long", func(p *h2Peer, id uint32) {
			p.headers(id, false, ":status", "200", "content-length", "1")
			_ = p.WriteData(id, false, []byte("ok"))
		}, "stream error: stream ID 1; PROTOCOL_ERROR"},
		{"refused after the response started", func(p *h2Peer, id uint32) {
			p.headers(id, false, ":status", "200")
			_ = p.WriteRSTStream(id, http2.ErrCodeRefusedStream)
		}, "stream error: stream ID 1; REFUSED_STREAM"},
		{"a padded frame without padding", func(p *h2Peer, id uint32) {
			p.headers(id, false, ":status", "200")
			_ = p.WriteRawFrame(http2.FrameData, http2.FlagDataPadded, id, nil)
		}, "connection error: PROTOCOL_ERROR"},
		{"no status", func(p *h2Peer, id uint32) { p.headers(id, true, "a", "b") }, "stream error: stream ID 1; PROTOCOL_ERROR"},
		{"data before the headers", func(p *h2Peer, id uint32) { _ = p.WriteData(id, true, []byte("ok")) }, "stream error: stream ID 1; PROTOCOL_ERROR"},
		{"a header with a line break", func(p *h2Peer, id uint32) { p.headers(id, true, ":status", "200", "a", "b\r\nc: d") }, "stream error: stream ID 1; PROTOCOL_ERROR"},
		{"a stream that nobody opened", func(p *h2Peer, _ uint32) { p.headers(7, true, ":status", "200") }, "connection error: PROTOCOL_ERROR"},
		{"a push", func(p *h2Peer, id uint32) {
			_ = p.WritePushPromise(http2.PushPromiseParam{StreamID: id, PromiseID: 2, EndHeaders: true})
		}, "connection error: PROTOCOL_ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, url := startH2Peer(t, nil, func(p *h2Peer, _ int) {
				tc.answer(p, p.request())
				p.request() // Wait for the client to close.
			})
			_, handled, err := tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, []byte("{}"), 5*time.Second)
			require.True(t, handled)
			require.EqualError(t, err, `Post "`+url+`": `+tc.want)
		})
	}
}

func TestDirectHTTP2RespectsTheLimitsOfTheServer(t *testing.T) {
	var active, most atomic.Int32
	settings := []http2.Setting{{ID: http2.SettingMaxConcurrentStreams, Val: 2}, {ID: http2.SettingInitialWindowSize, Val: 10}, {ID: http2.SettingHeaderTableSize, Val: 0}}
	tr, url := startH2Peer(t, settings, func(p *h2Peer, _ int) {
		_ = p.WriteSettingsAck()
		sizes := map[uint32]int{}
		for {
			f, err := p.ReadFrame()
			if err != nil {
				return
			}
			switch f := f.(type) {
			case *http2.HeadersFrame:
				most.Store(max(most.Load(), active.Add(1)))
			case *http2.DataFrame:
				assert.LessOrEqual(t, len(f.Data()), 10)
				sizes[f.StreamID] += len(f.Data())
				if !f.StreamEnded() {
					_ = p.WriteWindowUpdate(f.StreamID, uint32(len(f.Data())))
					continue
				}
				active.Add(-1)
				p.headers(f.StreamID, false, ":status", "200")
				_ = p.WriteData(f.StreamID, true, []byte(strconv.Itoa(sizes[f.StreamID])))
			}
		}
	})
	// The first request learns the settings.
	_, _, err := tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, []byte("{}"), 5*time.Second)
	require.NoError(t, err)
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			data, _, err := tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, make([]byte, 95), 5*time.Second)
			assert.NoError(t, err)
			assert.Equal(t, "95", string(data))
		})
	}
	group.Wait()
	require.Equal(t, int32(2), most.Load())
}

func TestDirectHTTP2ClosesIdleConnections(t *testing.T) {
	closed := make(chan struct{}, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	s.EnableHTTP2 = true
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	s.StartTLS()
	defer s.Close()
	for _, idle := range []time.Duration{50 * time.Millisecond, time.Hour} {
		tr := tlsTestTransport(t, s, DirectHTTP1Config{IdleConnTimeout: idle})
		_, _, err := tr.DoDirect(t.Context(), nil, []byte(s.URL), []byte("POST"), nil, nil, 0)
		require.NoError(t, err)
		if idle == time.Hour {
			tr.CloseIdleConnections()
		}
		<-closed
		require.Eventually(t, func() bool {
			tr.mu.Lock()
			defer tr.mu.Unlock()
			return len(tr.h2Hosts) == 0
		}, time.Second, time.Millisecond)
	}
}

func TestDirectHTTP2WaitingRequestStartsAfterACanceledOne(t *testing.T) {
	settings := []http2.Setting{{ID: http2.SettingMaxConcurrentStreams, Val: 1}}
	tr, url := startH2Peer(t, settings, func(p *h2Peer, _ int) {
		for id := p.request(); id != 0; id = p.request() {
			p.headers(id, true, ":status", "200")
		}
	})
	_, _, err := tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, nil, 5*time.Second)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, http.NoBody)
	require.NoError(t, err)
	key := hostKey{addr: req.URL.Host, https: true}
	c, err := tr.reserveHTTP2(&directAttempt{ctx: t.Context(), req: req}, key)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, _, err := tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, nil, 5*time.Second)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond) // The second request waits for the only stream.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.roundTrip(&directAttempt{ctx: canceled, req: req}, nil, 0)
	require.Equal(t, context.Canceled, err)
	require.NoError(t, <-done)
}

func TestDirectHTTP2ServerThatAllowsNoStreamsGetsNoMoreConnections(t *testing.T) {
	var conns atomic.Int32
	settings := []http2.Setting{{ID: http2.SettingMaxConcurrentStreams, Val: 0}}
	tr, url := startH2Peer(t, settings, func(p *h2Peer, _ int) {
		conns.Add(1)
		for p.request() != 0 {
		}
	})
	tr.cfg.MaxConnsPerHost = 0
	// The first request can be sent before the settings arrive.
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, _, err := tr.DoDirect(ctx, nil, []byte(url), []byte("POST"), nil, nil, 0)
	require.ErrorIs(t, err, context.Canceled)
	_, _, err = tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, nil, 300*time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, int32(1), conns.Load())
}

func TestDirectHTTP2SilentConnectionDoesNotBlockItsHost(t *testing.T) {
	tr, url := startH2Peer(t, nil, func(p *h2Peer, conn int) {
		for id := p.request(); id != 0; id = p.request() {
			if conn > 1 {
				p.headers(id, true, ":status", "200")
			}
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _, err := tr.DoDirect(ctx, nil, []byte(url), []byte("POST"), nil, nil, 0)
		assert.ErrorIs(t, err, context.Canceled)
	}()
	time.Sleep(50 * time.Millisecond)
	_, _, err := tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, nil, 200*time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	// The first request still uses the old connection, and only one is allowed.
	_, _, err = tr.DoDirect(t.Context(), nil, []byte(url), []byte("POST"), nil, nil, 5*time.Second)
	require.NoError(t, err)
	cancel()
	<-first
}

func TestDirectHTTP2RetryUsesHTTP1WhenTheServerWentBackToIt(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, r.Proto)
	}))
	s.StartTLS()
	defer s.Close()
	var tr *DirectHTTP1Transport
	tr = tlsTestTransport(t, s, DirectHTTP1Config{Retry: func(*http.Request) func(*http.Response, error) (time.Duration, bool) {
		return func(*http.Response, error) (time.Duration, bool) {
			tr.http2.Store(s.Listener.Addr().String(), true) // As after a request to an instance with HTTP/2.
			return 0, true
		}
	}})
	data, handled, err := tr.DoDirect(t.Context(), nil, []byte(s.URL), []byte("GET"), nil, nil, 5*time.Second)
	require.NoError(t, err)
	require.True(t, handled)
	require.Equal(t, "HTTP/1.1", string(data))
	require.Equal(t, int32(2), requests.Load())
}
