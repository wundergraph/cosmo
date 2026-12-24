//go:build unix

package core

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/http1"
	"github.com/wundergraph/cosmo/router/pkg/health"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func http1TestServer(t *testing.T, opts httpServerOptions, handler http.HandlerFunc) *server {
	t.Helper()
	opts.addr = "127.0.0.1:0"
	if opts.logger == nil {
		opts.logger = zap.NewNop()
	}
	opts.healthcheck = health.New(&health.Options{Logger: opts.logger})
	opts.healthCheckPath, opts.livenessCheckPath, opts.readinessCheckPath = "/health", "/live", "/ready"
	s, err := newServer(&opts)
	require.NoError(t, err)
	mux := chi.NewRouter()
	mux.Handle("/*", handler)
	s.state.Store(&serverState{mux: mux})
	return s
}

func startHTTP1(t *testing.T, s *server) (net.Conn, *bufio.Reader) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.listenAndServe() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, s.Shutdown(ctx))
		require.NoError(t, <-done)
		require.Eventually(t, func() bool { return s.openConns.Load() == 0 }, time.Second, time.Millisecond)
	})
	c, err := net.DialTimeout("tcp", s.listener.Addr().String(), time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	return c, bufio.NewReader(c)
}

func sendHTTP1(t *testing.T, c net.Conn, wire string) {
	t.Helper()
	n, err := io.WriteString(c, wire)
	require.NoError(t, err)
	require.Equal(t, len(wire), n)
}

func readHTTP1(t *testing.T, br *bufio.Reader, code int) (*http.Response, string) {
	t.Helper()
	res, err := http.ReadResponse(br, nil)
	require.NoError(t, err)
	require.Equal(t, code, res.StatusCode)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	return res, string(body)
}

const http1Post = "POST /graphql HTTP/1.1\r\nHost: localhost\r\n"
const http1Get = "GET /graphql HTTP/1.1\r\nHost: localhost\r\n\r\n"

func TestHTTP1KeepAlive(t *testing.T) {
	large := strings.Repeat("x", 96<<10)
	seen := make(chan *http.Request, 4)
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		_, direct := w.(*http1.Response)
		w.Header().Set("X-Direct", strconv.FormatBool(direct))
		w.Header().Set("Content-Type", "application/json")
		seen <- r
		b, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if string(b) == "large" {
			b = []byte(large)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		n, err := w.Write(b)
		assert.NoError(t, err)
		assert.Equal(t, len(b), n)
	})
	c, br := startHTTP1(t, s)
	var previous *http.Request
	for i, body := range []string{"one", "large", "three"} {
		sendHTTP1(t, c, fmt.Sprintf("%sX-ID: %d\r\nContent-Length: %d\r\n\r\n%s", http1Post, i, len(body), body))
		res, got := readHTTP1(t, br, 200)
		require.False(t, res.Close)
		require.Equal(t, "true", res.Header.Get("X-Direct"))
		require.Equal(t, "application/json", res.Header.Get("Content-Type"))
		if body == "large" {
			body = large
		}
		require.Equal(t, body, got)
		r := <-seen
		require.Equal(t, c.LocalAddr().String(), r.RemoteAddr)
		require.Equal(t, c.RemoteAddr(), r.Context().Value(http.LocalAddrContextKey))
		require.Same(t, s.httpServer, r.Context().Value(http.ServerContextKey))
		require.Eventually(t, func() bool { return r.Context().Err() == context.Canceled }, time.Second, time.Millisecond)
		if previous != nil {
			require.NotSame(t, previous, r)
			require.Equal(t, strconv.Itoa(i-1), previous.Header.Get("X-ID"))
		}
		previous = r
		require.Equal(t, int64(1), s.openConns.Load())
	}

	s.draining.Store(true)
	sendHTTP1(t, c, http1Get)
	res, got := readHTTP1(t, br, 200)
	require.Empty(t, got)
	require.True(t, res.Close)
	require.Equal(t, "true", res.Header.Get("X-Direct"))
	_, err := br.ReadByte()
	require.ErrorIs(t, err, io.EOF)
	select {
	case <-s.drained:
	case <-time.After(time.Second):
		t.Fatal("connection remained open")
	}
}

func TestHTTP1PipelineAndFallback(t *testing.T) {
	const post = http1Post + "Content-Length: 3\r\n\r\n"
	for _, tc := range []struct{ name, wire, want string }{
		{"chunked", http1Post + "Transfer-Encoding: chunked\r\n\r\n3\r\nend\r\n0\r\n\r\n", "end"},
		{"stream", http1Post + "Accept: text/event-stream\r\n\r\n", ""},
		{"multipart", http1Post + "Accept: multipart/mixed\r\n\r\n", ""},
		{"encoded path", "GET /graph%71l HTTP/1.1\r\nHost: localhost\r\n\r\n", ""},
		{"large header", http1Post + "X-Long: " + strings.Repeat("a", 4200) + "\r\n\r\n", ""},
		{"over configured limit", http1Post + "X-Long: " + strings.Repeat("a", 300) + "\r\n\r\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := http1TestServer(t, httpServerOptions{maxHeaderBytes: 256}, func(w http.ResponseWriter, r *http.Request) {
				_, direct := w.(*http1.Response)
				b, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				_, err = fmt.Fprintf(w, "%t %s %s", direct, r.URL.Path, b)
				assert.NoError(t, err)
			})
			c, br := startHTTP1(t, s)
			sendHTTP1(t, c, post+"one"+post+"two"+tc.wire+http1Get)
			for _, want := range []string{"true /graphql one", "true /graphql two", "false /graphql " + tc.want, "false /graphql "} {
				res, got := readHTTP1(t, br, 200)
				require.Equal(t, want, got)
				require.False(t, res.Close)
				require.Equal(t, int64(1), s.openConns.Load())
			}
			s.draining.Store(true)
			sendHTTP1(t, c, http1Get)
			res, got := readHTTP1(t, br, 200)
			require.True(t, res.Close)
			require.Equal(t, "false /graphql ", got)
		})
	}
}

