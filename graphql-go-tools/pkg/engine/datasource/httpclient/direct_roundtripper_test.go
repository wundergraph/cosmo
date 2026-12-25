package httpclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingTransport struct {
	http.RoundTripper

	requests int
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests++
	return t.RoundTripper.RoundTrip(req)
}

func TestDirectRoundTripperSameResultAsTheStandardTransport(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		w.Header().Set("Date", "today")
		out := io.Writer(w)
		switch r.URL.Path {
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			defer z.Close()
			out = z
		case "/redirect":
			http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
			return
		case "/unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/empty":
			w.WriteHeader(http.StatusNoContent)
			return
		case "/broken":
			w.Header().Set("Content-Length", "100")
		}
		_, _ = io.WriteString(out, r.Method+" "+r.Host+" "+r.URL.Path+" "+r.Header.Get("X-Name")+" "+string(body))
	}
	for name, start := range map[string]func(*httptest.Server){
		"HTTP/1.1":          (*httptest.Server).Start,
		"HTTP/1.1 with TLS": (*httptest.Server).StartTLS,
		"HTTP/2":            func(s *httptest.Server) { s.EnableHTTP2 = true; s.StartTLS() },
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewUnstartedServer(http.HandlerFunc(handler))
			start(s)
			defer s.Close()
			standard := s.Client().Transport.(*http.Transport)
			tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{TLS: standard.TLSClientConfig})
			defer tr.CloseIdleConnections()
			next := &countingTransport{RoundTripper: standard}
			direct := tr.RoundTripper(next)
			for _, path := range []string{"/", "/gzip", "/redirect", "/unavailable", "/empty", "/broken"} {
				t.Run(path, func(t *testing.T) {
					type result struct {
						Data   string
						Err    error
						Status string
						Header http.Header
						Length int64
					}
					send := func(rt http.RoundTripper) result {
						ctx, rc := InjectResponseContext(t.Context())
						rc.PoolBody = true
						input := []byte(`{"method":"POST","url":"` + s.URL + path + `","body":"request"}`)
						data, err := Do(&http.Client{Transport: rt, Timeout: time.Minute}, ctx, http.Header{"X-Name": {"value"}}, input)
						return result{string(data), err, rc.Response.Status, rc.Response.Header, rc.Response.ContentLength}
					}
					want := send(standard)
					require.Equal(t, want, send(direct))
				})
			}
			require.Zero(t, next.requests)
		})
	}
}

func TestDirectRoundTripperLeavesOtherRequestsToTheNextTransport(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		_, _ = w.Write(body)
	}))
	defer s.Close()
	large := strings.Repeat("x", maxDirectBody+1)
	for _, tc := range []struct {
		name, body string
		ctx        func(context.Context) context.Context
		change     func(*http.Request)
		next       int
	}{
		{name: "a fetch", body: "body", next: 0},
		{name: "a large body", body: large, next: 1},
		{name: "a stream", body: "body", ctx: func(context.Context) context.Context { return t.Context() }, next: 1},
		{name: "a client trace", body: "body", ctx: func(ctx context.Context) context.Context {
			return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{})
		}, next: 1},
		{name: "a body of unknown length", body: "body", change: func(r *http.Request) { r.ContentLength = -1 }, next: 1},
		{name: "decompression by net/http with an empty header", body: "body", change: func(r *http.Request) { r.Header.Set("Accept-Encoding", "") }, next: 1},
		{name: "decompression by net/http", body: "body", change: func(r *http.Request) { r.Header.Del("Accept-Encoding") }, next: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
			defer tr.CloseIdleConnections()
			next := &countingTransport{RoundTripper: http.DefaultTransport}
			ctx, _ := InjectResponseContext(t.Context())
			if tc.ctx != nil {
				ctx = tc.ctx(ctx)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, strings.NewReader(tc.body))
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", "identity")
			if tc.change != nil {
				tc.change(req)
			}
			resp, err := tr.RoundTripper(next).RoundTrip(req)
			require.NoError(t, err)
			data, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, tc.body, string(data))
			require.Equal(t, tc.next, next.requests)
		})
	}
}

func TestDirectRoundTripperSendsTheReplacedBody(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(w, r.Body) }))
	defer s.Close()
	tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
	defer tr.CloseIdleConnections()
	ctx, _ := InjectResponseContext(t.Context())
	send := func(body string, length int64) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, strings.NewReader("original"))
		require.NoError(t, err)
		req.Header.Set("Accept-Encoding", "identity")
		req.Body, req.ContentLength = io.NopCloser(strings.NewReader(body)), length // GetBody still returns the original.
		resp, err := tr.RoundTripper(nil).RoundTrip(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		return string(data), err
	}
	data, err := send("new", 3)
	require.NoError(t, err)
	require.Equal(t, "new", data)
	_, err = send("new", 2)
	require.EqualError(t, err, "http: ContentLength=2 with Body length 3")
	_, err = send("new", 4)
	require.EqualError(t, err, "http: ContentLength=4 with Body length 3")
}

func TestDirectRoundTripperErrors(t *testing.T) {
	started := make(chan struct{}, 2)
	s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer s.Close()
	tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
	defer tr.CloseIdleConnections()
	errClient := errors.New("client left")
	for _, tc := range []struct {
		name string
		ctx  func() context.Context
		want error
	}{
		{"canceled", func() context.Context {
			ctx, cancel := context.WithCancelCause(t.Context())
			go func() { <-started; cancel(errClient) }()
			return ctx
		}, errClient},
		{"timeout", func() context.Context {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			t.Cleanup(cancel)
			return ctx
		}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := InjectResponseContext(tc.ctx())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader([]byte("{}")))
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", "identity")
			_, err = tr.RoundTripper(nil).RoundTrip(req) //nolint:bodyclose // There is no response.
			require.Equal(t, tc.want, err)
		})
	}
}

func TestDirectRoundTripperGivesInvalidRequestsToTheNextTransport(t *testing.T) {
	tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		want   string
	}{
		{"no URL", func(r *http.Request) { r.URL = nil }, "http: nil Request.URL"},
		{"a line break in the query", func(r *http.Request) { r.URL.RawQuery = "a\r\nX: y" }, "net/http: can't write control character in Request.URL"},
		{"a length without a body", func(r *http.Request) { r.Body = nil }, "http: Request.ContentLength=4 with nil Body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			defer s.Close()
			ctx, _ := InjectResponseContext(t.Context())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, strings.NewReader("body"))
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", "identity")
			tc.change(req)
			_, err = tr.RoundTripper(&http.Transport{}).RoundTrip(req) //nolint:bodyclose // There is no response.
			require.EqualError(t, err, tc.want)
		})
	}
}

func TestDirectBodyIsReleasedOnce(t *testing.T) {
	pooled := &Body{Data: append(make([]byte, 0, 4<<10), "body"...)}
	b := &directBody{data: pooled.Data, pooled: pooled}
	first := make([]byte, 2)
	n, err := b.Read(first)
	require.NoError(t, err)
	require.Equal(t, "bo", string(first[:n]))
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() { assert.NoError(t, b.Close()) })
		group.Go(func() { _, _ = b.Read(make([]byte, 1)) })
	}
	group.Wait()
	_, err = b.Read(first)
	require.Equal(t, errBodyClosed, err)
	require.Nil(t, b.pooled)
}
