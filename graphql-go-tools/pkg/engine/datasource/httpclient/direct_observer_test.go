package httpclient

import (
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type loggedObserver struct{ log []string }

func (o *loggedObserver) StartFetch(*http.Request) func(*http.Response, bool) {
	return func(resp *http.Response, sent bool) {
		o.log = append(o.log, fmt.Sprintf("fetch response=%t sent=%t", resp != nil, sent))
	}
}

func (o *loggedObserver) StartAttempt(req *http.Request) (*http.Request, func(*http.Response, error)) {
	o.log = append(o.log, "attempt starts")
	return req, func(resp *http.Response, err error) {
		o.log = append(o.log, fmt.Sprintf("attempt response=%t failed=%t", resp != nil, err != nil))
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
			require.Equal(t, []string{"attempt starts", "attempt response=false failed=true", "fetch response=false sent=true"}, observer.log)
		}
	}
}