func TestHTTP1PartialBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		expect bool
	}{
		{"partial body without expect continue", false},
		{"expect 100 continue before body", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expect := tc.expect
			entered := make(chan bool, 1)
			s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
				_, direct := w.(*http1.Response)
				entered <- direct
				b, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				_, err = w.Write(b)
				assert.NoError(t, err)
			})
			c, br := startHTTP1(t, s)
			if expect {
				sendHTTP1(t, c, http1Post+"Expect: 100-continue\r\nContent-Length: 6\r\n\r\n")
				_, body := readHTTP1(t, br, 100)
				require.Empty(t, body)
			} else {
				sendHTTP1(t, c, http1Post+"Content-Length: 6\r\n\r\nabc")
			}
			select {
			case direct := <-entered:
				require.False(t, direct)
			case <-time.After(time.Second):
				t.Fatal("handler did not start with a partial body")
			}
			if expect {
				sendHTTP1(t, c, "abc")
			}
			sendHTTP1(t, c, "def")
			_, body := readHTTP1(t, br, 200)
			require.Equal(t, "abcdef", body)
		})
	}
}

func TestHTTP1RejectedRequests(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		code       int
	}{
		{"headers exceed the configured limit", http1Post + "X-Big: " + strings.Repeat("a", 8192) + "\r\n\r\n", 431},
		{"duplicate host header", http1Post + "Host: another\r\n\r\n", 400},
		{"conflicting content lengths", http1Post + "Content-Length: 0\r\nContent-Length: 2\r\n\r\n{}", 400},
		{"invalid byte in header value", http1Post + "X-Bad: \x00\r\n\r\n", 400},
		{"unknown transfer encoding", http1Post + "Transfer-Encoding: unknown\r\n\r\n", 501},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := http1TestServer(t, httpServerOptions{maxHeaderBytes: 512}, func(http.ResponseWriter, *http.Request) { t.Error("unexpected dispatch") })
			c, br := startHTTP1(t, s)
			sendHTTP1(t, c, tc.wire)
			res, body := readHTTP1(t, br, tc.code)
			require.True(t, res.Close)
			want := strconv.Itoa(tc.code) + " " + http.StatusText(tc.code)
			if tc.code == 501 {
				want = "Unsupported transfer encoding"
			}
			require.Equal(t, want, body)
		})
	}
}

func TestHTTP1Hijack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		upgrade bool
	}{
		{"direct handler hijacks the connection", false},
		{"upgrade falls back before hijacking", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upgrade := tc.upgrade
			handoff := make(chan net.Conn, 1)
			s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
				_, direct := w.(*http1.Response)
				assert.Equal(t, !upgrade, direct)
				conn, rw, err := http.NewResponseController(w).Hijack()
				if !assert.NoError(t, err) {
					return
				}
				handoff <- conn
				_, isSocket := conn.(syscall.Conn)
				assert.True(t, isSocket)
				buf := make([]byte, 5)
				_, err = io.ReadFull(rw, buf)
				assert.NoError(t, err)
				assert.Equal(t, "hello", string(buf))
				_, err = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
				assert.NoError(t, err)
				assert.NoError(t, rw.Flush())
			})
			c, br := startHTTP1(t, s)
			wire := http1Get
			if upgrade {
				wire = "GET /graphql HTTP/1.1\r\nHost: localhost\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
			}
			sendHTTP1(t, c, wire+"hello")
			res, _ := readHTTP1(t, br, 101)
			require.Equal(t, "Upgrade", res.Header.Get("Connection"))
			conn := <-handoff
			defer conn.Close()
			require.Eventually(t, func() bool { return s.openConns.Load() == 0 }, time.Second, time.Millisecond)
			require.NoError(t, s.Shutdown(t.Context()))
			sendHTTP1(t, conn, "ok")
			out := make([]byte, 2)
			_, err := io.ReadFull(br, out)
			require.NoError(t, err)
			require.Equal(t, "ok", string(out))
		})
	}
}

