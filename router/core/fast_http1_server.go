package core

import (
	"bufio"
	"cmp"
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wundergraph/cosmo/router/internal/http1"
	"go.uber.org/zap"
)

// http1Listener hands only connections needing the standard parser to net/http.
type http1Listener struct {
	net.Listener
	srv      *server
	ready    chan acceptResult
	start    sync.Once
	workers  sync.WaitGroup
	busy     atomic.Int64 // connections between reading a request and finishing its response
	stopping context.Context
	stop     context.CancelFunc
	abort    context.Context
	cancel   context.CancelFunc
}

type acceptResult struct {
	conn net.Conn
	err  error
}

func newHTTP1Listener(s *server) *http1Listener {
	ctx, stop := context.WithCancel(context.Background())
	abort, cancel := context.WithCancel(context.Background())
	return &http1Listener{
		Listener: s.listener, srv: s, ready: make(chan acceptResult),
		stopping: ctx, stop: stop, abort: abort, cancel: cancel,
	}
}

func (l *http1Listener) Accept() (net.Conn, error) {
	if s := l.srv.httpServer; s.BaseContext != nil || s.ConnContext != nil {
		return l.Listener.Accept()
	}
	l.start.Do(func() { l.workers.Go(l.accept) })
	select {
	case result := <-l.ready:
		return result.conn, result.err
	case <-l.stopping.Done():
		return nil, net.ErrClosed
	}
}

func (l *http1Listener) accept() {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			// Let net/http apply its usual backoff for temporary accept errors.
			select {
			case l.ready <- acceptResult{err: err}:
				continue
			case <-l.stopping.Done():
				return
			}
		}
		l.srv.openConns.Add(1)
		l.workers.Add(1)
		go l.serve(c.(tcpSocket))
	}
}

func (l *http1Listener) Close() error {
	l.stop()
	return l.Listener.Close()
}

// After net/http stops accepting, only the accept loop can add workers.
func (l *http1Listener) wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		l.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	// Like net/http, an expired context is only an error while a request is still in flight;
	// idle connections are already closing.
	if l.busy.Load() == 0 {
		<-done
		return nil
	}
	l.cancel()
	return ctx.Err()
}

type tcpSocket interface {
	net.Conn
	syscall.Conn
	CloseWrite() error
}

// replayConn replays the unread prefix once and keeps the TCP socket available to hijackers.
type replayConn struct {
	tcpSocket
	prefix                       []byte
	headerDeadline, bodyDeadline time.Time
}

// net/http may clear the deadline for a background read instead of repeating an equal body deadline.
func (c *replayConn) SetReadDeadline(t time.Time) error {
	if !c.headerDeadline.IsZero() || !c.bodyDeadline.IsZero() {
		if !t.IsZero() {
			t = cmp.Or(c.headerDeadline, c.bodyDeadline)
		}
		c.headerDeadline = time.Time{}
		if t.IsZero() || t.Equal(c.bodyDeadline) {
			c.bodyDeadline = time.Time{}
		}
	}
	return c.tcpSocket.SetReadDeadline(t)
}

func (c *replayConn) Read(p []byte) (int, error) {
	if len(c.prefix) == 0 {
		return c.tcpSocket.Read(p)
	}
	n := copy(p, c.prefix)
	c.prefix = c.prefix[n:]
	if len(c.prefix) == 0 {
		c.prefix = nil
	}
	return n, nil
}

func deadlineAfter(start time.Time, timeout time.Duration) time.Time {
	if timeout <= 0 {
		return time.Time{}
	}
	return start.Add(timeout)
}

