package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestRequestMiddlewarePreservesFirstHeaderSemantics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		header  http.Header
		want    string
		limited bool
	}{
		{"absent encoding", http.Header{"Content-Type": {"application/json"}}, "abc", true},
		{"encoding without values", http.Header{"Content-Encoding": nil}, "abc", true},
		{"empty first encoding", http.Header{"Content-Encoding": {"", "gzip"}}, "abc", true},
		{"whitespace encoding", http.Header{"Content-Encoding": {"  "}}, "abc", true},
		{"multipart first", http.Header{"Content-Type": {"multipart/form-data; boundary=a", "application/json"}}, "abcdef", false},
		{"multipart second", http.Header{"Content-Type": {"text/plain", "multipart/form-data"}}, "abc", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("abcdef"))
			req.Header = tc.header
			req.Header.Set("Cookie", "user=1; feature_flag=preview")
			calls := 0
			next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				calls++
				require.Same(t, req, r)
				require.NotContains(t, r.Header, "Content-Encoding")
				require.Equal(t, "user=1; feature_flag=preview", r.Header.Get("Cookie"))
				body, err := io.ReadAll(r.Body)
				if tc.limited {
					require.Equal(t, &http.MaxBytesError{Limit: 3}, err)
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, tc.want, string(body))
			})
			handler := HandleCompression(zap.NewNop())(RequestSize(3)(CookieWhitelist(nil, []string{"feature_flag"})(next)))
			handler.ServeHTTP(httptest.NewRecorder(), req)
			require.Equal(t, 1, calls)
		})
	}
}

func TestEmptyCookieWhitelistReturnsTheNextHandler(t *testing.T) {
	next := http.NewServeMux()
	require.Same(t, next, CookieWhitelist(nil, []string{"feature_flag"})(next))
}

func BenchmarkRequestHeaderMiddleware(b *testing.B) {
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Body == nil {
			b.Error("missing body")
		}
	})
	handler := HandleCompression(zap.NewNop())(RequestSize(4096)(CookieWhitelist(nil, []string{"feature_flag"})(next)))
	request := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	b.Run("serial", func(b *testing.B) {
		req := request()
		body := req.Body
		handler.ServeHTTP(nil, req)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			req.Body = body
			handler.ServeHTTP(nil, req)
		}
	})
	b.Run("parallel", func(b *testing.B) {
		handler.ServeHTTP(nil, request())
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			req := request()
			body := req.Body
			for pb.Next() {
				req.Body = body
				handler.ServeHTTP(nil, req)
			}
		})
	})
}
