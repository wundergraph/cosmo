package httpclient

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type attemptTracerFunc func(*http.Request) (context.Context, DirectAttemptFinishHook, bool)

func (f attemptTracerFunc) StartDirectAttempt(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
	return f(req)
}

type attemptFinishFunc func(int, int64, error)

func (f attemptFinishFunc) OnDirectFinish(status int, length int64, err error) {
	f(status, length, err)
}

func TestDirectAttemptRetry(t *testing.T) {
	type traceKey struct{}
	var events []string
	var requests []*http.Request
	var first *http.Response
	headers := http.Header{"X-Tenant": {"original"}}
	const target = "http://host?key=one#client"
	input := []byte(`{"url":"http://host?key=one#client","method":"POST","header":{"X-Key":["extra"]},"body":{"id":1}}`)
	ctx, rc := InjectResponseContext(t.Context())
	tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1, AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
		requests = append(requests, req)
		id := len(requests)
		events = append(events, fmt.Sprintf("start %d", id))
		require.Equal(t, "POST", req.Method)
		require.Equal(t, target, req.URL.String())
		require.Equal(t, int64(8), req.ContentLength)
		require.Equal(t, http.NoBody, req.Body)
		require.Nil(t, req.GetBody)
		require.Equal(t, "original", req.Header.Get("X-Tenant"))
		require.Equal(t, "extra", req.Header.Get("X-Key"))
		require.Empty(t, req.Header.Values("Traceparent"))
		require.Equal(t, &ResponseContext{}, GetResponseContext(req.Context()))
		_, hasDeadline := req.Context().Deadline()
		require.True(t, hasDeadline)
		req.Header.Set("Traceparent", fmt.Sprint(id))
		return context.WithValue(req.Context(), traceKey{}, id), attemptFinishFunc(func(status int, length int64, err error) {
			events = append(events, fmt.Sprintf("finish %d %d %d", id, status, length))
			require.NoError(t, err)
			require.Same(t, rc.Response, GetResponseContext(req.Context()).Response)
			require.Equal(t, id, rc.Response.Request.Context().Value(traceKey{}))
			clear(req.Header)
		}), true
	})})
	busy := &scriptedConn{src: strings.NewReader("HTTP/1.1 503 Busy\r\nRetry-After: 6\r\nConnection: close\r\nContent-Length: 4\r\n\r\nbusy")}
	ok := &scriptedConn{src: strings.NewReader("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nok\r\n0\r\n\r\n")}
	queuedConn(tr, "host:80", busy)
	client := &http.Client{Timeout: time.Minute, Transport: directStub{
		attempt: func(ctx context.Context, base http.Header, rawURL, method, extra, body []byte, timeout time.Duration) ([]byte, bool, error) {
			var doer DirectHTTP1Doer = tr
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			rc := GetResponseContext(ctx)
			require.NotNil(t, rc)
			data, handled, err := doer.DoDirect(ctx, base, rawURL, method, extra, body, 0)
			require.True(t, handled)
			require.NoError(t, err)
			require.Equal(t, "busy", string(data))
			require.Equal(t, 503, rc.StatusCode)
			require.Equal(t, "6", rc.Response.Header.Get("Retry-After"))
			first = rc.Response
			events = append(events, "retry")
			require.Empty(t, tr.hosts)
			queuedConn(tr, "host:80", ok)
			return doer.DoDirect(ctx, base, rawURL, method, extra, body, 0)
		},
	}}
	got, err := Do(client, ctx, headers, input)
	require.NoError(t, err)
	clear(input)
	require.Equal(t, "ok", string(got))
	require.Equal(t, []string{"start 1", "finish 1 503 4", "retry", "start 2", "finish 2 200 -1"}, events)
	require.Equal(t, http.Header{
		"X-Tenant":        {"original"},
		"X-Key":           {"extra"},
		"Accept":          {"application/json"},
		"Accept-Encoding": {"gzip", "deflate"},
		"Content-Type":    {"application/json"},
	}, headers)
	require.Equal(t, 200, rc.StatusCode)
	require.Same(t, rc.Response.Request, rc.Request)
	require.Same(t, GetResponseContext(requests[1].Context()).Response, rc.Response)
	require.Equal(t, int64(-1), rc.Response.ContentLength)
	require.Equal(t, "", rc.Response.Header.Get("Retry-After"))
	require.Same(t, first, GetResponseContext(first.Request.Context()).Response)
	require.Equal(t, 503, GetResponseContext(requests[0].Context()).StatusCode)
	for i, conn := range []*scriptedConn{busy, ok} {
		sent, err := http.ReadRequest(bufio.NewReader(&conn.dst))
		require.NoError(t, err)
		body, err := io.ReadAll(sent.Body)
		require.NoError(t, sent.Body.Close())
		require.NoError(t, err)
		require.Equal(t, `{"id":1}`, string(body))
		require.Equal(t, "/?key=one", sent.RequestURI)
		require.Equal(t, fmt.Sprint(i+1), sent.Header.Get("Traceparent"))
		stored := GetResponseContext(requests[i].Context()).Response.Request
		require.Equal(t, target, stored.URL.String())
		require.Equal(t, fmt.Sprint(i+1), stored.Header.Get("Traceparent"))
	}
}

