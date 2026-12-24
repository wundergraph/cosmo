package httpclient

import (
	"io"
	"net/http"
	"strings"
	"testing"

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