func TestHTTP1WriteErrorCancelsTheRequest(t *testing.T) {
	for _, tc := range []struct{ name, wire string }{
		{"direct", http1Get},
		{"standard server", strings.Replace(http1Get, "\r\n\r\n", "\r\nAccept: text/event-stream\r\n\r\n", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan error, 1)
			s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
				// The client stays connected, but never reads the response in time.
				rc := http.NewResponseController(w)
				assert.NoError(t, rc.SetWriteDeadline(time.Now().Add(-time.Second)))
				_, _ = w.Write([]byte("event"))
				assert.ErrorIs(t, rc.Flush(), os.ErrDeadlineExceeded)
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
				done <- r.Context().Err()
			})
			c, _ := startHTTP1(t, s)
			sendHTTP1(t, c, tc.wire)
			require.ErrorIs(t, <-done, context.Canceled)
		})
	}
}

func TestHTTP1Disconnect(t *testing.T) {
	entered := make(chan struct{})
	done := make(chan error, 1)
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		assert.IsType(t, &http1.Response{}, w)
		close(entered)
		select {
		case <-r.Context().Done():
			done <- r.Context().Err()
		case <-time.After(3 * time.Second):
			done <- nil
		}
	})
	c, _ := startHTTP1(t, s)
	sendHTTP1(t, c, http1Get)
	<-entered
	require.NoError(t, c.Close())
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("disconnect did not cancel the request")
	}
	require.True(t, disconnected(new(net.TCPConn)))
}

func TestHTTP1Panic(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"unexpected panic is logged with its stack", "bad request"},
		{"abort handler discards the buffered response without logging", http.ErrAbortHandler},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zap.ErrorLevel)
			s := http1TestServer(t, httpServerOptions{logger: zap.New(core)}, func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte("buffered"))
				assert.NoError(t, err)
				panic(tc.value)
			})
			c, br := startHTTP1(t, s)
			sendHTTP1(t, c, http1Get)
			_, err := br.ReadByte()
			require.ErrorIs(t, err, io.EOF)
			if tc.value == http.ErrAbortHandler {
				require.Zero(t, logs.Len())
				return
			}
			require.Equal(t, 1, logs.Len())
			entry := logs.All()[0]
			require.Equal(t, "panic serving HTTP/1.1 request", entry.Message)
			require.Equal(t, "bad request", entry.ContextMap()["panic"])
			require.NotEmpty(t, entry.ContextMap()["stack"])
		})
	}
}

func TestHTTP1CustomConnectionContext(t *testing.T) {
	type key struct{}
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "value", r.Context().Value(key{}))
		_, direct := w.(*http1.Response)
		assert.False(t, direct)
		w.WriteHeader(204)
	})
	s.httpServer.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, key{}, "value")
	}
	c, br := startHTTP1(t, s)
	sendHTTP1(t, c, http1Get)
	_, body := readHTTP1(t, br, 204)
	require.Empty(t, body)
}

func TestHTTP1AcceptFailure(t *testing.T) {
	s := http1TestServer(t, httpServerOptions{}, nil)
	l := s.listener.(*http1Listener)
	require.NoError(t, l.Listener.Close())
	require.ErrorIs(t, s.listenAndServe(), net.ErrClosed)
	require.NoError(t, l.wait(t.Context()))
}

func TestHTTP1StrayLineEndings(t *testing.T) {
	var direct []bool
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		_, ok := w.(*http1.Response)
		direct = append(direct, ok)
		w.WriteHeader(204)
	})
	c, br := startHTTP1(t, s)
	// Up to four line endings after a POST body are ignored, like net/http does.
	sendHTTP1(t, c, http1Post+"Content-Length: 0\r\n\r\n\r\n\r\n"+http1Get)
	readHTTP1(t, br, 204)
	readHTTP1(t, br, 204)
	require.Equal(t, []bool{true, true}, direct)
	// After other methods they still start the next request, which net/http rejects.
	sendHTTP1(t, c, "\r\n"+http1Get)
	readHTTP1(t, br, 400)
}

func TestHTTP1HandoffIsNotInFlight(t *testing.T) {
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(204)
	})
	c, br := startHTTP1(t, s)
	sendHTTP1(t, c, http1Post+"Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n")
	readHTTP1(t, br, 204)
	l := s.listener.(*http1Listener)
	require.Eventually(t, func() bool { return l.busy.Load() == 0 }, time.Second, time.Millisecond)
}

func TestHTTP1ShutdownWithExpiredContext(t *testing.T) {
	// A reload shuts down with an already expired context; idle keep-alive connections are not an error.
	for range 100 {
		s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(204)
		})
		c, br := startHTTP1(t, s)
		sendHTTP1(t, c, http1Get)
		readHTTP1(t, br, 204)
		l := s.listener.(*http1Listener)
		require.Eventually(t, func() bool { return l.busy.Load() == 0 }, time.Second, time.Millisecond)
		require.Equal(t, int64(1), s.openConns.Load())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.NoError(t, s.Shutdown(ctx))
		_, err := br.ReadByte()
		require.ErrorIs(t, err, io.EOF)
	}
}

