package httpclient

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"sync"
)

// RoundTripper returns a transport for the end of a chain of middleware. It sends
// the fetches of the engine with t and all other requests with next. A fetch has a
// ResponseContext. Its response is read completely before RoundTrip returns, so a
// stream, for example of a subscription, must not have one.
//
// Retry and AttemptTracer are not used, because the middleware does that.
func (t *DirectHTTP1Transport) RoundTripper(next http.RoundTripper) http.RoundTripper {
	return &directRoundTripper{t: t, next: next}
}

// directRoundTripper does not embed t, because DoDirect would skip the middleware.
type directRoundTripper struct {
	t    *DirectHTTP1Transport
	next http.RoundTripper
}

func (d *directRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if !d.accepts(req) {
		return d.next.RoundTrip(req)
	}
	if cause := context.Cause(req.Context()); cause != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, cause
	}
	body, err := takeRequestBody(req)
	if err != nil {
		return nil, err
	}
	resp, err := d.roundTrip(req, body)
	if errors.Is(err, errDeclined) {
		// The body was read above, so the next transport gets a copy of the request.
		req = req.WithContext(req.Context())
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		if len(body) > 0 {
			req.Body, _ = req.GetBody()
		}
		return d.next.RoundTrip(req)
	}
	return resp, err
}

func (d *directRoundTripper) accepts(req *http.Request) bool {
	ctx := req.Context()
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
	default:
		return false
	}
	// Without a value, net/http adds one and decompresses the response.
	if req.URL == nil || req.Header.Get(AcceptEncodingHeader) == "" {
		return false
	}
	hasBody := req.Body != nil && req.Body != http.NoBody
	if req.ContentLength < 0 || req.ContentLength > maxDirectBody || hasBody != (req.ContentLength > 0) {
		return false
	}
	// http.Client sets Cancel for its timeout, which the context has as well.
	return GetResponseContext(ctx) != nil && httptrace.ContextClientTrace(ctx) == nil && d.t.supported() &&
		(req.URL.Scheme == "http" || req.URL.Scheme == "https") && !req.Close && len(req.TransferEncoding) == 0 && len(req.Trailer) == 0 && directRequest(req)
}

// takeRequestBody reads the body itself and not GetBody, because a middleware can replace only the body.
func takeRequestBody(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	body := make([]byte, req.ContentLength+1)
	n, err := io.ReadFull(req.Body, body)
	closeErr := req.Body.Close()
	switch {
	case err == nil:
		return nil, fmt.Errorf("http: ContentLength=%d with Body length %d", req.ContentLength, n)
	case !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF):
		return nil, err
	case int64(n) != req.ContentLength:
		return nil, fmt.Errorf("http: ContentLength=%d with Body length %d", req.ContentLength, n)
	}
	return body[:n], closeErr
}

var errDeclined = errors.New("httpclient: the direct transport did not send the request")

func (d *directRoundTripper) roundTrip(req *http.Request, body []byte) (*http.Response, error) {
	// The middleware and the caller see the response only after RoundTrip returns.
	ctx, rc := InjectResponseContext(req.Context())
	rc.PoolBody = true
	a := directAttempt{ctx: ctx, req: req, raw: true}
	a.deadline, _ = ctx.Deadline()
	data, _, handled, err := d.t.do(&a, body)
	if !handled && !d.t.localhostRefused(req, err) {
		return nil, errDeclined
	}
	if err != nil {
		// The deadline is the one of the context, which can have its own cause.
		err = cmp.Or(context.Cause(ctx), a.cause(err))
	}
	if a.received == nil {
		return nil, err
	}
	resp := a.received
	switch {
	case err != nil:
		// Like net/http, return the response and then the error of its body.
		resp.Body = io.NopCloser(errReader{err})
	case len(data) == 0:
		resp.Body = http.NoBody
	default:
		resp.Body = &directBody{data: data, pooled: rc.Body}
	}
	return resp, nil
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

var errBodyClosed = errors.New("http: read on closed response body")

// directBody is a response body that is in memory already. Middleware can read and close it at the same time.
type directBody struct {
	mu     sync.Mutex
	data   []byte
	pooled *Body
	closed bool
}

func (b *directBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, errBodyClosed
	}
	if len(b.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *directBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed && b.pooled != nil {
		b.pooled.Release()
	}
	b.data, b.pooled, b.closed = nil, nil, true
	return nil
}

// cause returns the error of the context or the timeout that ended the attempt, or err.
func (a *directAttempt) cause(err error) error {
	// The caller can cancel after the timeout already ended the request.
	timedOut := a.expired() && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded))
	if cause := context.Cause(a.ctx); cause != nil && !timedOut {
		return cause
	} else if a.expired() {
		return context.DeadlineExceeded
	}
	return err
}
