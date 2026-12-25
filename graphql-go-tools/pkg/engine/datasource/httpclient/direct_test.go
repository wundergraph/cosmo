package httpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

type directStub struct {
	roundTripFunc

	attempt func(ctx context.Context, base http.Header, url, method, headers, body []byte, timeout time.Duration) ([]byte, bool, error)
}

func (d directStub) DoDirect(ctx context.Context, base http.Header, url, method, headers, body []byte, timeout time.Duration) ([]byte, bool, error) {
	return d.attempt(ctx, base, url, method, headers, body, timeout)
}

func TestDoDirectDispatch(t *testing.T) {
	const input = `{"method":"\u0050OST","url":"http://example.test/\u0061","header":{"X-Key":["a\\b"]},"body":"say \"hi\""}`
	ctx, rc := InjectResponseContext(t.Context())
	for _, tc := range []struct {
		name          string
		handled       bool
		err           error
		want          string
		fallbackCalls int
	}{
		{"handled", true, nil, "direct", 0},
		{"declined", false, nil, "fallback", 1},
		{"failed", true, io.ErrUnexpectedEOF, "", 0},
		{"failed before handling", false, io.ErrClosedPipe, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{"X-Key": {"first"}}
			want := headers.Clone()
			plain := roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tc.err != nil {
					return nil, tc.err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})
			_, err := Do(&http.Client{Transport: plain}, t.Context(), want, []byte(input))
			require.ErrorIs(t, err, tc.err)

			attempts, fallbacks := 0, 0
			client := &http.Client{Timeout: 3 * time.Second, Transport: directStub{
				attempt: func(got context.Context, base http.Header, url, method, extra, body []byte, timeout time.Duration) ([]byte, bool, error) {
					attempts++
					require.Same(t, rc, GetResponseContext(got))
					require.Equal(t, http.Header{"X-Key": {"first"}}, base)
					require.Equal(t, "http://example.test/a", string(url))
					require.Equal(t, "POST", string(method))
					require.Equal(t, `{"X-Key":["a\\b"]}`, string(extra))
					require.Equal(t, `say "hi"`, string(body))
					require.Equal(t, 3*time.Second, timeout)
					if tc.err != nil {
						return nil, tc.handled, tc.err
					}
					// Neither the map nor its values may leak wrapper changes.
					base["X-Key"][0] = "wrapper"
					base.Set("Traceparent", "attempt")
					return []byte("direct"), tc.handled, nil
				},
				roundTripFunc: func(req *http.Request) (*http.Response, error) {
					fallbacks++
					require.Equal(t, []string{"first", `a\b`}, req.Header.Values("X-Key"))
					return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader("fallback"))}, nil
				},
			}}
			got, err := Do(client, ctx, headers, []byte(input))
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.want, string(got))
			require.Equal(t, 1, attempts)
			require.Equal(t, tc.fallbackCalls, fallbacks)
			require.Equal(t, want, headers)
		})
	}
}

func TestDoDirectDelegatingWrapper(t *testing.T) {
	input := []byte(`{"url":"http://example.test/","header":{"Authorization":["Bearer test"]}}`)
	plain := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, []string{"Bearer test"}, req.Header.Values("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
	})}
	want := make(http.Header)
	_, err := Do(plain, t.Context(), want, input)
	require.NoError(t, err)

	wrapper := directStub{
		attempt: func(ctx context.Context, base http.Header, _, _, _, _ []byte, _ time.Duration) ([]byte, bool, error) {
			data, err := Do(plain, ctx, base, input)
			return data, true, err
		},
	}
	got := make(http.Header)
	ctx, rc := InjectResponseContext(t.Context())
	_, err = Do(&http.Client{Transport: wrapper}, ctx, got, input)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, want, rc.Request.Header)
}