func TestHTTP1Shutdown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		force bool
	}{
		{"graceful shutdown waits for the response", false},
		{"forced shutdown cancels the handler", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			force := tc.force
			entered := make(chan struct{})
			release := make(chan struct{})
			finished := make(chan error, 1)
			s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-release:
					w.WriteHeader(204)
				case <-r.Context().Done():
					_, _ = io.WriteString(w, "canceled")
				}
				finished <- r.Context().Err()
			})
			c, br := startHTTP1(t, s)
			sendHTTP1(t, c, http1Get)
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("handler did not start")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.Shutdown(ctx) }()
			<-s.listener.(*http1Listener).stopping.Done()
			require.True(t, s.draining.Load())
			require.Equal(t, int64(1), s.openConns.Load())
			if force {
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
				require.ErrorIs(t, <-finished, context.Canceled)
				res, body := readHTTP1(t, br, 200)
				require.True(t, res.Close)
				require.Equal(t, "canceled", string(body))
			} else {
				close(release)
				res, body := readHTTP1(t, br, 204)
				require.True(t, res.Close)
				require.Empty(t, body)
				require.NoError(t, <-finished)
				require.NoError(t, <-done)
			}
			_, err := br.ReadByte()
			require.ErrorIs(t, err, io.EOF)
		})
	}
}

func TestHTTP1SlowHandlerAndPipeline(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				t.Error("canceled before release")
			}
		}
		_, err := io.WriteString(w, r.URL.Path)
		assert.NoError(t, err)
	})
	c, br := startHTTP1(t, s)
	sendHTTP1(t, c, "GET /slow HTTP/1.1\r\nHost: localhost\r\n\r\n")
	<-entered
	time.Sleep(150 * time.Millisecond)
	sendHTTP1(t, c, http1Get)
	time.Sleep(150 * time.Millisecond)
	close(release)
	for _, path := range []string{"/slow", "/graphql"} {
		_, body := readHTTP1(t, br, 200)
		require.Equal(t, path, body)
	}
}

// scriptedSocket makes the clock and the boundaries between reads deterministic.
type scriptedSocket struct {
	*net.TCPConn
	reads                         []string
	output                        strings.Builder
	readDeadlines, writeDeadlines []time.Time
	failRead, failWrite           bool
	closed                        atomic.Bool
}

func (c *scriptedSocket) LocalAddr() net.Addr  { return &net.TCPAddr{Port: 8080} }
func (c *scriptedSocket) RemoteAddr() net.Addr { return &net.TCPAddr{Port: 1234} }
func (c *scriptedSocket) Read(p []byte) (int, error) {
	if len(c.reads) == 0 {
		return 0, io.EOF
	}
	r := c.reads[0]
	c.reads = c.reads[1:]
	time.Sleep(time.Second)
	return copy(p, r), nil
}
func (c *scriptedSocket) Write(p []byte) (int, error) { return c.output.Write(p) }
func (c *scriptedSocket) SetReadDeadline(t time.Time) error {
	c.readDeadlines = append(c.readDeadlines, t)
	if c.failRead {
		return net.ErrClosed
	}
	return nil
}
func (c *scriptedSocket) SetWriteDeadline(t time.Time) error {
	c.writeDeadlines = append(c.writeDeadlines, t)
	if c.failWrite {
		return net.ErrClosed
	}
	return nil
}
func (c *scriptedSocket) Close() error { c.closed.Store(true); return nil }

func scriptedHTTP1(t *testing.T) *http1Listener {
	t.Helper()
	h := &http.Server{
		ReadTimeout: 12 * time.Second, ReadHeaderTimeout: 4 * time.Second, IdleTimeout: 30 * time.Second,
		WriteTimeout: 8 * time.Second,
		ConnState:    func(_ net.Conn, state http.ConnState) { assert.Equal(t, http.StateClosed, state) },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Date"] = nil
			w.WriteHeader(http.StatusNoContent)
		}),
	}
	return newHTTP1Listener(&server{httpServer: h, logger: zap.NewNop()})
}

func TestHTTP1Deadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		l := scriptedHTTP1(t)
		c := &scriptedSocket{reads: []string{http1Get, http1Get}}
		l.workers.Add(1)
		l.serve(c)
		require.True(t, c.closed.Load())
		require.Equal(t, []time.Time{start.Add(4 * time.Second), start.Add(31 * time.Second), start.Add(32 * time.Second)}, c.readDeadlines)
		require.Equal(t, []time.Time{start.Add(9 * time.Second), start.Add(10 * time.Second)}, c.writeDeadlines)
		require.Equal(t, strings.Repeat("HTTP/1.1 204 No Content\r\n\r\n", 2), c.output.String())
	})
	for _, read := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			l := scriptedHTTP1(t)
			c := &scriptedSocket{reads: []string{http1Get}, failRead: read, failWrite: !read}
			l.workers.Add(1)
			l.serve(c)
			require.True(t, c.closed.Load())
			require.Empty(t, c.output.String())
			require.Len(t, c.readDeadlines, 1)
			if read {
				require.Empty(t, c.writeDeadlines)
			} else {
				require.Len(t, c.writeDeadlines, 1)
			}
		})
	}
}

