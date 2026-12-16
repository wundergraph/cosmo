package middleware

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"

	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/stretchr/testify/require"
)

func TestRequestIdentityMatchesRequestIDThenRealIP(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, 17)
	for _, tc := range []struct {
		name   string
		header http.Header
	}{
		{"direct connection", nil},
		{"true client takes precedence", http.Header{"True-Client-Ip": {"203.0.113.1", "203.0.113.2"}, "X-Real-Ip": {"192.0.2.1"}, "X-Forwarded-For": {"192.0.2.2"}}},
		{"empty first value falls back to real IP", http.Header{"True-Client-Ip": {"", "203.0.113.1"}, "X-Real-Ip": {"192.0.2.1"}, "X-Forwarded-For": {"192.0.2.2"}}},
		{"invalid first address prevents fallback", http.Header{"X-Real-Ip": {"invalid"}, "X-Forwarded-For": {"192.0.2.3"}}},
		{"first forwarded address", http.Header{"X-Forwarded-For": {"2001:db8::1, 192.0.2.5", "192.0.2.6"}}},
		{"scoped address", http.Header{"True-Client-Ip": {"fe80::a%eth0"}, "X-Real-Ip": {"192.0.2.1"}}},
		{"mapped IPv6 with original spelling", http.Header{"X-Real-Ip": {"::FFFF:192.0.2.2"}}},
		{"leading space is invalid", http.Header{"X-Forwarded-For": {" 192.0.2.4"}}},
		{"empty address list", http.Header{"X-Real-Ip": {}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/graphql", nil)
			req.RemoteAddr = "127.0.0.1:1234"
			maps.Copy(req.Header, tc.header)
			req.Header["X-Request-Id"] = []string{"exact id", "second"}
			run := func(mw func(http.Handler) http.Handler) []string {
				var got []string
				mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					require.Equal(t, 17, r.Context().Value(key{}))
					require.Equal(t, req.Header, r.Header)
					got = append(got, chimw.GetReqID(r.Context()), r.RemoteAddr)
				})).ServeHTTP(httptest.NewRecorder(), req)
				require.Equal(t, "127.0.0.1:1234", req.RemoteAddr)
				require.Empty(t, chimw.GetReqID(req.Context()))
				return got
			}
			want := run(func(next http.Handler) http.Handler { return chimw.RequestID(chimw.RealIP(next)) })
			require.Equal(t, want, run(RequestIdentity))
		})
	}
}

func TestRequestIdentityUsesConfiguredHeaderAndSharedSequence(t *testing.T) {
	host, err := os.Hostname()
	require.NoError(t, err)
	require.Regexp(t, "^"+regexp.QuoteMeta(host)+"/[a-zA-Z0-9]{10}-$", requestIDPrefix)
	require.Regexp(t, "^localhost/[a-zA-Z0-9]{10}-$", newRequestIDPrefix("unexpected", errors.New("no hostname")))
	require.Regexp(t, "^localhost/[a-zA-Z0-9]{10}-$", newRequestIDPrefix("", nil))
	for _, n := range []uint64{0, 1, 100, 999999, 1000000, math.MaxUint64} {
		require.Equal(t, fmt.Sprintf("%s%06d", requestIDPrefix, n), formatRequestID(n))
	}
	var ids []string
	handler := RequestIdentity(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ids = append(ids, chimw.GetReqID(r.Context()))
	}))
	n := chimw.NextRequestID()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)
	req.Header["X-Request-Id"] = []string{"", "ignored"}
	handler.ServeHTTP(httptest.NewRecorder(), req)
	old := chimw.RequestIDHeader
	t.Cleanup(func() { chimw.RequestIDHeader = old })
	chimw.RequestIDHeader = "x-custom-id"
	req.Header.Set("X-Request-ID", "other")
	req.Header.Set("X-Custom-ID", "supplied")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	require.Equal(t, []string{formatRequestID(n + 1), formatRequestID(n + 2), "supplied"}, ids)
	require.Equal(t, n+3, chimw.NextRequestID())
}
