package httpclient

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type loggedObserver struct {
	log    []string
	header http.Header
}

func (o *loggedObserver) StartFetch(*http.Request) func(*http.Response, bool) {
	return func(resp *http.Response, sent bool) {
		o.log = append(o.log, fmt.Sprintf("fetch response=%t sent=%t", resp != nil, sent))
	}
}

func (o *loggedObserver) StartAttempt(req *http.Request) (*http.Request, func(*http.Response, error)) {
	o.log = append(o.log, "attempt starts")
	sent := *req
	sent.Header = req.Header.Clone()
	maps.Copy(sent.Header, o.header)
	return &sent, func(resp *http.Response, err error) {
		o.log = append(o.log, fmt.Sprintf("attempt response=%t error=%v", resp != nil, err))
	}
}

func TestDirectObserverDoesNotFinishARequestThatTheFallbackSends(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, ln.Close())
	url := []byte("http://" + ln.Addr().String())

	for _, fallback := range []bool{true, false} {
		tr := testTransport(t, DirectHTTP1Config{LocalhostFallback: fallback})
		observer := &loggedObserver{}
		_, handled, err := tr.WithObservedFallback(http.DefaultTransport, observer).(DirectHTTP1Doer).DoDirect(t.Context(), nil, url, []byte("POST"), nil, []byte("{}"), 0)
		if fallback {
			require.False(t, handled)
			require.Equal(t, []string{"attempt starts", "fetch response=false sent=false"}, observer.log)
		} else {
			require.True(t, handled)
			require.Error(t, err)
			require.Equal(t, []string{"attempt starts", "attempt response=false error=" + errors.Unwrap(err).Error(), "fetch response=false sent=true"}, observer.log)
		}
	}
}

func TestDirectObserverFinishesARetryThatTheAttemptTracerDeclines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	attempts := 0
	tr := testTransport(t, DirectHTTP1Config{
		AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
			attempts++
			return req.Context(), nil, attempts == 1
		}),
		Retry: func(*http.Request) func(*http.Response, error) (time.Duration, bool) {
			return func(*http.Response, error) (time.Duration, bool) { return 0, attempts == 1 }
		},
	})
	observer := &loggedObserver{}
	_, handled, err := tr.WithObservedFallback(http.DefaultTransport, observer).(DirectHTTP1Doer).DoDirect(t.Context(), nil, []byte(srv.URL), []byte("POST"), nil, []byte("{}"), 0)
	require.True(t, handled)
	require.ErrorIs(t, err, errRetryDeclined)
	require.Equal(t, []string{
		"attempt starts", "attempt response=true error=<nil>",
		"attempt starts", "attempt response=false error=" + errRetryDeclined.Error(),
		"fetch response=false sent=true",
	}, observer.log)
}

func TestDirectObserverCannotSendAnInvalidHeader(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer srv.Close()
	observer := &loggedObserver{header: http.Header{"X-Key": {"a\r\nX-Other: b"}}}
	tr := testTransport(t, DirectHTTP1Config{})
	_, handled, err := tr.WithObservedFallback(http.DefaultTransport, observer).(DirectHTTP1Doer).DoDirect(t.Context(), nil, []byte(srv.URL), []byte("POST"), nil, []byte("{}"), 0)
	require.True(t, handled)
	require.ErrorIs(t, err, errInvalidHeader)
	require.Equal(t, 0, requests)
}

func TestDirectObserverAcceptsAnEncodedResponseWithoutABody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(ContentEncodingHeader, EncodingDeflate)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	observer := &loggedObserver{}
	tr := testTransport(t, DirectHTTP1Config{})
	data, handled, err := tr.WithObservedFallback(http.DefaultTransport, observer).(DirectHTTP1Doer).DoDirect(t.Context(), nil, []byte(srv.URL), []byte("POST"), nil, []byte("{}"), 0)
	require.NoError(t, err)
	require.True(t, handled)
	require.Empty(t, data)
	require.Equal(t, []string{"attempt starts", "attempt response=true error=<nil>", "fetch response=true sent=true"}, observer.log)
}
