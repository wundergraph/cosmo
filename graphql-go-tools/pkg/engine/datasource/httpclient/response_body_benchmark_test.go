package httpclient

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

func BenchmarkHTTPResponse(b *testing.B) {
	const input = `{"method":"POST","url":"http://example.test/graphql","body":{"query":"{value}"}}`
	for _, tc := range []struct {
		name       string
		size, hint int
	}{
		{"identity", 80000, 0},
		{EncodingGzip, 80000, 0},
		{"large-hint", 900 << 10, 1 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			payload := []byte(strings.Repeat("a", tc.size))
			ctx := b.Context()
			length := int64(len(payload))
			if tc.hint > 0 {
				ctx = WithHTTPClientSizeHint(ctx, tc.hint)
				length = -1
			}
			header := make(http.Header)
			wire := payload
			if tc.name == EncodingGzip {
				var buf bytes.Buffer
				gz := gzip.NewWriter(&buf)
				if _, err := gz.Write(payload); err != nil {
					b.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					b.Fatal(err)
				}
				wire = buf.Bytes()
				length = int64(len(wire))
				header.Set(ContentEncodingHeader, tc.name)
			}
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(wire)), ContentLength: length,
				}, nil
			})}
			run := func() {
				got, err := Do(client, ctx, nil, []byte(input))
				if err != nil || !bytes.Equal(got, payload) {
					b.Fatal("response mismatch", err)
				}
			}
			run()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
		})
	}
}