func (l *http1Listener) serve(c tcpSocket) {
	s := l.srv.httpServer
	connCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var active, handling atomic.Bool
	stopAbort := context.AfterFunc(l.abort, func() {
		cancel()
		// Like net/http, let a running handler still answer its client.
		if !handling.Load() {
			_ = c.Close()
		}
	})
	stop := context.AfterFunc(l.stopping, func() {
		if !active.Load() {
			_ = c.Close()
		}
	})
	var w http1.Response
	var handedOff, hijacked bool
	var poll sync.Mutex
	var timer *time.Timer
	onHijack := func() error {
		if !stopAbort() {
			return net.ErrClosed
		}
		// A queued idle-close callback can still run after stop. Keep active
		// set so it cannot close the socket after ownership changes.
		stop()
		l.busy.Add(-1)
		timer.Stop()
		poll.Lock()
		hijacked = true
		poll.Unlock()
		s.ConnState(c, http.StateHijacked)
		l.workers.Done()
		return nil
	}
	defer func() {
		if !hijacked && active.Load() {
			l.busy.Add(-1)
		}
		stop()
		stopAbort()
		if v := recover(); v != nil && v != http.ErrAbortHandler {
			l.srv.logger.Error("panic serving HTTP/1.1 request", zap.Any("panic", v), zap.Stack("stack"))
		}
		if !hijacked {
			if !handedOff {
				_ = c.Close()
				s.ConnState(c, http.StateClosed)
			}
			l.workers.Done()
		}
	}()

	base := context.WithValue(connCtx, http.ServerContextKey, s)
	base = context.WithValue(base, http.LocalAddrContextKey, c.LocalAddr())
	remote := c.RemoteAddr().String()
	headerTimeout := cmp.Or(s.ReadHeaderTimeout, s.ReadTimeout)
	timeout := headerTimeout
	first, post := true, false
	br := bufio.NewReader(c)
	for {
		if active.Swap(false) {
			l.busy.Add(-1)
		}
		started := time.Now()
		if l.stopping.Err() != nil || c.SetReadDeadline(deadlineAfter(started, timeout)) != nil {
			return
		}
		// Like net/http, wait for four bytes on a reused connection and drop
		// up to four stray line endings a client may send after a POST body.
		need := 1
		if !first {
			need = 4
		}
		next, err := br.Peek(need)
		if err != nil {
			return
		}
		if post {
			stray := 0
			for stray < len(next) && (next[stray] == '\r' || next[stray] == '\n') {
				stray++
			}
			_, _ = br.Discard(stray) // stray is within the bytes just peeked.
		}
		l.busy.Add(1)
		active.Store(true)
		// Shutdown may have observed an idle socket while Peek was returning.
		if l.stopping.Err() != nil {
			return
		}
		// Never allocate or wait for the declared body before the request size middleware runs.
		data, _ := br.Peek(br.Buffered())
		req, n := http1.ParseRequest(data, s.MaxHeaderBytes)
		if req == nil {
			if !first {
				// With no WriteTimeout, net/http won't replace a deadline
				// set by the previous handler's ResponseController.
				if c.SetWriteDeadline(time.Time{}) != nil {
					return
				}
				started = time.Now()
			}
			if !stopAbort() {
				return
			}
			replay := &replayConn{
				tcpSocket: c, prefix: data,
				headerDeadline: deadlineAfter(started, headerTimeout),
				bodyDeadline:   deadlineAfter(started, s.ReadTimeout),
			}
			select {
			case l.ready <- acceptResult{conn: replay}:
				handedOff = true
			case <-l.stopping.Done():
			}
			return
		}
		first, post = false, req.Method == http.MethodPost
		_, _ = br.Discard(n) // n is within the bytes just peeked.
		req.RemoteAddr = remote
		if c.SetWriteDeadline(deadlineAfter(time.Now(), s.WriteTimeout)) != nil {
			return
		}
		w.Reset(c, br, req, l.stopping, onHijack)
		ctx, done := context.WithCancel(base)
		w.OnWriteError = done
		// Serialize non-consuming disconnect checks with the transfer of ownership.
		timer = time.AfterFunc(100*time.Millisecond, func() {
			for {
				poll.Lock()
				stop := hijacked || ctx.Err() != nil
				if !stop && disconnected(c) {
					done()
				}
				poll.Unlock()
				if stop {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
		*req = *req.WithContext(ctx)
		handling.Store(true)
		s.Handler.ServeHTTP(&w, req)
		timer.Stop()
		done()
		if hijacked || !w.Finish() {
			return
		}
		handling.Store(false)
		timeout = cmp.Or(s.IdleTimeout, s.ReadTimeout)
	}
}
