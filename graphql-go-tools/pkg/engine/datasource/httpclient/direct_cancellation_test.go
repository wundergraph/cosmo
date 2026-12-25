package httpclient

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Return the last bytes even if cancellation has already closed the socket.
// A read can complete before the goroutine parsing its result runs again.
type cancelingRead struct {
	src    io.Reader
	cancel func()
}

func (r cancelingRead) Read(p []byte) (int, error) {
	n, err := r.src.Read(p)
	r.cancel()
	return n, err
}

func TestDirectCancelBufferedResponse(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		code        int
		length      int64
	}{
		{"body", okFrame, http.StatusOK, 2},
		{"empty", "HTTP/1.1 204 No Content\r\n\r\n", http.StatusNoContent, 0},
		{"redirect", "HTTP/1.1 307 Temporary Redirect\r\nLocation: /next\r\nContent-Length: 1\r\n\r\n", 0, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			ctx, rc := InjectResponseContext(ctx)
			cause := errors.New("fetch stopped")
			var code, finishes int
			var length int64
			var finishErr error
			tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1, AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
				return req.Context(), attemptFinishFunc(func(status int, size int64, err error) {
					finishes++
					code, length, finishErr = status, size, err
				}), true
			})})
			nc := &scriptedConn{src: cancelingRead{src: strings.NewReader(tc.frame), cancel: func() { cancel(cause) }}}
			queuedConn(tr, "127.0.0.1:99999", nc)
			data, handled, err := tr.DoDirect(ctx, nil, []byte("http://127.0.0.1:99999/q"), []byte("POST"), nil, []byte("query"), 0)
			require.True(t, handled)
			require.ErrorIs(t, err, cause)
			require.EqualError(t, err, `Post "http://127.0.0.1:99999/q": fetch stopped`)
			require.Nil(t, data)
			require.Equal(t, 1, finishes)
			require.Same(t, err, finishErr)
			require.Equal(t, tc.code, code)
			require.Equal(t, tc.length, length)
			require.Equal(t, tc.code, rc.StatusCode)
			require.Equal(t, "/q", rc.Request.URL.Path)
			require.True(t, nc.closed.Load())
			if tc.name == "redirect" {
				// Closing the redirect body drains its missing byte. The socket
				// must already be closed so the drain cannot wait for the peer.
				require.Equal(t, int32(1), nc.closedReads.Load())
			}
			require.Empty(t, tr.hosts)
		})
	}
}

func TestDirectCancelWaitingForSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{MaxConnsPerHost: 1, ResponseHeaderTimeout: time.Hour})
		defer tr.CloseIdleConnections()
		client, server := net.Pipe()
		defer server.Close()
		queuedConn(tr, "host:80", client)
		reader := bufio.NewReader(server)
		type result struct {
			data    []byte
			handled bool
			err     error
		}
		start := func(ctx context.Context, path string) <-chan result {
			done := make(chan result, 1)
			go func() {
				data, handled, err := tr.DoDirect(ctx, nil, []byte("http://host"+path), nil, nil, nil, 0)
				done <- result{data, handled, err}
			}()
			return done
		}
		read := func(path string) {
			req, err := http.ReadRequest(reader)
			require.NoError(t, err)
			require.NoError(t, req.Body.Close())
			require.Equal(t, path, req.URL.Path)
		}
		now := time.Now()
		firstCtx, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		first := start(firstCtx, "/first")
		read("/first")
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		waiter := start(ctx, "/canceled")
		synctest.Wait()
		next := start(t.Context(), "/next")
		synctest.Wait()
		p := tr.hosts[hostKey{addr: "host:80"}]
		require.Equal(t, 3, p.users)
		require.Len(t, p.slots, 1)
		require.Empty(t, next)
		cancel(io.ErrClosedPipe)
		got := <-waiter
		require.True(t, got.handled)
		require.Nil(t, got.data)
		require.ErrorIs(t, got.err, io.ErrClosedPipe)
		require.EqualError(t, got.err, `Get "http://host/canceled": io: read/write on closed pipe`)
		require.Equal(t, 2, p.users)
		require.Len(t, p.slots, 1)
		require.Empty(t, first)
		require.Empty(t, next)
		_, err := io.WriteString(server, okFrame)
		require.NoError(t, err)
		want := result{handled: true, data: []byte("ok")}
		require.Equal(t, want, <-first)
		read("/next")
		// Once the first attempt hands off its socket it cannot close it.
		cancelFirst()
		synctest.Wait()
		require.Empty(t, next)
		_, err = io.WriteString(server, okFrame)
		require.NoError(t, err)
		require.Equal(t, want, <-next)
		require.Equal(t, now, time.Now())
		require.Zero(t, p.users)
		require.Empty(t, p.slots)
		require.Len(t, p.idle, 1)
	})
}

// Observe the point where a limited host would select on the waiter's Done channel.
type admissionContext struct {
	context.Context

	waits int
}

func (c *admissionContext) Done() <-chan struct{} {
	c.waits++
	return c.Context.Done()
}

func TestDirectCancelBeforeAdmission(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ctx, rc := InjectResponseContext(ctx)
	probe := &admissionContext{Context: ctx}
	got, handled, err := tr.DoDirect(probe, nil, []byte("http://host/q"), nil, nil, nil, 0)
	require.True(t, handled)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, got)
	require.Equal(t, "http://host/q", rc.Request.URL.String())
	require.Zero(t, probe.waits)
	require.Empty(t, tr.hosts)
}
