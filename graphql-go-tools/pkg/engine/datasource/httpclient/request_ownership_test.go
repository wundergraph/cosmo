package httpclient

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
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

// The body belongs to the caller again when a canceled request returns, also when the server has not read all of it.
func TestDirectHTTP1CancelGivesTheBodyBack(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{})
	client, server := net.Pipe()
	defer server.Close()
	queuedConn(tr, "host:80", client)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body := bytes.Repeat([]byte("a"), maxDirectBody)
	done := make(chan error, 1)
	go func() {
		_, _, err := tr.DoDirect(ctx, nil, []byte("http://host"), []byte("POST"), nil, body, time.Minute)
		done <- err
	}()
	reader := bufio.NewReader(server)
	_, err := http.ReadRequest(reader)
	require.NoError(t, err)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	copy(body, bytes.Repeat([]byte("b"), len(body)))
	received, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NotEqual(t, len(body), len(received))
	require.Equal(t, strings.Repeat("a", len(received)), string(received))
}

func TestDirectHTTP2CancelGivesTheBodyBack(t *testing.T) {
	reached, returned := make(chan struct{}), make(chan struct{})
	received := make(chan string, 1)
	tr, url := startH2Peer(t, nil, func(p *h2Peer, _ int) {
		var data []byte
		defer func() { received <- string(data) }()
		for {
			f, err := p.ReadFrame()
			if err != nil {
				return
			}
			switch f := f.(type) {
			case *http2.DataFrame:
				data = append(data, f.Data()...)
				if len(data) == 65535 { // The window is full, and one byte is left.
					close(reached)
				}
			case *http2.RSTStreamFrame:
				<-returned
				_ = p.WriteWindowUpdate(0, 1000)
				_ = p.WriteWindowUpdate(f.StreamID, 1000)
				_ = p.WritePing(false, [8]byte{1})
			case *http2.PingFrame:
				if f.IsAck() {
					return
				}
			}
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-reached
		cancel()
	}()
	body := bytes.Repeat([]byte("a"), maxDirectBody)
	_, _, err := tr.DoDirect(ctx, nil, []byte(url), []byte("POST"), nil, body, time.Minute)
	require.ErrorIs(t, err, context.Canceled)
	copy(body, bytes.Repeat([]byte("b"), len(body)))
	close(returned)
	require.Equal(t, strings.Repeat("a", 65535), <-received)
}

// A retry sends the body again, so it must not give it back before.
func TestDirectRetrySendsTheSameBody(t *testing.T) {
	var bodies []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if len(bodies) < 3 {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer s.Close()
	tr := testTransport(t, DirectHTTP1Config{Retry: func(*http.Request) func(*http.Response, error) (time.Duration, bool) {
		return func(resp *http.Response, _ error) (time.Duration, bool) {
			return 0, resp.StatusCode == http.StatusBadGateway
		}
	}})
	body := strings.Repeat("a", 10_000)
	_, handled, err := tr.DoDirect(t.Context(), nil, []byte(s.URL), []byte("POST"), nil, []byte(body), time.Minute)
	require.True(t, handled)
	require.NoError(t, err)
	require.Equal(t, []string{body, body, body}, bodies)
}