func TestDoDirectOverlappingHeaderValues(t *testing.T) {
	plain := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
	})
	run := func(transport http.RoundTripper) http.Header {
		t.Helper()
		// Header.Clone would remove the overlap between these two slices.
		values := []string{"first", "old"}
		headers := http.Header{"X-A": values[:1], "X-B": values[1:]}
		input := []byte(`{"url":"http://example.test/","header":{"X-A":["new"]}}`)
		_, err := Do(&http.Client{Transport: transport}, t.Context(), headers, input)
		require.NoError(t, err)
		return headers
	}
	want := run(plain)
	require.Equal(t, "new", want.Get("X-B"))
	tr := testTransport(t, DirectHTTP1Config{})
	tr.base.RegisterProtocol("http", plain)
	conn := &scriptedConn{src: strings.NewReader(okFrame)}
	queuedConn(tr, "example.test:80", conn)
	require.Equal(t, want, run(tr))
	require.Empty(t, conn.dst.String())
	// A wrapper must also fall back before cloning the header values.
	require.Equal(t, want, run(directStub{roundTripFunc: plain}))
}

func TestDoDirectHeaderParity(t *testing.T) {
	const auth = `{"Authorization":["Bearer test"]}`
	for _, tc := range []struct {
		name    string
		base    http.Header
		overlay string
	}{
		{"authorization", http.Header{}, auth},
		{"append", http.Header{"X-Key": {"first"}}, `{"Authorization":["Bearer test"],"X-Key":["second","third"]}`},
		{"nil", nil, auth},
		{"defaults", http.Header{}, ""},
		{"existing defaults", http.Header{"Accept": {"text/plain"}, "Accept-Encoding": {"br"}, "Content-Type": {"text/plain"}}, ""},
	} {
		for _, route := range []struct{ name, header, value string }{
			{"accepted", "", ""},
			{"declined trailer", "Trailer", "X-Checksum"},
			{"declined upgrade", "Upgrade", "websocket"},
			{"declined expect", "Expect", "100-continue"},
		} {
			t.Run(tc.name+"/"+route.name, func(t *testing.T) {
				input := SetInputHeader([]byte(`{"url":"http://example.test/"}`), []byte(tc.overlay))
				if route.header != "" {
					var err error
					input, err = jsonparser.Set(input, []byte(`["`+route.value+`"]`), "header", route.header)
					require.NoError(t, err)
				}
				plain := roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
				})
				run := func(transport http.RoundTripper) (caller, recorded http.Header) {
					t.Helper()
					ctx, rc := InjectResponseContext(t.Context())
					caller = tc.base.Clone()
					_, err := Do(&http.Client{Transport: transport}, ctx, caller, input)
					require.NoError(t, err)
					return caller, rc.Response.Request.Header
				}
				want, plainRecorded := run(plain)
				tr := testTransport(t, DirectHTTP1Config{})
				conn := &scriptedConn{src: strings.NewReader(okFrame)}
				queuedConn(tr, "example.test:80", conn)
				// Route fallback through the same in-memory RoundTripper.
				tr.base.RegisterProtocol("http", plain)
				got, recorded := run(tr)
				require.Equal(t, route.header == "", conn.dst.Len() > 0)
				require.Equal(t, plainRecorded, recorded)
				require.Equal(t, want, got)
				if tc.overlay != "" {
					require.Equal(t, "Bearer test", recorded.Get("Authorization"))
				}

				control := http.Header{"Cache-Control": {"max-age=60"}}
				policy := caching.CachePolicyOf(control, got, 0)
				require.Equal(t, caching.CachePolicyOf(control, want, 0), policy)
				require.Equal(t, tc.base != nil && tc.overlay != "", policy.Private)
				vary := []string{"accept-encoding", "x-key"}
				require.Equal(t, caching.VaryDigest(vary, want), caching.VaryDigest(vary, got))
				if tc.base != nil {
					require.Equal(t, recorded, got)
					require.Equal(t, []string{"gzip", "deflate"}, got.Values("Accept-Encoding"))
					require.NotEqual(t, caching.VaryDigest(vary, tc.base), caching.VaryDigest(vary, want))
				}
			})
		}
	}
}

