package subgraphtime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/retrytransport"
	"go.uber.org/zap"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type delayedReader struct {
	io.Reader
	delay time.Duration
}

func (r delayedReader) Read(p []byte) (int, error) {
	time.Sleep(r.delay)
	return r.Reader.Read(p)
}

func TestHTTPTransportCountsBothAttemptsAndBodyReadsButExcludesRetryBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tracker := NewTracker()
		ctx := WithTracker(t.Context(), tracker)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/graphql", nil)
		attempts := 0
		base := roundTripFunc(func(*http.Request) (*http.Response, error) {
			attempts++
			time.Sleep(10 * time.Millisecond)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(delayedReader{Reader: strings.NewReader("data"), delay: time.Millisecond}),
			}
			if attempts == 1 {
				resp.StatusCode = http.StatusTooManyRequests
				resp.Header = http.Header{"Retry-After": {"1"}}
			}
			return resp, nil
		})
		transport := retrytransport.NewRetryHTTPTransport(HTTPTransport{Base: base}, retrytransport.RetryOptions{
			MaxRetryCount: 1,
			MaxDuration:   time.Second,
			ShouldRetry: func(_ error, _ *http.Request, resp *http.Response) bool {
				return resp.StatusCode == http.StatusTooManyRequests
			},
		}, func(*http.Request) *zap.Logger { return zap.NewNop() })

		start := time.Now()
		resp, err := transport.RoundTrip(req)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		time.Sleep(5 * time.Millisecond)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "data", string(body))
		require.NoError(t, resp.Body.Close())

		// Each attempt waits 10 ms for headers and reads twice (data, then EOF).
		require.Equal(t, 24*time.Millisecond, tracker.Stop(time.Now()))
		require.Equal(t, time.Second+29*time.Millisecond, time.Since(start))
	})
}

func TestHTTPTransportCountsTimeSharedWithAnotherSubgraphCallOnlyOnce(t *testing.T) {
	ctx, tracker, clock := newTrackedContext(t)
	// Simulate the unary interceptor starting a call at 0 ms. The HTTP call starts at
	// 5 ms, the unary call ends at 15 ms, and the HTTP call ends at 20 ms.
	endUnaryCall := Begin(ctx)
	clock.Advance(5 * time.Millisecond)
	transport := HTTPTransport{Base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		clock.Advance(10 * time.Millisecond)
		endUnaryCall()
		clock.Advance(5 * time.Millisecond)
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	})}
	resp, err := transport.RoundTrip(httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, 20*time.Millisecond, tracker.Stop(clock.Now()))
}

func TestHTTPTransportStopsTimingWhenTheRequestFailsBeforeHeaders(t *testing.T) {
	ctx, tracker, clock := newTrackedContext(t)
	failure := errors.New("connection refused")
	transport := HTTPTransport{Base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		clock.Advance(3 * time.Millisecond)
		return nil, failure
	})}
	_, err := transport.RoundTrip(httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
	require.ErrorIs(t, err, failure)
	clock.Advance(10 * time.Millisecond)
	require.Equal(t, 3*time.Millisecond, tracker.Stop(clock.Now()))
}

func TestHTTPTransportPreservesTheOriginalBody(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		contentType string
		tracker     *Tracker
	}{
		{"a request without a tracker", http.StatusOK, "application/json", nil},
		{"a WebSocket upgrade", http.StatusSwitchingProtocols, "", NewTracker()},
		{"a server sent event stream", http.StatusOK, "text/event-stream; charset=utf-8", NewTracker()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithTracker(context.Background(), tc.tracker)
			body := io.NopCloser(strings.NewReader("data"))
			transport := HTTPTransport{Base: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Content-Type": {tc.contentType}},
					Body:       body,
				}, nil
			})}
			resp, err := transport.RoundTrip(httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
			require.NoError(t, err)
			require.Equal(t, body, resp.Body)
			require.NoError(t, resp.Body.Close())
		})
	}
}
