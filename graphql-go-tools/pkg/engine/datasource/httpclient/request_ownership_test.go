package httpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestInputUsesFirstOccurrence(t *testing.T) {
	input := []byte(`{
		"url":"http://first.test/\u0061","url":"http://other.test/",
		"method":"\u0050OST","method":"GET",
		"body":{"url":"nested","value":"first"},"body":{"value":"other"},
		"header":{"X-Key":["first"]},"header":{"X-Key":["other"]},
		"query_params":[{"name":"q","value":"first"}],"query_params":[],
		"__trace__":false,"__trace__":true
	}`)
	url, method, body, headers, query, trace, err := requestInputParams(input)
	require.NoError(t, err)
	require.Equal(t, "http://first.test/a", string(url))
	require.Equal(t, "POST", string(method))
	require.Equal(t, `{"url":"nested","value":"first"}`, string(body))
	require.Equal(t, `{"X-Key":["first"]}`, string(headers))
	require.Equal(t, `[{"name":"q","value":"first"}]`, string(query))
	require.False(t, trace)
}

func TestRedirectBodyAfterInputReuse(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ctx, rc := InjectResponseContext(t.Context())
			input := []byte(`{"name":"first"}`)
			req, ok := buildDirectHTTPRequest(ctx, nil, []byte("http://from.test/"), []byte("POST"), nil, input)
			require.True(t, ok)
			redirect := &http.Response{
				Request: req, StatusCode: status, Body: http.NoBody,
				Header: http.Header{"Location": {"https://to.test/"}},
			}
			var pending io.ReadCloser
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				pending = r.Body
				return &http.Response{Request: r, StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
			})
			got, err := followRedirect(ctx, transport, redirect, input)
			require.NoError(t, err)
			require.Equal(t, "ok", string(got))
			copy(input, `{"name":"other"}`)
			require.NotNil(t, pending)
			body, err := io.ReadAll(pending)
			require.NoError(t, pending.Close())
			require.NoError(t, err)
			require.Equal(t, `{"name":"first"}`, string(body))
			require.NotNil(t, rc.Request.GetBody)
			replay, err := rc.Request.GetBody()
			require.NoError(t, err)
			body, err = io.ReadAll(replay)
			require.NoError(t, replay.Close())
			require.NoError(t, err)
			require.Equal(t, `{"name":"first"}`, string(body))
		})
	}
}

type customDoer struct{ *DirectHTTP1Transport }

func TestDoSendsBorrowedHeadersWithoutChangingThem(t *testing.T) {
	received := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	direct := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
	defer direct.CloseIdleConnections()
	for name, transport := range map[string]http.RoundTripper{
		"direct":                direct,
		"direct with fallback":  direct.WithFallback(http.DefaultTransport),
		"custom direct doer":    customDoer{direct},
		"without a direct doer": http.DefaultTransport,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, rc := InjectResponseContext(t.Context())
			rc.BorrowedHeaders = true
			base := http.Header{"Authorization": {"token"}, "Accept-Encoding": {"br"}, "X-Mode": {"base"}}
			input := []byte(`{"method":"POST","url":"` + server.URL + `","header":{"X-Mode":["fetch"]},"body":{}}`)
			_, err := Do(&http.Client{Transport: transport}, ctx, base, input)
			require.NoError(t, err)
			require.Equal(t, http.Header{"Authorization": {"token"}, "Accept-Encoding": {"br"}, "X-Mode": {"base"}}, base)
			got := <-received
			got.Del("User-Agent")
			require.Equal(t, http.Header{
				"Accept": {"application/json"}, "Accept-Encoding": {"gzip", "deflate"}, "Authorization": {"token"},
				"Content-Length": {"2"}, "Content-Type": {"application/json"}, "X-Mode": {"base", "fetch"},
			}, got)
		})
	}
}

func TestFetchesOfTheSameHeadersFallBackAtTheSameTime(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Join(r.Header["X-Fetch"], ",") + " " + r.Header.Get("Authorization")))
	}))
	defer server.Close()
	direct := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
	defer direct.CloseIdleConnections()
	var fallbacks atomic.Int32
	client := &http.Client{Transport: direct.WithFallback(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		fallbacks.Add(1)
		return http.DefaultTransport.RoundTrip(r)
	}))}
	// The direct client leaves a Host header to net/http.
	base := http.Header{"Authorization": {"token"}, "Host": {"ignored"}, "X-Fetch": {"base"}}
	want := base.Clone()
	var wg sync.WaitGroup
	for _, name := range []string{"first", "second"} {
		wg.Go(func() {
			for range 50 {
				ctx, rc := InjectResponseContext(t.Context())
				rc.BorrowedHeaders = true
				got, err := Do(client, ctx, base, []byte(`{"method":"POST","url":"`+server.URL+`","header":{"X-Fetch":["`+name+`"]},"body":{}}`))
				assert.NoError(t, err)
				assert.Equal(t, "base,"+name+" token", string(got))
			}
		})
	}
	wg.Wait()
	require.Equal(t, want, base)
	require.Equal(t, int32(100), fallbacks.Load())
}

func TestDirectRequestOfBorrowedHeadersHasItsOwnValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	defer server.Close()
	direct := NewDirectHTTP1Transport(nil, DirectHTTP1Config{})
	defer direct.CloseIdleConnections()
	client := &http.Client{Transport: direct.WithFallback(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("the fallback was used")
	}))}
	// Header.Add leaves spare capacity too, for example for the third value.
	base := http.Header{"X-Tenant": append(make([]string, 0, 2), "first")}
	ctx, rc := InjectResponseContext(t.Context())
	rc.BorrowedHeaders = true
	_, err := Do(client, ctx, base, []byte(`{"method":"POST","url":"`+server.URL+`","body":{}}`))
	require.NoError(t, err)
	rc.Request.Header["X-Tenant"][0] = "second"
	require.Equal(t, http.Header{"X-Tenant": {"first"}}, base)
}

// recordingDoer calls Do with its own headers and the response context of its caller.
type recordingDoer struct {
	direct *DirectHTTP1Transport
	sent   http.Header
}

func (d *recordingDoer) RoundTrip(r *http.Request) (*http.Response, error) {
	return d.direct.RoundTrip(r)
}

func (d *recordingDoer) DoDirect(ctx context.Context, base http.Header, url, method, _, _ []byte, _ time.Duration) ([]byte, bool, error) {
	d.sent = base
	data, err := Do(&http.Client{Transport: http.DefaultTransport}, ctx, base, []byte(`{"method":"`+string(method)+`","url":"`+string(url)+`","body":{}}`))
	return data, true, err
}

func TestCustomDirectDoerOwnsItsCopyOfBorrowedHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	defer server.Close()
	doer := &recordingDoer{direct: NewDirectHTTP1Transport(nil, DirectHTTP1Config{})}
	base := http.Header{"X-Tenant": {"first"}}
	ctx, rc := InjectResponseContext(t.Context())
	rc.BorrowedHeaders = true
	_, err := Do(&http.Client{Transport: doer}, ctx, base, []byte(`{"method":"POST","url":"`+server.URL+`","body":{}}`))
	require.NoError(t, err)
	require.Equal(t, http.Header{
		"Accept": {"application/json"}, "Accept-Encoding": {"gzip", "deflate"}, "Content-Type": {"application/json"}, "X-Tenant": {"first"},
	}, doer.sent)
	require.Equal(t, http.Header{"X-Tenant": {"first"}}, base)
}