func TestDoDirectHeaderPublication(t *testing.T) {
	base := http.Header{"X-Key": {"first"}}
	original := base.Clone()
	accept := false
	tr := testTransport(t, DirectHTTP1Config{AttemptTracer: attemptTracerFunc(func(req *http.Request) (context.Context, DirectAttemptFinishHook, bool) {
		require.Equal(t, original, base)
		require.Equal(t, "Bearer test", req.Header.Get("Authorization"))
		req.Header.Set("Traceparent", "attempt")
		return req.Context(), nil, accept
	})})
	const overlay = `{"Authorization":["Bearer test"],"X-Key":["second"]}`
	// A late decline must leave the entire input available for fallback.
	_, handled, err := dispatchDirect(tr, t.Context(), base, false, []byte("http://example.test/"), nil, []byte(overlay), nil, 0)
	require.NoError(t, err)
	require.False(t, handled)
	require.Equal(t, original, base)

	accept = true
	conn := &scriptedConn{src: strings.NewReader(okFrame)}
	queuedConn(tr, "example.test:80", conn)
	input := SetInputHeader([]byte(`{"url":"http://example.test/"}`), []byte(overlay))
	_, err = Do(&http.Client{Transport: tr}, t.Context(), base, input)
	require.NoError(t, err)
	require.Contains(t, conn.dst.String(), "Authorization: Bearer test\r\n")
	require.Contains(t, conn.dst.String(), "Traceparent: attempt\r\n")
	require.Equal(t, []string{"Bearer test"}, base.Values("Authorization"))
	require.Equal(t, []string{"first", "second"}, base.Values("X-Key"))
	require.Empty(t, base.Values("Traceparent"))
}

func TestDoRequiresHTTPClient(t *testing.T) {
	for _, name := range []string{"trace", "httptrace", "query", "cookies", "redirects"} {
		t.Run(name, func(t *testing.T) {
			ctx, rc := InjectResponseContext(t.Context())
			input := []byte(`{"url":"http://example.test/a"}`)
			query := ""
			calls := 0
			client := &http.Client{Transport: directStub{
				roundTripFunc: func(req *http.Request) (*http.Response, error) {
					calls++
					require.Equal(t, query, req.URL.RawQuery)
					return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"X-Test": {"ok"}}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				},
			}}
			switch name {
			case "trace":
				input = SetInputFlag(input, TRACE)
			case "httptrace":
				ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{})
			case "query":
				input = SetInputQueryParams(input, []byte(`[{"name":"key","value":"1"}]`))
				query = "key=1"
			case "cookies":
				jar, err := cookiejar.New(nil)
				require.NoError(t, err)
				client.Jar = jar
			case "redirects":
				client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			}
			headers := make(http.Header)
			data, err := Do(client, ctx, headers, input)
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, rc.Request.Header, headers)
			require.Equal(t, 200, rc.StatusCode)
			require.Equal(t, "GET", rc.Request.Method)
			require.Equal(t, http.Header{"X-Test": {"ok"}}, rc.Response.Header)
			if name == "trace" {
				require.JSONEq(t, `{"extensions":{"trace":{"request":{"method":"GET","url":"http://example.test/a","headers":{"Accept":["application/json"],"Content-Type":["application/json"],"Accept-Encoding":["gzip","deflate"]}},"response":{"status_code":200,"status":"200 OK","headers":{"X-Test":["ok"]},"body_size":2}}}}`, string(data))
			} else {
				require.Equal(t, "{}", string(data))
			}
		})
	}
}

// Build a standalone direct attempt with borrowed headers.
func buildDirectHTTPRequest(ctx context.Context, baseHeaders http.Header, url, method, headers, body []byte) (*http.Request, bool) {
	return prepareDirectHTTPRequest(ctx, baseHeaders, url, method, headers, body, false)
}

