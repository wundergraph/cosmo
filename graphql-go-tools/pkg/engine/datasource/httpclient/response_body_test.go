package httpclient

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
)

type trackedBody struct {
	io.Reader

	closes int
	err    error
}

func (b *trackedBody) Close() error {
	b.closes++
	return b.err
}

func compressedBody(t testing.TB, encoding, data string) []byte {
	t.Helper()
	var dst bytes.Buffer
	var writer io.WriteCloser
	if encoding == EncodingGzip {
		writer = gzip.NewWriter(&dst)
	} else {
		var err error
		writer, err = flate.NewWriter(&dst, flate.DefaultCompression)
		require.NoError(t, err)
	}
	_, err := io.WriteString(writer, data)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return dst.Bytes()
}

func TestReadResponseBody(t *testing.T) {
	payload := strings.Repeat("ab", 9000)
	gz := compressedBody(t, EncodingGzip, payload)
	df := compressedBody(t, EncodingDeflate, payload)
	closeErr := errors.New("close failed")
	for _, tc := range []struct {
		name, encoding string
		reader         io.Reader
		length         int64
		hint           int
		closeErr       error
		want           string
		capacity       int
		wantErr        error
	}{
		{"default", "", strings.NewReader("ok"), -1, 0, nil, "ok", 1024, nil},
		{"unrepresentable length", "", strings.NewReader("ok"), math.MaxInt64, 0, nil, "", 0, io.ErrUnexpectedEOF},
		{"exact hint", "", strings.NewReader("abcd"), -1, 4, nil, "abcd", 4, nil},
		{"error on probe", "", io.MultiReader(strings.NewReader("ab"), iotest.ErrReader(io.ErrUnexpectedEOF)), -1, 2, nil, "", 0, io.ErrUnexpectedEOF},
		{"length", "", strings.NewReader(payload), int64(len(payload)), 1, nil, payload, len(payload), nil},
		{"fragmented", "", iotest.OneByteReader(strings.NewReader("data")), -1, 2000, nil, "data", 2000, nil},
		{"grow", "", strings.NewReader(payload), -1, 0, nil, payload, 32768, nil},
		{"underestimate", "", strings.NewReader(strings.Repeat("p", 262145)), -1, 262144, nil, strings.Repeat("p", 262145), 524288, nil},
		{"unrepresentable hint", "", strings.NewReader("ok"), -1, math.MaxInt, nil, "ok", 1024, nil},
		{"gzip", EncodingGzip, bytes.NewReader(gz), int64(len(gz)), 0, nil, payload, 32768, nil},
		{"invalid gzip header", EncodingGzip, strings.NewReader("not a gzip stream"), -1, 0, nil, "", 0, gzip.ErrHeader},
		{"truncated gzip", EncodingGzip, bytes.NewReader(gz[:len(gz)-1]), -1, 0, nil, "", 0, io.ErrUnexpectedEOF},
		{"deflate", EncodingDeflate, bytes.NewReader(df), int64(len(df)), 96000, nil, payload, 96000, nil},
		{"deflate framing error", EncodingDeflate, io.MultiReader(bytes.NewReader(df), iotest.ErrReader(io.ErrUnexpectedEOF)), -1, 0, nil, "", 0, io.ErrUnexpectedEOF},
		{"truncated deflate", EncodingDeflate, bytes.NewReader(df[:len(df)-1]), -1, 0, nil, "", 0, io.ErrUnexpectedEOF},
		{"short length", "", strings.NewReader("ab"), 3, 0, nil, "", 0, io.ErrUnexpectedEOF},
		{"partial", "", io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(io.ErrUnexpectedEOF)), 10, 0, closeErr, "", 0, io.ErrUnexpectedEOF},
		{"close error", "", strings.NewReader("ok"), 2, 0, closeErr, "", 0, closeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &trackedBody{Reader: tc.reader, err: tc.closeErr}
			response := &http.Response{Header: http.Header{ContentEncodingHeader: {tc.encoding}}, ContentLength: tc.length, Body: body}
			got, err := ReadResponseBody(WithHTTPClientSizeHint(t.Context(), tc.hint), response)
			require.ErrorIs(t, err, tc.wantErr)
			require.Equal(t, 1, body.closes)
			require.Equal(t, tc.want, string(got))
			require.Equal(t, tc.capacity, cap(got))
		})
	}
	for _, body := range []io.ReadCloser{http.NoBody, io.NopCloser(strings.NewReader(""))} {
		buf, err := ReadResponseBody(t.Context(), &http.Response{Header: http.Header{ContentEncodingHeader: {EncodingGzip}}, Body: body})
		require.NoError(t, err)
		require.Equal(t, []byte{}, buf)
	}
}

