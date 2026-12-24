package httpclient

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

const postQuery = `{"query":"{value}"}`

func BenchmarkHTTPPost(b *testing.B) {
	benchmarkHTTPPost(b, postQuery, false, false)
}

func BenchmarkHTTPPostParallel(b *testing.B) {
	benchmarkHTTPPost(b, postQuery, false, true)
}

func BenchmarkHTTPPostLarge(b *testing.B) {
	benchmarkHTTPPost(b, `{"query":"{value}","variables":{"name":"`+strings.Repeat("x", 64<<10)+`"}}`, false, false)
}

func BenchmarkHTTPSFallback(b *testing.B) {
	benchmarkHTTPPost(b, postQuery, true, false)
}

func benchmarkHTTPPost(b *testing.B, body string, useTLS, parallel bool) {
	reply := []byte(`{"data":{"value":42}}`)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Base") != "value" {
			b.Error("missing base header")
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			b.Error(err)
			return
		}
		if _, err := w.Write(reply); err != nil {
			b.Error(err)
		}
	}))
	if useTLS {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	defer srv.Close()
	// Keep the test certificate, but omit the test server's custom dialer.
	base := &http.Transport{
		TLSClientConfig:     srv.Client().Transport.(*http.Transport).TLSClientConfig,
		MaxIdleConnsPerHost: runtime.GOMAXPROCS(0),
	}
	client := &http.Client{Transport: NewDirectHTTP1Transport(base, DirectHTTP1Config{}), Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	input := []byte(fmt.Sprintf(`{"method":"POST","url":"%s/graphql","body":%s}`, srv.URL, body))
	worker := func() func() {
		ctx, rc := InjectResponseContext(b.Context())
		return func() {
			// Ordinary transports append headers to the provided map.
			got, err := Do(client, ctx, http.Header{"X-Base": {"value"}}, input)
			if err != nil || rc.StatusCode != 200 || !bytes.Equal(got, reply) {
				b.Error("unexpected response", rc.StatusCode, err)
			}
		}
	}
	run := worker()
	run()
	b.ReportAllocs()
	b.ResetTimer()
	if parallel {
		b.RunParallel(func(pb *testing.PB) {
			request := worker()
			for pb.Next() {
				request()
			}
		})
		return
	}
	for b.Loop() {
		run()
	}
}