func TestDirectAttemptContext(t *testing.T) {
	for _, name := range []string{"nil", "shadowed"} {
		t.Run(name, func(t *testing.T) {
			ctx, parent := InjectResponseContext(t.Context())
			var attempt *ResponseContext
			finishes := 0
			tr := testTransport(t, DirectHTTP1Config{AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
				attempt = GetResponseContext(req.Context())
				var next context.Context
				if name == "shadowed" {
					next, _ = InjectResponseContext(req.Context())
				}
				return next, attemptFinishFunc(func(status int, length int64, err error) {
					finishes++
					require.NoError(t, err)
					require.Equal(t, 200, status)
					require.Equal(t, int64(42), length)
				}), true
			})})
			queuedConn(tr, "host:80", &scriptedConn{src: strings.NewReader("HTTP/1.1 200 OK\r\nContent-Length: 42\r\nConnection: close\r\n\r\n")})
			data, handled, err := tr.DoDirect(ctx, nil, []byte("http://host/q"), []byte("HEAD"), nil, nil, time.Minute)
			require.NoError(t, err)
			require.True(t, handled)
			require.Empty(t, data)
			require.Equal(t, 1, finishes)
			require.Equal(t, 200, parent.StatusCode)
			require.Same(t, attempt.Response, parent.Response)
			require.Same(t, attempt.Request, parent.Request)
			require.Same(t, attempt, GetResponseContext(parent.Request.Context()))
			_, hasDeadline := parent.Request.Context().Deadline()
			require.True(t, hasDeadline)
		})
	}
}

func TestDirectAttemptNoFinishHook(t *testing.T) {
	type key struct{}
	for _, name := range []string{"unchanged", "derived"} {
		t.Run(name, func(t *testing.T) {
			var traceReq *http.Request
			tr := testTransport(t, DirectHTTP1Config{AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
				traceReq = req
				if name == "derived" {
					req.Header.Set("Traceparent", "sample")
					return context.WithValue(req.Context(), key{}, "value"), nil, true
				}
				return req.Context(), nil, true
			})})
			queuedConn(tr, "host:80", &scriptedConn{src: strings.NewReader("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")})
			ctx, rc := InjectResponseContext(t.Context())
			data, handled, err := tr.DoDirect(ctx, nil, []byte("http://host/q"), nil, nil, nil, 0)
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, "ok", string(data))
			require.Equal(t, 200, rc.StatusCode)
			require.Same(t, rc.Request, rc.Response.Request)
			if name == "derived" {
				require.Equal(t, "value", rc.Request.Context().Value(key{}))
				require.Equal(t, "sample", rc.Request.Header.Get("Traceparent"))
			} else {
				require.Same(t, traceReq, rc.Request)
			}
		})
	}
}

