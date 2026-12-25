package httpclient

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

// DirectHTTP1Doer lets a transport wrapper participate in Do's direct
// dispatch. Return handled=false only before sending a request. Only
// handled=false with a nil error requests the ordinary http.Client path.
// Any error ends dispatch. Do skips DoDirect when a base header value slice
// has spare capacity.
//
// Do gives wrappers a private copy of non-nil baseHeaders. They may modify
// it or pass it to Do, but should start each retry with the original values.
// Do applies fetch headers and defaults to the caller's map independently, unless the map is borrowed.
// The byte slices are borrowed and read-only until DoDirect returns.
//
// Each attempt must honor the client timeout, follow the default redirect
// policy and publish the request and response via SetResponseStatus before
// reading the body so status, ContentLength and Retry-After survive read errors.
//
// Wrappers should reuse GetResponseContext(ctx) when present. InjectResponseContext
// shadows the caller's response context. A wrapper that injects its own must
// publish the final attempt with SetResponseStatus(ctx, rc.Request, rc.Response)
// on the incoming context. Clear it with SetResponseStatus(ctx, nil, nil) when
// returning handled=false.
type DirectHTTP1Doer interface {
	DoDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte,
		timeout time.Duration) (data []byte, handled bool, err error)
}

func dispatchDirect(doer DirectHTTP1Doer, ctx context.Context, baseHeaders http.Header, borrowed bool, url, method, headers, body []byte, timeout time.Duration) ([]byte, bool, error) {
	if !borrowed {
		// Appending to one header can overwrite another backed by the same
		// array. Only the plain builder preserves that overlap.
		for _, values := range baseHeaders {
			if len(values) < cap(values) {
				return nil, false, nil
			}
		}
	}
	switch tr := doer.(type) {
	case *DirectHTTP1Transport:
		return tr.doDirect(ctx, baseHeaders, url, method, headers, body, timeout, nil, nil, !borrowed)
	case *directWithFallback:
		return tr.doDirect(ctx, baseHeaders, url, method, headers, body, timeout, tr.fallback, tr.observer, !borrowed)
	}

	data, handled, err := doer.DoDirect(ctx, baseHeaders.Clone(), url, method, headers, body, timeout)
	if (handled || err != nil) && baseHeaders != nil && !borrowed {
		// Plain dispatch builds the request even when RoundTrip fails.
		// Replay only the builder's writes and keep the wrapper's result.
		_, _ = buildRequest(ctx, baseHeaders, string(url), string(method), headers, nil, http.NoBody, ContentTypeJSON, len(body))
	}
	return data, handled, err
}

// WithFallback returns a transport that sends direct requests with t, and
// requests that t declines and further hops of a redirect with rt. A wrapper of another package that implements DirectHTTP1Doer
// costs copies of the headers for each request.
func (t *DirectHTTP1Transport) WithFallback(rt http.RoundTripper) http.RoundTripper {
	return &directWithFallback{DirectHTTP1Transport: t, fallback: rt}
}

// WithObservedFallback is WithFallback for an rt that observes requests. The observer
// sees the requests that do not pass rt.
func (t *DirectHTTP1Transport) WithObservedFallback(rt http.RoundTripper, observer DirectObserver) http.RoundTripper {
	return &directWithFallback{DirectHTTP1Transport: t, fallback: rt, observer: observer}
}

// DirectObserver measures direct requests without a chain of round trippers and their copies of
// the request. The returned functions run at most once, before the caller gets the result.
type DirectObserver interface {
	// StartFetch runs once for all attempts. The response is nil if the last attempt has none.
	// Without sent, the fallback sends and observes the request instead.
	StartFetch(req *http.Request) func(resp *http.Response, sent bool)
	// StartAttempt returns the request to send. It must not change req, which the caller sees,
	// but can return a copy with more headers. An error with a response is an error of its body.
	// The function does not run if the fallback sends the request instead.
	StartAttempt(req *http.Request) (*http.Request, func(resp *http.Response, err error))
}

type directWithFallback struct {
	*DirectHTTP1Transport

	fallback http.RoundTripper
	observer DirectObserver
}

func (t *directWithFallback) DoDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte, timeout time.Duration) ([]byte, bool, error) {
	return t.doDirect(ctx, baseHeaders, rawURL, method, extraHeaders, body, timeout, t.fallback, t.observer, false)
}

func (t *directWithFallback) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.fallback.RoundTrip(req)
}

func (t *directWithFallback) CloseIdleConnections() {
	t.DirectHTTP1Transport.CloseIdleConnections()
	if fallback, ok := t.fallback.(interface{ CloseIdleConnections() }); ok {
		fallback.CloseIdleConnections()
	}
}

// DirectAttemptTracer starts after validation and host admission. It may add
// propagation headers to req.Header during StartDirectAttempt. Leave other
// fields unchanged. The request describes the body by ContentLength only.
// Return a context derived from req.Context() (nil keeps it) and an optional
// finish hook. Return (req.Context(), nil, true) for an unsampled request.
// Returning ok=false declines the direct path before sending anything.
type DirectAttemptTracer interface {
	StartDirectAttempt(req *http.Request) (ctx context.Context, hook DirectAttemptFinishHook, ok bool)
}

// DirectAttemptFinishHook runs once before DoDirect returns to its caller.
// The length is the response Content-Length, or -1 if unknown.
type DirectAttemptFinishHook interface {
	OnDirectFinish(statusCode int, contentLength int64, err error)
}

// Reject common fallbacks before cloning headers or parsing a request.
func directTarget(url, method []byte) bool {
	if !bytes.HasPrefix(url, []byte("http://")) && !bytes.HasPrefix(url, []byte("https://")) {
		return false
	}
	switch string(method) {
	case "", http.MethodGet, http.MethodHead, http.MethodPost:
		return true
	default:
		return false
	}
}

// prepareDirectHTTPRequest validates a request. Only Do owns
// the caller's headers. A standalone DoDirect must take a private copy.
func prepareDirectHTTPRequest(ctx context.Context, baseHeaders http.Header, url, method, headers, body []byte, publish bool) (*http.Request, bool) {
	if !directTarget(url, method) {
		return nil, false
	}
	var initial http.Header
	if !publish {
		initial = baseHeaders.Clone()
	}
	req, err := buildRequest(ctx, initial, string(url), string(method), headers, nil, http.NoBody, ContentTypeJSON, len(body))
	if err != nil {
		return nil, false
	}
	if publish {
		// The builder appends values except for Accept-Encoding, which it
		// replaces. dispatchDirect ruled out spare capacity, so appends
		// cannot write into the caller's slices before acceptance.
		for name, values := range baseHeaders {
			if name != AcceptEncodingHeader {
				req.Header[name] = append(values, req.Header[name]...)
			}
		}
	}
	if !directRequest(req) {
		return nil, false
	}
	return req, true
}

func directRequest(req *http.Request) bool {
	host := cmp.Or(req.Host, req.URL.Host) // http.Client leaves Host empty after a redirect.
	if req.URL.Hostname() == "" || req.URL.User != nil || !httpguts.ValidHostHeader(host) {
		return false
	}
	// Scoped IPv6 hosts, unescaped whitespace and control characters need net/http handling.
	if strings.Contains(host, "%") || strings.ContainsFunc(req.URL.RequestURI(), func(r rune) bool { return r <= ' ' || r == 0x7f }) {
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