func TestHTTP1Replay(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			l := scriptedHTTP1(t)
			const partial = http1Post + "Content-Length: 3\r\n\r\na"
			c := &scriptedSocket{reads: []string{partial, "bc"}}
			want := start
			if reuse {
				c.reads = append([]string{http1Get}, c.reads...)
				want = start.Add(2 * time.Second)
			}
			l.workers.Add(1)
			go l.serve(c)
			result := <-l.ready
			require.NoError(t, result.err)
			require.NoError(t, l.wait(t.Context()))
			require.False(t, c.closed.Load())
			replay := result.conn.(*replayConn)
			require.NoError(t, replay.SetReadDeadline(time.Now().Add(4*time.Second)))
			first := make([]byte, 4)
			_, err := io.ReadFull(replay, first)
			require.NoError(t, err)
			require.Equal(t, "POST", string(first))
			require.Equal(t, partial[4:], string(replay.prefix))
			rest, err := io.ReadAll(replay)
			require.NoError(t, err)
			require.Equal(t, partial[4:]+"bc", string(rest))
			require.Nil(t, replay.prefix)
			require.NoError(t, replay.SetReadDeadline(time.Now().Add(12*time.Second)))
			require.NoError(t, replay.SetReadDeadline(time.Time{}))
			require.Equal(t, []time.Time{want.Add(4 * time.Second), want.Add(12 * time.Second), {}}, c.readDeadlines[len(c.readDeadlines)-3:])
		})
	}
}

func TestHTTP1ReplayDeadlineReset(t *testing.T) {
	header := time.Now().Add(time.Minute)
	body := header.Add(time.Minute)
	handler := body.Add(time.Minute)
	for _, tc := range []struct {
		name      string
		body      time.Time
		set, want []time.Time
	}{
		{"clearing before the header discards both deadlines", body,
			[]time.Time{{}, handler}, []time.Time{{}, handler}},
		{"clearing after the header discards the body deadline", body,
			[]time.Time{handler, {}, handler}, []time.Time{header, {}, handler}},
		{"equal deadlines leave the handler in control after the header", header,
			[]time.Time{handler, handler}, []time.Time{header, handler}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := &scriptedSocket{}
			c := &replayConn{tcpSocket: socket, headerDeadline: header, bodyDeadline: tc.body}
			for _, deadline := range tc.set {
				require.NoError(t, c.SetReadDeadline(deadline))
			}
			require.Equal(t, tc.want, socket.readDeadlines)
		})
	}
}

func TestHTTP1ShutdownWhileHandingOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := scriptedHTTP1(t)
		c := &scriptedSocket{reads: []string{http1Post}}
		l.workers.Add(1)
		go l.serve(c)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.False(t, c.closed.Load())
		require.Empty(t, c.reads)
		l.stop()
		require.NoError(t, l.wait(t.Context()))
		require.True(t, c.closed.Load())
		require.Empty(t, c.output.String())
	})
}

// Observe the deadlines installed on the actual TCP socket, including those
// set by net/http after the listener hands off a partial request.
type deadlineListener struct {
	net.Listener
	deadlines chan time.Time
}

func (l deadlineListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &deadlineSocket{c.(tcpSocket), l.deadlines}, nil
}

type deadlineSocket struct {
	tcpSocket
	deadlines chan time.Time
}

func (c *deadlineSocket) SetReadDeadline(d time.Time) error {
	c.deadlines <- d
	return c.tcpSocket.SetReadDeadline(d)
}

func TestHTTP1ReplayServerDeadlines(t *testing.T) {
	for _, tc := range []struct {
		name         string
		header, read time.Duration
	}{
		{"default header timeout inherits the router read timeout", 0, defaultServerReadTimeout},
		{"equal header and read timeouts", 30 * time.Second, 30 * time.Second},
		{"shorter header timeout than read timeout", 10 * time.Second, 30 * time.Second},
		{"header timeout with unlimited body and idle reads", 10 * time.Second, 0},
		{"all read timeouts disabled", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, replay := range []bool{false, true} {
				name := "standard server"
				if replay {
					name = "listener handoff"
				}
				t.Run(name, func(t *testing.T) {
					controllerDeadline := time.Now().Add(2 * time.Hour)
					opts := httpServerOptions{readHeaderTimeout: tc.header, readTimeout: tc.read}
					idle := tc.read
					if tc.read == defaultServerReadTimeout {
						opts = httpServerOptions{}
					} else if tc.read > 0 {
						idle = 3 * time.Minute
						opts.idleTimeout = idle
					}
					readingBody := make(chan struct{})
					s := http1TestServer(t, opts, func(w http.ResponseWriter, r *http.Request) {
						_, direct := w.(*http1.Response)
						assert.False(t, direct)
						if r.Method == http.MethodPost {
							close(readingBody)
							body, err := io.ReadAll(r.Body)
							assert.NoError(t, err)
							assert.Equal(t, "ab", string(body))
							assert.NoError(t, http.NewResponseController(w).SetReadDeadline(controllerDeadline))
						}
						w.WriteHeader(204)
					})
					if tc.read == 0 {
						s.httpServer.ReadTimeout = 0
					}
					l := s.listener.(*http1Listener)
					trace := deadlineListener{l.Listener, make(chan time.Time, 32)}
					if replay {
						l.Listener = trace
					} else {
						s.listener = trace
					}
					start := time.Now()
					c, br := startHTTP1(t, s)
					next := func() time.Time {
						t.Helper()
						select {
						case d := <-trace.deadlines:
							return d
						case <-time.After(2 * time.Second):
							t.Fatal("missing read deadline")
							return time.Time{}
						}
					}
					check := func(d time.Time, timeout time.Duration) {
						t.Helper()
						if timeout == 0 {
							require.Zero(t, d)
							return
						}
						require.False(t, d.Before(start.Add(timeout)))
						require.False(t, d.After(time.Now().Add(timeout)))
					}
					sendHTTP1(t, c, http1Post+"Content-Length: 2\r\n\r\na")
					// All request deadlines have been set. The incomplete body
					// keeps the background read from starting while we inspect them.
					select {
					case <-readingBody:
					case <-time.After(2 * time.Second):
						t.Fatal("handler did not start reading the body")
					}
					header := tc.header
					if header == 0 {
						header = tc.read
					}
					var initial time.Time
					if replay {
						initial = next()
						check(initial, header)
					}
					body := next()
					if header > 0 {
						check(body, header)
						if replay {
							require.Equal(t, initial, body)
						}
						// Some versions of net/http omit a redundant deadline.
						if header != tc.read || len(trace.deadlines) > 0 {
							body = next()
						}
					}
					check(body, tc.read)
					if replay && tc.read > 0 && tc.read != header {
						require.Equal(t, tc.read-header, body.Sub(initial))
					}
					sendHTTP1(t, c, "b")
					res, _ := readHTTP1(t, br, 204)
					require.False(t, res.Close)
					require.Zero(t, next()) // background read after the body
					require.Equal(t, controllerDeadline, next())
					// The server interrupts its background read before becoming idle.
					d := next()
					if !d.IsZero() && d.Before(start) {
						require.Zero(t, next())
						d = next()
					}
					check(d, idle)
					sendHTTP1(t, c, http1Get)
					res, _ = readHTTP1(t, br, 204)
					require.False(t, res.Close)
				})
			}
		})
	}
}