func TestDirectAttemptFailure(t *testing.T) {
	const target = "http://127.0.0.1:99999/a%2Fb?x=3"
	const truncated = "HTTP/1.1 429 Busy\r\nContent-Length: 6\r\nRetry-After: 12\r\n\r\nabc"
	for _, tc := range []struct {
		name   string
		conn   *scriptedConn
		status int
		length int64
		cause  error
	}{
		{"dial", nil, 0, -1, nil},
		{"write", &scriptedConn{writeErr: io.ErrClosedPipe}, 0, -1, io.ErrClosedPipe},
		{"header timeout", &scriptedConn{src: iotest.ErrReader(os.ErrDeadlineExceeded)}, 0, -1, os.ErrDeadlineExceeded},
		{"body", &scriptedConn{src: strings.NewReader(truncated)}, 429, 6, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var finishErr error
			starts, finishes := 0, 0
			tr := testTransport(t, DirectHTTP1Config{ResponseHeaderTimeout: time.Minute, AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
				starts++
				return req.Context(), attemptFinishFunc(func(status int, length int64, err error) {
					finishes++
					finishErr = err
					require.Equal(t, tc.status, status)
					require.Equal(t, tc.length, length)
				}), true
			})})
			if tc.conn != nil {
				queuedConn(tr, "127.0.0.1:99999", tc.conn)
			}
			ctx, rc := InjectResponseContext(t.Context())
			data, handled, err := tr.DoDirect(ctx, nil, []byte(target), []byte("POST"), nil, nil, 0)
			require.True(t, handled)
			require.Nil(t, data)
			require.Equal(t, 1, starts)
			require.Equal(t, 1, finishes)
			require.Same(t, err, finishErr)
			var ue *url.Error
			require.ErrorAs(t, err, &ue)
			require.Equal(t, "Post", ue.Op)
			require.Equal(t, target, ue.URL)
			require.Equal(t, target, rc.Request.URL.String())
			require.Equal(t, tc.status, rc.StatusCode)
			if tc.cause == nil {
				require.EqualError(t, ue.Err, "dial tcp: address 99999: invalid port")
			} else {
				require.ErrorIs(t, ue.Err, tc.cause)
			}
			require.Equal(t, tc.name == "header timeout", ue.Timeout())
			if tc.status == 0 {
				require.Nil(t, rc.Response)
			} else {
				require.Equal(t, "12", rc.Response.Header.Get("Retry-After"))
				require.Equal(t, tc.length, rc.Response.ContentLength)
			}
			require.Empty(t, tr.hosts)
		})
	}
}

func TestDirectAttemptAdmission(t *testing.T) {
	starts := 0
	tr := testTransport(t, DirectHTTP1Config{MaxConnsPerHost: 1, AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
		starts++
		req.Header.Set("Traceparent", "declined")
		return nil, nil, false
	})})
	ctx, rc := InjectResponseContext(t.Context())
	target := []byte("http://host")
	for _, tc := range []struct {
		ctx context.Context
		url []byte
	}{
		{httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{}), target},
		{ctx, []byte("http://[")},
		{ctx, []byte("ftp://host")},
	} {
		data, handled, err := tr.DoDirect(tc.ctx, nil, tc.url, nil, nil, nil, 0)
		require.NoError(t, err)
		require.False(t, handled)
		require.Nil(t, data)
	}
	p, release := tr.acquire(hostKey{addr: "host:80"})
	p.slots <- struct{}{}
	_, handled, err := tr.DoDirect(ctx, nil, target, nil, nil, nil, time.Millisecond)
	require.True(t, handled)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Zero(t, starts)
	<-p.slots
	release()
	_, handled, err = tr.DoDirect(ctx, nil, target, nil, nil, nil, 0)
	require.NoError(t, err)
	require.False(t, handled)
	require.Equal(t, &ResponseContext{}, rc)
	require.Equal(t, 1, starts)
	require.Empty(t, tr.hosts)
}

