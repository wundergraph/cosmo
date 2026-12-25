package resolve

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func TestPooledBodyIsReleasedOnceWithTheArena(t *testing.T) {
	a := arena.NewMonotonicArena()
	l := Loader{jsonArena: a, retainBody: true}
	body := &httpclient.Body{Data: append(make([]byte, 0, 4<<10), `{"broken"`...)}
	rc := &httpclient.ResponseContext{Body: body}
	// The entries of a multi fetch parse an invalid body again.
	for range 2 {
		_, err := (&result{privateBody: true, out: body.Data, httpResponseContext: rc}).parsedResponse(&l)
		require.Error(t, err)
	}
	require.Nil(t, rc.Body)
	require.Equal(t, `{"broken"`, string(body.Data))
	a.Reset()
	require.Empty(t, body.Data)

	// Another body than the one of the client is not put into the pool.
	other := &httpclient.Body{Data: append(make([]byte, 0, 4<<10), `"other"`...)}
	out := []byte(`"value"`)
	_, err := (&result{privateBody: true, out: out, httpResponseContext: &httpclient.ResponseContext{Body: other}}).parsedResponse(&l)
	require.NoError(t, err)
	a.Release()
	require.Equal(t, `"other"`, string(other.Data))
}

// poolingSource records whether the client may read into a pooled buffer.
type poolingSource struct{ pooled bool }

func (s *poolingSource) Load(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
	s.pooled = httpclient.GetResponseContext(ctx).PoolBody
	return []byte(`{"data":{"field":"value"}}`), nil
}

func (s *poolingSource) LoadWithFiles(context.Context, http.Header, []byte, []*httpclient.FileUpload) ([]byte, error) {
	return nil, errors.New("unexpected files")
}

func TestBodiesThatHooksCanKeepAreNotPooled(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	for _, tc := range []struct {
		name  string
		hooks LoaderHooks
		trace bool
		want  bool
	}{
		{"no hooks", nil, false, true},
		{"trace", nil, true, false},
		{"metrics only", &metricsHooks{}, false, true},
		{"metrics with the response", &metricsHooks{full: true}, false, false},
		{"status only", &statusHooks{onStatus: func(context.Context, DataSourceInfo, int, error) {}}, false, true},
		{"status with the response", &statusHooks{full: true}, false, false},
		{"response", &spyLoaderHooks{}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := NewContext(t.Context())
			ctx.LoaderHooks, ctx.TracingOptions.Enable = tc.hooks, tc.trace
			source := &poolingSource{}
			response, _ := gcTestResponse(source)
			var out bytes.Buffer
			_, err := r.ArenaResolveGraphQLResponse(ctx, response, &out)
			require.NoError(t, err)
			if !tc.trace {
				require.Equal(t, `{"data":{"field":"value"}}`, out.String())
			}
			require.Equal(t, tc.want, source.pooled)
		})
	}
}