func TestHTTP1EventStreamHandlerOutlivesReadTimeout(t *testing.T) {
	const timeout = 500 * time.Millisecond
	for _, replay := range []bool{false, true} {
		name := "standard server"
		if replay {
			name = "listener handoff"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := http1TestServer(t, httpServerOptions{readTimeout: timeout}, func(w http.ResponseWriter, r *http.Request) {
				_, direct := w.(*http1.Response)
				assert.False(t, direct)
				select {
				case <-r.Context().Done():
					w.WriteHeader(http.StatusRequestTimeout)
				case <-time.After(3 * timeout):
					w.Header().Set("Content-Type", "text/event-stream")
					_, err := io.WriteString(w, "data: complete\n\n")
					assert.NoError(t, err)
				}
			})
			if !replay {
				s.listener = s.listener.(*http1Listener).Listener
			}
			c, br := startHTTP1(t, s)
			sendHTTP1(t, c, "GET /graphql HTTP/1.1\r\nHost: localhost\r\nAccept: text/event-stream\r\n\r\n")
			res, body := readHTTP1(t, br, http.StatusOK)
			require.Equal(t, "text/event-stream", res.Header.Get("Content-Type"))
			require.Equal(t, "data: complete\n\n", body)
		})
	}
}

func TestHTTP1DisabledReadTimeoutKeepsDirectRequestsAlive(t *testing.T) {
	s := http1TestServer(t, httpServerOptions{readHeaderTimeout: time.Minute}, func(w http.ResponseWriter, r *http.Request) {
		assert.IsType(t, &http1.Response{}, w)
		w.WriteHeader(204)
	})
	s.httpServer.ReadTimeout = 0
	c, br := startHTTP1(t, s)
	for range 2 {
		sendHTTP1(t, c, http1Get)
		res, _ := readHTTP1(t, br, 204)
		require.False(t, res.Close)
	}
}

func TestHTTP1UpgradeReadInterruption(t *testing.T) {
	conn := make(chan net.Conn, 1)
	done := make(chan error, 1)
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		c, rw, err := http.NewResponseController(w).Hijack()
		if !assert.NoError(t, err) {
			return
		}
		conn <- c
		_, err = rw.ReadByte()
		done <- err
	})
	c, _ := startHTTP1(t, s)
	sendHTTP1(t, c, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	select {
	case hijacked := <-conn:
		defer hijacked.Close()
		require.IsType(t, &replayConn{}, hijacked)
		require.NoError(t, hijacked.SetReadDeadline(time.Now()))
	case <-time.After(time.Second):
		t.Fatal("upgrade was not hijacked")
	}
	select {
	case err := <-done:
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	case <-time.After(time.Second):
		t.Fatal("hijacked read did not stop")
	}
}

