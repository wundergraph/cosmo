package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	chimw "github.com/go-chi/chi/v5/middleware"
)

func BenchmarkRequestIdentity(b *testing.B) {
	for _, name := range []string{"generated", "forwarded"} {
		req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "cosmo-bench")
		if name == "forwarded" {
			req.Header.Set("X-Request-ID", "client-id")
			req.Header.Set("X-Forwarded-For", "192.0.2.1, 192.0.2.2")
		}
		next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if chimw.GetReqID(r.Context()) == "" || r.RemoteAddr == "" {
				b.Error("missing identity")
			}
		})
		handler := RequestIdentity(next)
		b.Run(name+"/serial", func(b *testing.B) {
			handler.ServeHTTP(nil, req)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				handler.ServeHTTP(nil, req)
			}
		})
		b.Run(name+"/parallel", func(b *testing.B) {
			handler.ServeHTTP(nil, req)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					handler.ServeHTTP(nil, req)
				}
			})
		})
	}
}
