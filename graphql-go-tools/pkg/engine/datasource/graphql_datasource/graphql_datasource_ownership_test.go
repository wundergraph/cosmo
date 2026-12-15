package graphql_datasource

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func TestCompactAndUnNullVariablesPreservesInput(t *testing.T) {
	src := &Source{}
	for _, tc := range []struct {
		name, input, want string
	}{
		{"no undefined variables", `{"body":{"variables":{"a":null,"b":"first"}}}`, ""},
		{"empty list", `{"undefined":[],"body":{"variables":{"a":null}}}`, ""},
		{"absent variables", `{"undefined":["a"],"body":{"query":"{a}"}}`, ""},
		{"non-null value", `{"undefined":["a"],"body":{"variables":{"a":"first","b":null}}}`, ""},
		{"null variables", `{"undefined":["a"],"body":{"variables":null}}`, ""},
		{"empty object", `{"undefined":["a"],"body":{"variables":{}}}`, ""},
		{"invalid suffix", `{"undefined":["a"],"body":{"variables":{"a":null,"b":?}}}`, ""},
		{"middle with whitespace", `{"undefined":["a"],"body":{"variables":{"z":"first", "a" : null, "b" : "other"}}}`,
			`{"undefined":["a"],"body":{"variables":{"z":"first","b" : "other"}}}`},
		{"escaped keys", `{"undefined":["a"],"body":{"variables":{"\u0061":null,"\u0062":"a\nb"}}}`,
			`{"undefined":["a"],"body":{"variables":{"\u0062":"a\nb"}}}`},
		{"repeated name", `{"undefined":["a"],"body":{"variables":{"a":"first","a":null,"a":"other"}}}`,
			`{"undefined":["a"],"body":{"variables":{"a":"first","a":"other"}}}`},
		{"all undefined", `{"undefined":["a","b"],"body":{"variables":{"a":null,"b":null}}}`,
			`{"undefined":["a","b"],"body":{"variables":{}}}`},
		{"nested and explicit nulls", `{"body":{"variables":{"a":null,"b":null,"c":{"nested":"\"null\""},"d":[1,null,3],"e":null},"query":"{v}"},"undefined":["a","e"]}`,
			`{"body":{"variables":{"b":null,"c":{"nested":"\"null\""},"d":[1,null,3]},"query":"{v}"},"undefined":["a","e"]}`},
		{"many names", `{"undefined":["a","b","c","d","e","f","g","h","i"],"body":{"variables":{"a":null,"i":null,"keep":1}}}`,
			`{"undefined":["a","b","c","d","e","f","g","h","i"],"body":{"variables":{"keep":1}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := []byte(tc.input)
			for range 2 {
				got := src.compactAndUnNullVariables(input)
				if tc.want == "" {
					require.Same(t, &input[0], &got[0])
					require.Equal(t, tc.input, string(got))
				} else {
					require.Equal(t, tc.want, string(got))
					clear(got)
				}
				require.Equal(t, tc.input, string(input))
			}
		})
	}
}

func TestGraphQLSourceBorrowedInput(t *testing.T) {
	src := &Source{}
	require.True(t, src.CanBorrowFetchInput(src))
	wrapper := struct{ *Source }{src}
	require.False(t, wrapper.CanBorrowFetchInput(wrapper))
}

type earlyResponseTransport struct {
	request *http.Request
}

func (rt *earlyResponseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.request = req
	return &http.Response{
		StatusCode: http.StatusRequestEntityTooLarge,
		Body:       io.NopCloser(strings.NewReader(`{"errors":[{"message":"too large"}]}`)),
		Request:    req,
	}, nil
}

func TestSourceLoadLateBodyRead(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"query", `"body":{"query":"{first}"}`, `{"query":"{first}"}`},
		{"variables", `"body":{"variables":{"name":"first"}}`, `{"variables":{"name":"first"}}`},
		{"undefined", `"undefined":["a"],"body":{"variables":{"a":null,"name":"first"}}`, `{"variables":{"name":"first"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &earlyResponseTransport{}
			src := &Source{httpClient: &http.Client{Transport: rt}}
			original := `{"url":"http://example.test/","method":"POST",` + tc.input + `}`
			input := []byte(original)
			var readers sync.WaitGroup
			defer readers.Wait()
			for i := range 16 {
				value := "first"
				if i%2 == 1 {
					value = "other"
				}
				copy(input, strings.Replace(original, "first", value, 1))
				ctx, rc := httpclient.InjectResponseContext(t.Context())
				got, err := src.Load(ctx, nil, input)
				require.NoError(t, err)
				require.Equal(t, http.StatusRequestEntityTooLarge, rc.StatusCode)
				require.Equal(t, `{"errors":[{"message":"too large"}]}`, string(got))

				// Start reading after the caller has cleared its buffer. The
				// next load can render into that buffer while these reads run.
				clear(input)
				req := rt.request
				want := strings.Replace(tc.want, "first", value, 1)
				require.Equal(t, int64(len(want)), req.ContentLength)
				require.NotNil(t, req.GetBody)
				readers.Go(func() {
					data, err := io.ReadAll(req.Body)
					assert.NoError(t, req.Body.Close())
					assert.NoError(t, err)
					assert.Equal(t, want, string(data))
					replay, err := req.GetBody()
					if !assert.NoError(t, err) {
						return
					}
					data, err = io.ReadAll(replay)
					assert.NoError(t, replay.Close())
					assert.NoError(t, err)
					assert.Equal(t, want, string(data))
				})
			}
		})
	}
}