func TestBuildDirectHTTPRequest(t *testing.T) {
	ctx, rc := InjectResponseContext(t.Context())
	base := http.Header{"X-Key": {"caller"}, "Accept-Encoding": {"br"}}
	for range 2 {
		req, ok := buildDirectHTTPRequest(ctx, base, []byte("http://example.test/q?x=1"), []byte("POST"), []byte(`{"X-Key":["","new\u0020value",2]}`), []byte("body"))
		require.True(t, ok)
		require.Same(t, rc, GetResponseContext(req.Context()))
		require.Equal(t, "POST", req.Method)
		require.Equal(t, "http://example.test/q?x=1", req.URL.String())
		require.Equal(t, http.Header{
			"X-Key":           {"caller", "new value", "2"},
			"Accept":          {"application/json"},
			"Content-Type":    {"application/json"},
			"Accept-Encoding": {"gzip", "deflate"},
		}, req.Header)
		require.Equal(t, int64(4), req.ContentLength)
		require.Equal(t, http.NoBody, req.Body)
		require.Nil(t, req.GetBody)
		req.Header["X-Key"][0] = "changed"
		require.Equal(t, http.Header{"X-Key": {"caller"}, "Accept-Encoding": {"br"}}, base)
		res := &http.Response{StatusCode: 429}
		SetResponseStatus(ctx, req, res)
		require.Equal(t, &ResponseContext{Request: req, Response: res, StatusCode: 429}, rc)
		SetResponseStatus(ctx, req, nil)
		require.Equal(t, &ResponseContext{Request: req}, rc)
	}
	req, ok := buildDirectHTTPRequest(ctx, nil, []byte("http://example.test"), nil, []byte(`{"X-Key":["bad\q"]}`), nil)
	require.Nil(t, req)
	require.False(t, ok)
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("unexpected request") })}
	SetResponseStatus(ctx, &http.Request{}, &http.Response{StatusCode: 410})
	data, err := Do(client, ctx, nil, []byte(`{"url":"http://[bad"}`))
	require.Nil(t, data)
	require.EqualError(t, err, `parse "http://[bad": missing ']' in host`)
	require.Equal(t, &ResponseContext{}, rc)
}

func TestDirectRequestValidation(t *testing.T) {
	check := func(url, method string, header http.Header, extra string) {
		t.Helper()
		var raw []byte
		if extra != "" {
			raw = []byte(extra)
		}
		req, ok := buildDirectHTTPRequest(t.Context(), header, []byte(url), []byte(method), raw, nil)
		require.False(t, ok)
		require.Nil(t, req)
	}
	const url = "http://127.0.0.1:1/graphql"
	for _, u := range []string{"ftp://example.test", "http://user:pass@example.test", "http:///missing", "http://[", "http://bad host", "http://é.com"} {
		check(u, "POST", nil, "")
	}
	for _, h := range []string{"Bad Key", "Connection", "Expect", "Upgrade", "Trailer", "tRaNSFER-Encoding", "Content-Length", "Host"} {
		check(url, "POST", http.Header{h: {"x"}}, "")
	}
	check(url, "POST", nil, `{"X":["bad\r\nvalue"]}`)
	check(url, "POST", nil, `{"X":["bad\q"]}`)
	check("http://[fe80::1%25lo]/", "GET", nil, "")
	check(url+"?bad query", "GET", nil, "")
	check(url, "CONNECT", nil, "")
	check(url, "BAD METHOD", nil, "")
}

func TestDoDirectAttemptState(t *testing.T) {
	for _, input := range []string{`{"url":"http://example.test/"}`, `{"url":"http://example.test/","method":""}`} {
		ctx, rc := InjectResponseContext(t.Context())
		*rc = ResponseContext{StatusCode: 410, Request: &http.Request{}, Response: &http.Response{StatusCode: 410}}
		client := &http.Client{Transport: directStub{
			attempt: func(ctx context.Context, base http.Header, url, method, extra, body []byte, _ time.Duration) ([]byte, bool, error) {
				require.Equal(t, &ResponseContext{}, GetResponseContext(ctx))
				require.Equal(t, []byte(http.MethodGet), method)
				req, ok := buildDirectHTTPRequest(ctx, base, url, method, extra, body)
				require.True(t, ok)
				resp := &http.Response{Request: req, StatusCode: 503, Header: http.Header{"Retry-After": {"15"}}}
				SetResponseStatus(ctx, req, resp)
				return nil, true, io.ErrUnexpectedEOF
			},
		}}
		data, err := Do(client, ctx, nil, []byte(input))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Nil(t, data)
		require.Equal(t, 503, rc.StatusCode)
		require.Same(t, rc.Request, rc.Response.Request)
		require.Equal(t, "15", rc.Response.Header.Get("Retry-After"))
	}
}