func TestDirectAttemptFallback(t *testing.T) {
	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests <- req.RequestURI
		assert.Empty(t, req.Header.Values("Traceparent"))
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(429)
		_, err := io.WriteString(w, "busy")
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)
	starts := 0
	tr := testTransport(t, DirectHTTP1Config{AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
		starts++
		req.Header.Set("Traceparent", "declined")
		return nil, nil, false
	})})
	ctx, rc := InjectResponseContext(t.Context())
	data, err := Do(&http.Client{Transport: tr}, ctx, nil, []byte(fmt.Sprintf(`{"url":"%s?key=one#frag"}`, server.URL)))
	require.NoError(t, err)
	require.Equal(t, "busy", string(data))
	require.Equal(t, 1, starts)
	require.Len(t, requests, 1)
	require.Equal(t, "/?key=one", <-requests)
	require.Equal(t, 429, rc.StatusCode)
	require.Equal(t, int64(4), rc.Response.ContentLength)
	require.Equal(t, "3", rc.Response.Header.Get("Retry-After"))
	require.Equal(t, server.URL+"?key=one#frag", rc.Request.URL.String())
	require.Empty(t, tr.hosts)
}

func TestDirectAttemptCancel(t *testing.T) {
	for _, stage := range []string{"before admission", "decline", "start", "waiting for headers", "sibling failed", "reading body"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cause := errors.New("fetch stopped")
				if stage == "sibling failed" {
					cause = &url.Error{Op: "Post", URL: "http://sibling/query", Err: io.ErrUnexpectedEOF}
				}
				parent, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				ctx, rc := InjectResponseContext(parent)
				var finishErr error
				var finishCode int
				var finishLength int64
				starts, finishes := 0, 0
				tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{ResponseHeaderTimeout: time.Hour, AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
					starts++
					if stage == "decline" {
						cancel(cause)
						return nil, nil, false
					}
					if stage == "start" {
						cancel(cause)
					}
					return req.Context(), attemptFinishFunc(func(code int, length int64, err error) {
						finishes++
						finishCode, finishLength, finishErr = code, length, err
					}), true
				})})
				defer tr.CloseIdleConnections()
				client, server := net.Pipe()
				defer server.Close()
				queuedConn(tr, "host:80", client)
				if stage == "before admission" {
					cancel(cause)
				}
				start := time.Now()
				done := make(chan error, 1)
				go func() {
					data, handled, err := tr.DoDirect(ctx, nil, []byte("http://host/q"), nil, nil, nil, time.Minute)
					assert.True(t, handled)
					assert.Nil(t, data)
					done <- err
				}()
				if stage == "reading body" || stage == "waiting for headers" || stage == "sibling failed" {
					req, err := http.ReadRequest(bufio.NewReader(server))
					require.NoError(t, err)
					require.NoError(t, req.Body.Close())
					if stage == "reading body" {
						_, err = io.WriteString(server, "HTTP/1.1 503 Busy\r\nContent-Length: 8\r\nRetry-After: 7\r\n\r\nx")
						require.NoError(t, err)
					}
					synctest.Wait()
					cancel(cause)
				}
				err := <-done
				require.Equal(t, start, time.Now())
				var ue *url.Error
				require.ErrorAs(t, err, &ue)
				require.Equal(t, "Get", ue.Op)
				require.Equal(t, "http://host/q", ue.URL)
				require.EqualError(t, err, `Get "http://host/q": `+cause.Error())
				require.ErrorIs(t, err, cause)
				if stage == "before admission" || stage == "decline" {
					if stage == "before admission" {
						require.Zero(t, starts)
					} else {
						require.Equal(t, 1, starts)
					}
					require.Zero(t, finishes)
					require.Len(t, tr.hosts[hostKey{addr: "host:80"}].idle, 1)
					return
				}
				require.Equal(t, 1, starts)
				require.Equal(t, 1, finishes)
				require.Same(t, err, finishErr)
				require.Equal(t, rc.StatusCode, finishCode)
				if stage == "reading body" {
					require.Equal(t, 503, finishCode)
					require.Equal(t, int64(8), finishLength)
					require.Equal(t, "7", rc.Response.Header.Get("Retry-After"))
				} else {
					require.Zero(t, finishCode)
					require.Equal(t, int64(-1), finishLength)
					require.Nil(t, rc.Response)
				}
				if stage == "start" {
					require.Len(t, tr.hosts[hostKey{addr: "host:80"}].idle, 1)
				} else {
					require.Empty(t, tr.hosts)
				}
			})
		})
	}
}

