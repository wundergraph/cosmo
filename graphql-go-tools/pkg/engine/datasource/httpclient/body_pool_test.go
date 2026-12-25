package httpclient

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBodySizes(t *testing.T) {
	for size, want := range map[int]int{0: 4 << 10, 1: 4 << 10, 4 << 10: 4 << 10, 4<<10 + 1: 8 << 10, 1 << 20: 1 << 20, 1<<20 + 1: 1<<20 + 1} {
		require.Equal(t, want, cap(acquireBody(size).Data), "size %d", size)
	}
	// A capacity between two classes would be too small for some requests of its class.
	grown := &Body{Data: make([]byte, 5<<10)}
	grown.Release()
	require.Len(t, grown.Data, 5<<10)
	fits := &Body{Data: make([]byte, 8<<10)}
	fits.Release()
	require.Empty(t, fits.Data)
}

func TestReadResponseBodyIntoPooledBuffer(t *testing.T) {
	for _, length := range []int64{-1, 10_000} {
		want := strings.Repeat("x", 10_000)
		ctx, rc := InjectResponseContext(context.Background())
		read := func() []byte {
			data, err := readResponseBody(ctx, &http.Response{Header: http.Header{}, ContentLength: length, Body: io.NopCloser(strings.NewReader(want))})
			require.NoError(t, err)
			require.Equal(t, want, string(data))
			return data
		}
		read()
		require.Nil(t, rc.Body)
		rc.PoolBody = true
		data := read()
		require.Equal(t, data, rc.Body.Data)
		require.Equal(t, len(data), cap(data))
		// Another response of the same context without a pooled buffer.
		rc.PoolBody = false
		read()
		require.Nil(t, rc.Body)
	}
}