func TestHTTP1Streaming(t *testing.T) {
	const payload = `{"data":1}`
	const event = "event: next\ndata: " + payload + "\n\n"
	const complete = "event: complete\ndata: \n\n"
	const part = deferFirstPartHeader + payload + deferPartBoundary
	const last = deferNextPartHeader + payload + "\r\n" + deferCloseLine
	for _, tc := range []struct {
		name, path, accept string
		direct             bool
		first, rest        string
	}{
		{"query selects events despite JSON accept", "/graphql?wg_sse", "application/json", false, event, complete},
		{"handler selects events after direct dispatch", "/events", "", true, event, complete},
		{"subscription streams with JSON accept", "/graphql", "application/json", true, payload + "\n\n", ""},
		{"deferred response without accept", "/defer", "", true, part, last},
		{"deferred response with wildcard accept", "/defer", "*/*", true, part, last},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
				_, direct := w.(*http1.Response)
				assert.Equal(t, tc.direct, direct)
				ctx := resolve.NewContext(r.Context())
				if r.URL.Path == "/defer" {
					verdict, _ := deferAccept(r)
					assert.Equal(t, deferAcceptCompatible, verdict)
					_, writer, ok := GetDeferResponseWriter(ctx, r, w)
					if !assert.True(t, ok) {
						return
					}
					_, err := writer.Write([]byte(payload))
					assert.NoError(t, err)
					assert.NoError(t, writer.Flush(false))
					<-release
					_, err = writer.Write([]byte(payload))
					assert.NoError(t, err)
					assert.NoError(t, writer.Flush(true))
					return
				}
				if r.URL.Path == "/events" {
					r.Header.Set("Accept", "text/event-stream")
				}
				_, writer, err := GetSubscriptionResponseWriter(ctx, r, w, false, time.Second)
				if !assert.NoError(t, err) {
					return
				}
				_, err = writer.Write([]byte(payload))
				assert.NoError(t, err)
				assert.NoError(t, writer.Flush())
				<-release
				writer.Complete()
			})
			c, br := startHTTP1(t, s)
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			accept := ""
			if tc.accept != "" {
				accept = "Accept: " + tc.accept + "\r\n"
			}
			sendHTTP1(t, c, "GET "+tc.path+" HTTP/1.1\r\nHost: localhost\r\n"+accept+"\r\n")
			res, err := http.ReadResponse(br, nil)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, res.StatusCode)
			require.Equal(t, []string{"chunked"}, res.TransferEncoding)
			first := make([]byte, len(tc.first))
			_, err = io.ReadFull(res.Body, first)
			require.NoError(t, err)
			require.Equal(t, tc.first, string(first))
			unblock()
			rest, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			require.Equal(t, tc.rest, string(rest))
		})
	}
}

type pollingSocket struct {
	*scriptedSocket
	checks int
}

func (c *pollingSocket) SetDeadline(time.Time) error { return nil }
func (c *pollingSocket) SyscallConn() (syscall.RawConn, error) {
	c.checks++
	return connectedSocket{}, nil
}

// Leave the result of the disconnect check at its default, connected.
type connectedSocket struct{ syscall.RawConn }

func (connectedSocket) Control(func(uintptr)) error { return nil }

func TestHTTP1HijackBetweenDisconnectChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := scriptedHTTP1(t)
		c := &pollingSocket{scriptedSocket: &scriptedSocket{reads: []string{http1Get}}}
		l.srv.httpServer.ConnState = func(_ net.Conn, state http.ConnState) {
			assert.Equal(t, http.StateHijacked, state)
		}
		l.srv.httpServer.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The timer has fired and its callback is asleep between checks.
			time.Sleep(150 * time.Millisecond)
			synctest.Wait()
			require.Equal(t, 1, c.checks)
			conn, _, err := http.NewResponseController(w).Hijack()
			require.NoError(t, err)
			require.Same(t, c, conn)
			time.Sleep(200 * time.Millisecond)
			synctest.Wait()
			require.Equal(t, 1, c.checks)
			require.NoError(t, r.Context().Err())
			require.NoError(t, conn.Close())
		})
		l.workers.Add(1)
		l.serve(c)
		require.True(t, c.closed.Load())
	})
}

func TestHTTP1HijackDuringHandler(t *testing.T) {
	ready := make(chan context.Context, 1)
	release := make(chan struct{})
	finished := make(chan struct{})
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		conn, rw, err := http.NewResponseController(w).Hijack()
		if !assert.NoError(t, err) {
			return
		}
		defer conn.Close()
		ready <- r.Context()
		<-release
		_, err = rw.WriteString("ok")
		assert.NoError(t, err)
		assert.NoError(t, rw.Flush())
	})
	c, br := startHTTP1(t, s)
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	sendHTTP1(t, c, http1Get)
	var handler context.Context
	select {
	case handler = <-ready:
	case <-time.After(time.Second):
		t.Fatal("handler did not hijack")
	}
	require.Zero(t, s.openConns.Load())
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	s.drain(ctx, time.Second)
	require.NoError(t, ctx.Err())
	require.NoError(t, s.Shutdown(ctx))
	require.NoError(t, c.(*net.TCPConn).CloseWrite())
	select {
	case <-handler.Done():
		t.Fatal("hijacked connection was still monitored")
	case <-time.After(220 * time.Millisecond):
	}
	unblock()
	data := make([]byte, 2)
	_, err := io.ReadFull(br, data)
	require.NoError(t, err)
	require.Equal(t, "ok", string(data))
	<-finished
	require.Eventually(t, func() bool { return handler.Err() == context.Canceled }, time.Second, time.Millisecond)
	require.Zero(t, s.openConns.Load())
}