func TestDoDirectFastFallback(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		err         error
	}{
		{"another scheme", `{"url":"ftp://example.test/"}`, nil},
		{"unsupported method", `{"url":"http://example.test/","method":"PUT"}`, nil},
		{"failed round trip", `{"url":"ftp://example.test/"}`, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, rc := InjectResponseContext(t.Context())
			*rc = ResponseContext{StatusCode: 418, Request: &http.Request{}, Response: &http.Response{StatusCode: 418}}
			client := &http.Client{Transport: directStub{roundTripFunc: func(req *http.Request) (*http.Response, error) {
				require.Same(t, rc, GetResponseContext(req.Context()))
				require.Zero(t, rc.StatusCode)
				require.Nil(t, rc.Response)
				require.Same(t, req, rc.Request)
				if tc.err != nil {
					return nil, tc.err
				}
				return &http.Response{StatusCode: 204, Body: http.NoBody, Request: req}, nil
			}}}
			data, err := Do(client, ctx, nil, []byte(tc.input))
			require.ErrorIs(t, err, tc.err)
			if tc.err != nil {
				require.Nil(t, data)
				require.Zero(t, rc.StatusCode)
				require.Nil(t, rc.Response)
				require.Equal(t, "ftp://example.test/", rc.Request.URL.String())
				return
			}
			require.Equal(t, []byte{}, data)
			require.Equal(t, 204, rc.StatusCode)
			require.Same(t, rc.Request, rc.Response.Request)
		})
	}
}

func TestRequestInputBytes(t *testing.T) {
	input := []byte(`{"url":"http://example.test/","method":"POST"}`)
	u, method, _, _, _, _, err := requestInputParams(input)
	require.NoError(t, err)
	require.Same(t, &input[8], &u[0])
	require.Same(t, &input[len(input)-6], &method[0])
	for _, invalid := range []string{`{"url":"http://example.test/\q"}`, `{"method":"G\qT"}`} {
		ctx, rc := InjectResponseContext(t.Context())
		SetResponseStatus(ctx, &http.Request{}, &http.Response{StatusCode: 410})
		_, err = Do(&http.Client{}, ctx, nil, []byte(invalid))
		require.ErrorIs(t, err, jsonparser.MalformedValueError)
		require.Equal(t, &ResponseContext{}, rc)
	}
}

func TestDoMultipartFormClearsResponseBeforeSend(t *testing.T) {
	ctx, rc := InjectResponseContext(t.Context())
	SetResponseStatus(ctx, &http.Request{}, &http.Response{StatusCode: 410})
	_, err := DoMultipartForm(&http.Client{}, ctx, nil, nil, nil)
	require.EqualError(t, err, "no files provided")
	require.Equal(t, &ResponseContext{}, rc)

	SetResponseStatus(ctx, &http.Request{}, &http.Response{StatusCode: 410})
	files := []*FileUpload{NewFileUpload("unused", "sample.txt", "variables.file")}
	_, err = DoMultipartForm(&http.Client{}, ctx, nil, []byte(`{"method":"G\qT"}`), files)
	require.ErrorIs(t, err, jsonparser.MalformedValueError)
	require.Equal(t, &ResponseContext{}, rc)
}