type cancelOnTakeConn struct {
	net.Conn

	cancel context.CancelFunc
	writes int
}

func (c *cancelOnTakeConn) SetDeadline(deadline time.Time) error { return c.SetReadDeadline(deadline) }
func (c *cancelOnTakeConn) SetReadDeadline(deadline time.Time) error {
	if deadline.IsZero() {
		c.cancel()
	}
	return c.Conn.SetReadDeadline(deadline)
}

func (c *cancelOnTakeConn) Write([]byte) (int, error) {
	c.writes++
	return 0, io.ErrClosedPipe
}

func TestDirectAttemptCancelOnTake(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := testTransport(t, DirectHTTP1Config{})
	client, server := net.Pipe()
	defer server.Close()
	c := &cancelOnTakeConn{Conn: client, cancel: cancel}
	queuedConn(tr, "host:80", c)
	_, handled, err := tr.DoDirect(ctx, nil, []byte("http://host/"), nil, nil, nil, 0)
	require.True(t, handled)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, c.writes)
	require.Empty(t, tr.hosts)
	_, err = server.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF)
}

func TestDirectAttemptHeaderValidation(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
		req.Header.Set("Expect", "100-continue")
		return req.Context(), nil, true
	})})
	ctx, rc := InjectResponseContext(t.Context())
	data, handled, err := tr.DoDirect(ctx, nil, []byte("http://127.0.0.1:99999"), nil, nil, nil, 0)
	require.True(t, handled)
	require.Nil(t, data)
	require.EqualError(t, err, `Get "http://127.0.0.1:99999": httpclient: invalid direct attempt headers`)
	require.Nil(t, rc.Response)
	require.Equal(t, "100-continue", rc.Request.Header.Get("Expect"))
	require.Empty(t, tr.hosts)
}

func TestDirectAttemptRedirect(t *testing.T) {
	type key struct{}
	seen := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen <- req.URL.Path
		assert.Equal(t, "span", req.Header.Get("Traceparent"))
		if req.URL.Path == "/first" {
			http.Redirect(w, req, "/last", http.StatusFound)
			return
		}
		w.Header().Set("Retry-After", "15")
		w.Header().Set("Content-Length", "7")
		w.WriteHeader(503)
		_, err := io.WriteString(w, "short")
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)
	ctx, rc := InjectResponseContext(t.Context())
	starts, finishes := 0, 0
	tr := testTransport(t, DirectHTTP1Config{AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
		starts++
		req.Header.Set("Traceparent", "span")
		return context.WithValue(req.Context(), key{}, "redirect"), attemptFinishFunc(func(status int, length int64, err error) {
			finishes++
			require.Equal(t, 503, status)
			require.Equal(t, int64(7), length)
			require.Equal(t, io.ErrUnexpectedEOF, err)
			require.Equal(t, "15", rc.Response.Header.Get("Retry-After"))
		}), true
	})})
	data, err := Do(&http.Client{Transport: tr}, ctx, nil, []byte(fmt.Sprintf(`{"url":"%s/first","method":"POST"}`, server.URL)))
	require.Nil(t, data)
	require.Equal(t, io.ErrUnexpectedEOF, err)
	require.Equal(t, 1, starts)
	require.Equal(t, 1, finishes)
	require.Len(t, seen, 2)
	require.Equal(t, "/first", <-seen)
	require.Equal(t, "/last", <-seen)
	require.Equal(t, server.URL+"/first", rc.Request.URL.String())
	require.Equal(t, server.URL+"/last", rc.Response.Request.URL.String())
	require.Equal(t, "GET", rc.Response.Request.Method)
	require.Equal(t, "redirect", rc.Response.Request.Context().Value(key{}))
}
