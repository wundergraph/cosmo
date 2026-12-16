package http1

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseRequest(t *testing.T) {
	const post = "POST /graphql?op=Name&raw= HTTP/1.1\r\nhoST: example.org:80\r\n" +
		"content-length: 003\r\nX-Test: first \t\r\nX-Other:\tsecond\r\nX-Test: third\r\n" +
		"Connection: keep-alive\r\nConnection: foo, CLOSE\r\nAccept: application/json\r\n\r\nabc"
	const get = "GET /? HTTP/1.1\r\nHost: [::1]\r\nConnection: disclose\r\n\r\n"
	for _, tc := range []struct{ name, wire string }{
		{"POST with repeated fields and a body", post},
		{"GET with an empty query and an IPv6 host", get},
		{"GET with a similar query key and wg_sse as a value", "GET /graphql?op=wg_sse&wg_sse_extra=1 HTTP/1.1\r\nHost: test\r\n\r\n"},
		{"OPTIONS with zero content length", "OPTIONS /graphql HTTP/1.1\r\nHost: test\r\nContent-Length: 0\r\n\r\n"},
		{"HEAD with only a host header", "HEAD / HTTP/1.1\r\nHost: test\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := tc.wire
			want, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire)))
			require.NoError(t, err)
			data := []byte(wire + get)
			r, n := ParseRequest(data, strings.Index(wire, "\r\n\r\n")+4)
			require.NotNil(t, r)
			require.Equal(t, len(wire), n)
			after, consumed := ParseRequest(data[n:], 0)
			require.Equal(t, len(get), consumed)
			require.Equal(t, "/?", after.RequestURI)
			clear(data)

			readBody := func(req *http.Request) string {
				if req.ContentLength == 0 {
					require.Equal(t, http.NoBody, req.Body)
				}
				b, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.NoError(t, req.Body.Close())
				req.Body = nil
				return string(b)
			}
			require.Equal(t, readBody(want), readBody(r))
			require.Equal(t, want, r)
			for k, vs := range r.Header {
				r.Header[k] = append(vs, "appended")
				want.Header.Add(k, "appended")
			}
			require.Equal(t, want.Header, r.Header)
		})
	}
}

func TestParseRequestReturnsAllBytesForFallback(t *testing.T) {
	const line = "POST /graphql HTTP/1.1\r\n"
	const header = line + "Host: test\r\n"
	check := func(wire string, limit int) {
		t.Helper()
		data := []byte(wire)
		req, n := ParseRequest(data, limit)
		require.Nil(t, req, "%q", wire)
		require.Zero(t, n)
		require.Equal(t, wire, string(data))
	}
	check(header+"\r\n", len(header)+1)
	check(header, 0)
	check("GET / HTTP/1.1\r\n\r\n", 0)
	check("\r\n"+header+"\r\n", 0)
	check("GET / HTTP/1.1\nHost: test\n\n", 0)
	check(line+"Host: test\r\r\n\r\n", 0)
	check(header+"Content-Length: 1\r\nContent-Length: 2\r\n\r\nab", 0)
	const prefix = header + "X-Padding: "
	padding := strings.Repeat("x", http.DefaultMaxHeaderBytes-len(prefix)-4)
	for _, limit := range []int{0, -1} {
		req, n := ParseRequest([]byte(prefix+padding+"\r\n\r\nbody"), limit)
		require.NotNil(t, req)
		require.Equal(t, http.DefaultMaxHeaderBytes, n)
		check(prefix+padding+"x\r\n\r\n", limit)
	}
	check(header+"Content-Length: 4\r\n\r\nabc", 0)
	for _, first := range []string{
		"GET /graphql?wg_sse HTTP/1.1", "POST /graphql?op=x&wg_sse=false HTTP/1.1",
		"GET / HTTP/1.0", "GET / HTTP/2.0", "CONNECT test:80 HTTP/1.1",
		"TRACE / HTTP/1.1", "OPTIONS * HTTP/1.1", "GET /x%20y HTTP/1.1",
		"GET /x#frag HTTP/1.1", "GET /a\tb HTTP/1.1", "GET / a HTTP/1.1",
		"GET http://test/ HTTP/1.1", "PRI * HTTP/2.0",
	} {
		check(first+"\r\nHost: test\r\n\r\n", 0)
	}
	for _, fields := range []string{
		"X-Name: missing host", "X: one\r\nX: two", "Host: ", "Host: x y", "Host: x\r\nHost: x",
		"Host: test\r\nBad name: hi", "Host: test\r\nInvalid", "Host: test\r\nX: \x00",
		"Host: test\r\n Content-Length: 0", "Host: test\r\nX: 1\nY: 2",
	} {
		check(line+fields+"\r\n\r\n", 0)
	}
	for _, field := range []string{
		"Content-Length: 0, 0", "Content-Length: 0\r\nTransfer-Encoding: chunked",
		"Transfer-Encoding: chunked\r\nContent-Length: 0",
		"Content-Length: 0\r\nContent-Length: 0", "Content-Length: -1", "Content-Length: +0",
		"Content-Length:", "Content-Length: 18446744073709551616", "Content-Length: 2147483648", "Content-Length: 0x0",
		"Transfer-Encoding: chunked", "Trailer: X-Status", "Expect: 100-continue",
		"upGRADE: websocket", "Connection: Keep-Alive, UpGrade", "Pragma: no-cache",
		"Accept: */*, TEXT/EVENT-stream", "Accept: multipart/mixed; deferSpec=20220824",
	} {
		check(header+field+"\r\n\r\n", 0)
	}
}

func BenchmarkParseRequest(b *testing.B) {
	wire := []byte("POST /graphql HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: 15\r\n\r\n" + `{"query":"{a}"}`)
	readBody := func(b *testing.B, r *http.Request) {
		if n, err := io.Copy(io.Discard, r.Body); err != nil || n != 15 {
			b.Fatalf("read %d bytes, error %v", n, err)
		}
		if err := r.Body.Close(); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("ReadRequest", func(b *testing.B) {
		src := bytes.NewReader(wire)
		br := bufio.NewReader(src)
		b.ReportAllocs()
		for b.Loop() {
			src.Reset(wire)
			br.Reset(src)
			r, err := http.ReadRequest(br)
			if err != nil {
				b.Fatal(err)
			}
			readBody(b, r)
		}
	})
	b.Run("ParseRequest", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			r, n := ParseRequest(wire, 0)
			if n != len(wire) {
				b.Fatalf("consumed %d bytes", n)
			}
			readBody(b, r)
		}
	})
}