func TestDoMultipartFormBypassesDirect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.txt")
	require.NoError(t, os.WriteFile(path, []byte("example"), 0600))
	client := &http.Client{Transport: directStub{roundTripFunc: func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "http://example.test/a", req.URL.String())
		require.Equal(t, "POST", req.Method)
		defer req.Body.Close()
		require.NoError(t, req.ParseMultipartForm(1024))
		defer func() { require.NoError(t, req.MultipartForm.RemoveAll()) }()
		require.Equal(t, "sample.txt", req.MultipartForm.File["0"][0].Filename)
		require.Equal(t, []string{`{"0":["variables.file"]}`}, req.MultipartForm.Value["map"])
		return &http.Response{StatusCode: 201, Body: http.NoBody, Request: req}, nil
	}}}
	ctx, rc := InjectResponseContext(t.Context())
	files := []*FileUpload{NewFileUpload(path, "sample.txt", "variables.file")}
	headers := make(http.Header)
	data, err := DoMultipartForm(client, ctx, headers, []byte(`{"url":"http://example.test/\u0061","method":"\u0050OST","body":{}}`), files)
	require.NoError(t, err)
	require.Equal(t, rc.Request.Header, headers)
	require.Equal(t, []byte{}, data)
	require.Equal(t, 201, rc.StatusCode)
}

func TestDirectRedirectHandoff(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		ctx, rc := InjectResponseContext(t.Context())
		req, ok := buildDirectHTTPRequest(ctx, http.Header{"Authorization": {"private"}}, []byte("http://from.test/"), []byte("POST"), nil, []byte("request"))
		require.True(t, ok)
		body := &trackedBody{Reader: strings.NewReader("ignore")}
		first := &http.Response{StatusCode: status, Request: req, Header: make(http.Header), Body: body}
		require.False(t, shouldRedirect(first))
		first.Header.Set("Location", "https://to.test/path")
		require.True(t, shouldRedirect(first))
		base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			require.Equal(t, "https://to.test/path", r.URL.String())
			require.Empty(t, r.Header.Values("Authorization"))
			require.Same(t, first, r.Response)
			if status == 307 || status == 308 {
				require.Equal(t, "POST", r.Method)
				got, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.NoError(t, r.Body.Close())
				require.Equal(t, "request", string(got))
			} else {
				require.Equal(t, "GET", r.Method)
				require.Nil(t, r.Body)
			}
			return &http.Response{Request: r, StatusCode: 202, Body: io.NopCloser(strings.NewReader("final"))}, nil
		})
		got, err := followRedirect(ctx, base, first, []byte("request"))
		require.NoError(t, err)
		require.Equal(t, []byte("final"), got)
		require.Equal(t, 1, body.closes)
		require.Equal(t, 202, rc.StatusCode)
		require.Equal(t, "https://to.test/path", rc.Response.Request.URL.String())
		require.False(t, shouldRedirect(rc.Response))
	}
}

func TestAppendDirectHeader(t *testing.T) {
	for _, tc := range []struct {
		name, method, body, content, defaultAgent, customAgent string
		values                                                 []string
	}{
		{"default", "GET", "", "", "User-Agent: Go-http-client/1.1\r\n", "", nil},
		{"suppressed", "HEAD", "", "", "", "", []string{""}},
		{"first value only", "POST", "", "Content-Length: 0\r\n", "", "User-Agent: test\r\n", []string{"test", "ignored"}},
		{"POST with JSON", "POST", `{"query":"{value}"}`, "Content-Length: 19\r\n", "User-Agent: Go-http-client/1.1\r\n", "", nil},
		{"GET with body", "GET", "payload", "Content-Length: 7\r\n", "User-Agent: Go-http-client/1.1\r\n", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := http.Header{"Z-Last": {" one ", "two"}, "A-First": {"value"}}
			if tc.values != nil {
				base["User-Agent"] = tc.values
			}
			req, ok := buildDirectHTTPRequest(t.Context(), base, []byte("http://example.test/a?b=1"), []byte(tc.method), nil, []byte(tc.body))
			require.True(t, ok)
			want := tc.method + " /a?b=1 HTTP/1.1\r\nHost: example.test\r\n" + tc.content + tc.defaultAgent +
				"A-First: value\r\nAccept: application/json\r\nAccept-Encoding: gzip\r\nAccept-Encoding: deflate\r\n" +
				"Content-Type: application/json\r\n" + tc.customAgent + "Z-Last: one\r\nZ-Last: two\r\n\r\n"
			for _, capacity := range []int{32, 4096} {
				got := appendDirectHeader(make([]byte, 0, capacity), req)
				require.Equal(t, want, string(got))
			}
		})
	}
}
