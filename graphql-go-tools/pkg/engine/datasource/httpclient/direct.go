package httpclient

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

// directHTTP1Doer is the internal dispatch contract for Do. Returning handled=false
// requests the ordinary http.Client path and must never follow a send.
// Treat the inputs as read-only. A handler must apply the default redirect
// policy and call SetResponseStatus with the request and final response,
// including headers, before reading its body. A custom CheckRedirect, cookie
// jar or client trace keeps the request on the ordinary path.
type directHTTP1Doer interface {
	doDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte,
		timeout time.Duration) (data []byte, handled bool, err error)
}

// Reject common fallbacks before cloning headers or parsing a request.
func directTarget(url, method []byte) bool {
	if !bytes.HasPrefix(url, []byte("http://")) {
		return false
	}
	switch string(method) {
	case "", http.MethodGet, http.MethodHead, http.MethodPost:
		return true
	default:
		return false
	}
}

// buildDirectHTTPRequest returns a validated plain HTTP/1 request. If ok is
// false, decline the request so the client can apply its usual policies.
func buildDirectHTTPRequest(ctx context.Context, baseHeaders http.Header, url, method, headers, body []byte) (req *http.Request, ok bool) {
	if !directTarget(url, method) {
		return nil, false
	}
	req, err := buildRequest(ctx, baseHeaders.Clone(), string(url), string(method), headers, nil, http.NoBody, ContentTypeJSON, len(body))
	if err != nil || !directRequest(req) {
		return nil, false
	}
	return req, true
}

func directRequest(req *http.Request) bool {
	if req.URL.Hostname() == "" || req.URL.User != nil || !httpguts.ValidHostHeader(req.Host) {
		return false
	}
	// Scoped IPv6 hosts and unescaped query whitespace need net/http handling.
	if strings.Contains(req.Host, "%") || strings.ContainsAny(req.URL.RawQuery, " \t") {
		return false
	}
	for name, values := range req.Header {
		if !httpguts.ValidHeaderFieldName(name) {
			return false
		}
		switch http.CanonicalHeaderKey(name) {
		case "Connection", "Expect", "Upgrade", "Trailer", "Transfer-Encoding", "Content-Length", "Host":
			return false
		}
		for _, v := range values {
			if !httpguts.ValidHeaderFieldValue(v) {
				return false
			}
		}
	}
	return true
}

// A direct request always has a replayable body for 307 and 308.
func shouldRedirect(resp *http.Response) bool {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return resp.Header.Get("Location") != ""
	}
	return false
}

// Give the client the already received redirect as its first response.
// It handles method changes, sensitive headers and the redirect limit
// without sending the original request twice.
type redirectTransport struct {
	first *http.Response
	base  http.RoundTripper
}

func (t *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.first == nil {
		return t.base.RoundTrip(req)
	}
	first := t.first
	t.first = nil
	return first, nil
}

// followRedirect takes over after the direct connection has been closed.
func followRedirect(ctx context.Context, base http.RoundTripper, resp *http.Response, body []byte) ([]byte, error) {
	_ = resp.Body.Close()
	resp.Body = http.NoBody
	client := &http.Client{Transport: &redirectTransport{first: resp, base: base}}
	req := resp.Request.WithContext(ctx)
	// Only redirects that preserve a nonempty body need a reader.
	if len(body) > 0 && (resp.StatusCode == http.StatusTemporaryRedirect || resp.StatusCode == http.StatusPermanentRedirect) {
		// The redirected request can outlive the caller's input buffer.
		body = bytes.Clone(body)
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
	}
	return doRequest(client, ctx, req, false)
}