func TestHTTP1SwitchWithoutHijacking(t *testing.T) {
	s := http1TestServer(t, httpServerOptions{}, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/switch", r.URL.Path)
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "example")
		w.WriteHeader(http.StatusSwitchingProtocols)
	})
	c, br := startHTTP1(t, s)
	sendHTTP1(t, c, "GET /switch HTTP/1.1\r\nHost: localhost\r\n\r\n"+http1Get)
	res, body := readHTTP1(t, br, 101)
	require.Empty(t, body)
	require.Equal(t, "Upgrade", res.Header.Get("Connection"))
	require.Equal(t, "example", res.Header.Get("Upgrade"))
	_, err := br.ReadByte()
	require.ErrorIs(t, err, io.EOF)
}

func TestHTTP1HandoffWriteDeadline(t *testing.T) {
	for _, fail := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			l := scriptedHTTP1(t)
			l.srv.httpServer.WriteTimeout = 0
			const partial = http1Post + "Content-Length: 3\r\n\r\na"
			c := &scriptedSocket{reads: []string{http1Get, partial, "bc"}}
			override := time.Now().Add(1500 * time.Millisecond)
			l.srv.httpServer.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				assert.NoError(t, http.NewResponseController(w).SetWriteDeadline(override))
				w.Header()["Date"] = nil
				w.WriteHeader(http.StatusNoContent)
				c.failWrite = fail
			})
			l.workers.Add(1)
			go l.serve(c)
			select {
			case result := <-l.ready:
				require.False(t, fail)
				require.NoError(t, result.err)
				require.False(t, c.closed.Load())
				require.True(t, time.Now().After(override))
				wire, err := io.ReadAll(result.conn)
				require.NoError(t, err)
				require.Equal(t, partial+"bc", string(wire))
			case <-time.After(5 * time.Second):
				require.True(t, fail)
				require.True(t, c.closed.Load())
			}
			require.NoError(t, l.wait(t.Context()))
			require.Equal(t, []time.Time{{}, override, {}}, c.writeDeadlines)
			require.Equal(t, "HTTP/1.1 204 No Content\r\n\r\n", c.output.String())
			require.Zero(t, l.busy.Load())
		})
	}
}

func TestHTTP1ShutdownDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := scriptedHTTP1(t)
		c := &scriptedSocket{reads: []string{http1Get}}
		l.srv.httpServer.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("dispatched after idle shutdown")
		})
		l.workers.Add(1)
		go l.serve(c)
		synctest.Wait()
		l.stop()
		synctest.Wait()
		require.True(t, c.closed.Load())
		require.Zero(t, l.busy.Load())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.NoError(t, l.wait(ctx))
		require.Empty(t, c.reads)
		require.Empty(t, c.output.String())
		require.Zero(t, l.busy.Load())
	})
}

func TestHTTP1ShutdownDuringHijack(t *testing.T) {
	for _, force := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			l := scriptedHTTP1(t)
			c := &pollingSocket{scriptedSocket: &scriptedSocket{reads: []string{http1Get}}}
			var states []http.ConnState
			l.srv.httpServer.ConnState = func(_ net.Conn, state http.ConnState) {
				states = append(states, state)
			}
			l.srv.httpServer.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				l.stop()
				if force {
					l.cancel()
				}
				conn, rw, err := http.NewResponseController(w).Hijack()
				synctest.Wait()
				if force {
					require.ErrorIs(t, err, net.ErrClosed)
					require.Nil(t, conn)
					require.Nil(t, rw)
					require.False(t, w.(*http1.Response).Hijacked())
					require.ErrorIs(t, r.Context().Err(), context.Canceled)
					return
				}
				require.NoError(t, err)
				require.Same(t, c, conn)
				require.NotNil(t, rw)
				require.NoError(t, r.Context().Err())
				require.False(t, c.closed.Load())
				require.Zero(t, l.busy.Load())
			})
			l.workers.Add(1)
			l.serve(c)
			require.NoError(t, l.wait(t.Context()))
			require.Zero(t, l.busy.Load())
			if force {
				require.Equal(t, []http.ConnState{http.StateClosed}, states)
				require.True(t, c.closed.Load())
			} else {
				require.Equal(t, []http.ConnState{http.StateHijacked}, states)
				require.False(t, c.closed.Load())
				require.NoError(t, c.Close())
			}
		})
	}
}

func TestHTTP1AbortBeforeHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := scriptedHTTP1(t)
		c := &scriptedSocket{reads: []string{http1Post}}
		l.workers.Add(1)
		go l.serve(c)
		synctest.Wait()
		// Model an Accept racing shutdown. Leave stopping open so the
		// shutdown arm of the handoff select cannot hide delivery of an
		// already aborted connection to the waiting receiver.
		l.cancel()
		synctest.Wait()
		require.True(t, c.closed.Load())
		select {
		case <-l.ready:
			t.Fatal("aborted connection handed off")
		case <-time.After(2 * time.Second):
		}
		require.NoError(t, l.wait(t.Context()))
		require.Zero(t, l.busy.Load())
	})
}