type shortResponseBody struct {
	*strings.Reader

	firstCapacity int
}

func (b *shortResponseBody) Read(p []byte) (int, error) {
	if b.firstCapacity == 0 {
		b.firstCapacity = cap(p)
	}
	return b.Reader.Read(p)
}

func TestReadResponseBodyOverstatedLength(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hint, want int
	}{
		{"no hint", 0, 1 << 20},
		{"small hint", 4096, 1 << 20},
		{"large hint", 2 << 20, 2 << 20},
		{"invalid hint", math.MaxInt, 1 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &shortResponseBody{Reader: strings.NewReader("ok")}
			res := &http.Response{ContentLength: 2_000_000_000, Body: io.NopCloser(body)}
			got, err := ReadResponseBody(WithHTTPClientSizeHint(t.Context(), tc.hint), res)
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			require.Nil(t, got)
			require.Equal(t, tc.want, body.firstCapacity)
		})
	}
}

func TestResponseSize(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		size, hint, length, capacity int
	}{
		{"exact length", 64 << 10, 0, 64 << 10, 64 << 10},
		{"large hint", 900 << 10, 1 << 20, -1, 1 << 20},
		{"large length", 900 << 10, 1, 900 << 10, 900 << 10},
		{"grow past initial limit", 1<<20 + 1, 0, 1<<20 + 1, 2 << 20},
		{"length below hint", 1500 << 10, 2 << 20, 1500 << 10, 1500 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := strings.Repeat("x", tc.size)
			res := &http.Response{ContentLength: int64(tc.length), Body: io.NopCloser(strings.NewReader(payload))}
			got, err := ReadResponseBody(WithHTTPClientSizeHint(t.Context(), tc.hint), res)
			require.NoError(t, err)
			require.Equal(t, payload, string(got))
			require.Equal(t, tc.capacity, cap(got))
		})
	}
}

func TestDeflateTrailingData(t *testing.T) {
	compressed := compressedBody(t, EncodingDeflate, "payload")
	body := &trackedBody{Reader: bytes.NewReader(append(compressed, 'x'))}
	got, err := ReadResponseBody(t.Context(), &http.Response{Header: http.Header{ContentEncodingHeader: {EncodingDeflate}}, Body: body})
	require.NoError(t, err)
	require.Equal(t, "payload", string(got))
	require.Equal(t, 1, body.closes)
}

func TestResponseBodyOwnership(t *testing.T) {
	read := func(value string) []byte {
		data, err := ReadResponseBody(t.Context(), &http.Response{
			Header: http.Header{ContentEncodingHeader: {EncodingGzip}},
			Body:   io.NopCloser(bytes.NewReader(compressedBody(t, EncodingGzip, value))),
		})
		require.NoError(t, err)
		return data
	}
	first := read("one")
	second := read("two")
	require.Equal(t, []byte("one"), first)
	require.Equal(t, []byte("two"), second)
}

func TestDoResponseBodyFailure(t *testing.T) {
	body := &trackedBody{Reader: iotest.ErrReader(io.ErrUnexpectedEOF)}
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadGateway, Body: body}, nil
	})}
	ctx, rc := InjectResponseContext(t.Context())
	data, err := Do(client, ctx, nil, []byte(`{"url":"http://example.test"}`))
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Nil(t, data)
	require.Equal(t, 1, body.closes)
	require.Equal(t, http.StatusBadGateway, rc.StatusCode)
}
