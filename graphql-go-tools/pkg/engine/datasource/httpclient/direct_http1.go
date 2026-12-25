package httpclient

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DirectHTTP1Config overrides the base transport's per-host limits, idle
// timeout and response header limits. MaxIdleConnsPerHost is capped at 128.
type DirectHTTP1Config struct {
	IdleConnTimeout, ResponseHeaderTimeout time.Duration
	MaxConnsPerHost, MaxIdleConnsPerHost   int
	MaxResponseHeaderBytes                 int64

	// AttemptTracer gets a cloned request and a separate response context
	// for every admitted attempt, including unsampled requests. A finish
	// hook requires a second header copy so it can safely reuse its headers.
	AttemptTracer DirectAttemptTracer
}

// DirectHTTP1Transport pools plain HTTP/1 sockets and delegates redirects and other requests to its base.
type DirectHTTP1Transport struct {
	base     *http.Transport
	ownBase  bool
	fallback atomic.Pointer[http.Client]
	cfg      DirectHTTP1Config
	mu       sync.Mutex
	hosts    map[string]*hostPool
}

type hostPool struct {
	addr  string
	users int // includes callers waiting for a slot
	slots chan struct{}
	idle  []*directConn
}

type directConn struct {
	net.Conn

	remaining int64
	reader    *bufio.Reader
	writer    *bufio.Writer
	ready     chan bool
}

var directDialer = net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

// NewDirectHTTP1Transport uses cfg for a proxy-free fallback when supplied is nil.
// A clone of http.DefaultTransport always falls back due to its proxy and dial hooks.
func NewDirectHTTP1Transport(supplied *http.Transport, cfg DirectHTTP1Config) *DirectHTTP1Transport {
	base := cmp.Or(supplied, &http.Transport{})
	cfg.IdleConnTimeout = cmp.Or(cfg.IdleConnTimeout, base.IdleConnTimeout, 90*time.Second)
	cfg.ResponseHeaderTimeout = cmp.Or(cfg.ResponseHeaderTimeout, base.ResponseHeaderTimeout)
	cfg.MaxConnsPerHost = cmp.Or(cfg.MaxConnsPerHost, base.MaxConnsPerHost)
	cfg.MaxIdleConnsPerHost = min(128, cmp.Or(cfg.MaxIdleConnsPerHost, base.MaxIdleConnsPerHost, http.DefaultMaxIdleConnsPerHost))
	cfg.MaxResponseHeaderBytes = cmp.Or(max(0, cfg.MaxResponseHeaderBytes), max(0, base.MaxResponseHeaderBytes), 10<<20)
	if supplied == nil {
		base.IdleConnTimeout, base.ResponseHeaderTimeout = cfg.IdleConnTimeout, cfg.ResponseHeaderTimeout
		base.MaxConnsPerHost, base.MaxIdleConnsPerHost = cfg.MaxConnsPerHost, cfg.MaxIdleConnsPerHost
		base.MaxResponseHeaderBytes = cfg.MaxResponseHeaderBytes
		base.TLSHandshakeTimeout, base.ExpectContinueTimeout = 10*time.Second, time.Second
		base.DialContext, base.ForceAttemptHTTP2 = directDialer.DialContext, true
	}
	return &DirectHTTP1Transport{base: base, ownBase: supplied == nil, cfg: cfg, hosts: make(map[string]*hostPool)}
}

func (t *DirectHTTP1Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *DirectHTTP1Transport) CloseIdleConnections() {
	t.mu.Lock()
	for _, p := range t.hosts {
		for _, c := range p.idle {
			_ = c.Close()
		}
		p.idle = nil
		t.prune(p)
	}
	t.mu.Unlock()
	t.base.CloseIdleConnections()
}

func (t *DirectHTTP1Transport) acquire(addr string) (*hostPool, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.hosts[addr]
	if p == nil {
		p = &hostPool{addr: addr}
		if t.cfg.MaxConnsPerHost > 0 {
			p.slots = make(chan struct{}, t.cfg.MaxConnsPerHost)
		}
		t.hosts[addr] = p
	}
	p.users++
	return p, func() {
		t.mu.Lock()
		p.users--
		t.prune(p)
		t.mu.Unlock()
	}
}

func (t *DirectHTTP1Transport) prune(p *hostPool) {
	if p.users == 0 && len(p.idle) == 0 {
		delete(t.hosts, p.addr)
	}
}

// take returns an idle connection whose reads and writes end at the deadline, or nil.
func (t *DirectHTTP1Transport) take(p *hostPool, deadline time.Time) *directConn {
	t.mu.Lock()
	i := len(p.idle) - 1
	if i < 0 {
		t.mu.Unlock()
		return nil
	}
	c := p.idle[i]
	p.idle = slices.Delete(p.idle, i, i+1)
	t.mu.Unlock()
	// Interrupt the watcher and wait for it to leave the buffered reader.
	if c.SetReadDeadline(time.Now()) == nil && <-c.ready && c.SetDeadline(deadline) == nil {
		return c
	}
	_ = c.Close()
	return nil
}

func (t *DirectHTTP1Transport) put(p *hostPool, c *directConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p.idle) >= t.cfg.MaxIdleConnsPerHost || c.SetDeadline(time.Now().Add(t.cfg.IdleConnTimeout)) != nil {
		_ = c.Close()
		return
	}
	p.idle = append(p.idle, c)
	go t.watch(p, c)
}

func (t *DirectHTTP1Transport) watch(p *hostPool, c *directConn) {
	_, err := c.reader.Peek(1) // Detect peer closure before reuse.
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := slices.Index(p.idle, c); i >= 0 {
		p.idle = slices.Delete(p.idle, i, i+1)
		t.prune(p)
		_ = c.Close()
	} else {
		c.ready <- errors.Is(err, os.ErrDeadlineExceeded)
	}
}

// DoDirect applies one timeout to admission, dialing and the whole response.
func (t *DirectHTTP1Transport) DoDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte, timeout time.Duration) ([]byte, bool, error) {
	return t.doDirect(ctx, baseHeaders, rawURL, method, extraHeaders, body, timeout, false)
}

func (t *DirectHTTP1Transport) doDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte, timeout time.Duration, publish bool) ([]byte, bool, error) {
	if t == nil || t.base.Proxy != nil || (!t.ownBase && t.base.DialContext != nil) || t.base.DisableKeepAlives ||
		httptrace.ContextClientTrace(ctx) != nil ||
		t.base.Dial != nil || //nolint:staticcheck // Legacy dial hooks must also run on the fallback path.
		(t.base.Protocols != nil && (!t.base.Protocols.HTTP1() || t.base.Protocols.UnencryptedHTTP2())) {
		return nil, false, nil
	}
	req, ok := prepareDirectHTTPRequest(ctx, baseHeaders, rawURL, method, extraHeaders, body, publish)
	if !ok {
		return nil, false, nil
	}
	SetResponseStatus(ctx, req, nil)
	attempt := directAttempt{ctx: ctx, req: req}
	if timeout > 0 {
		attempt.deadline = time.Now().Add(timeout)
	}
	if t.cfg.AttemptTracer != nil {
		// The tracer and its hook can read the deadline.
		var cancel context.CancelFunc
		attempt.ctx, cancel = attempt.withDeadline()
		defer cancel()
	}
	data, redirect, handled, err := t.do(&attempt, body)
	if !handled {
		SetResponseStatus(ctx, nil, nil)
		return nil, false, nil
	}
	if redirect != nil {
		// The client handles subsequent hops. Leave its URL and body errors intact.
		hopCtx, cancel := attempt.withDeadline()
		defer cancel()
		data, err = followRedirect(hopCtx, t.base, redirect, body)
	} else if err != nil {
		// The caller can cancel after the timeout already ended the request.
		timedOut := attempt.expired() && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded))
		if cause := context.Cause(attempt.ctx); cause != nil && !timedOut {
			err = cause
		} else if attempt.expired() {
			err = context.DeadlineExceeded
		}
		err = &url.Error{Op: req.Method[:1] + strings.ToLower(req.Method[1:]), URL: req.URL.String(), Err: err}
	}
	if attempt.response != nil {
		attempt.finish(ctx, err)
	}
	if publish && baseHeaders != nil {
		maps.Copy(baseHeaders, req.Header)
	}
	return data, true, err
}

type directAttempt struct {
	ctx context.Context
	// deadline is zero without a timeout. The connection enforces it, because a
	// context with a timer for each request costs more.
	deadline time.Time
	req      *http.Request
	response *ResponseContext
	hook     DirectAttemptFinishHook
}

func (a *directAttempt) expired() bool {
	return !a.deadline.IsZero() && !time.Now().Before(a.deadline)
}

func (a *directAttempt) err() error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	if a.expired() {
		return context.DeadlineExceeded
	}
	return nil
}

func (a *directAttempt) withDeadline() (context.Context, context.CancelFunc) {
	if a.deadline.IsZero() {
		return a.ctx, func() {}
	}
	return context.WithDeadline(a.ctx, a.deadline)
}

func (a *directAttempt) start(tracer DirectAttemptTracer) bool {
	// A trace can keep the request after a retry replaces the caller's response.
	ctx, rc := InjectResponseContext(a.ctx)
	traceReq := a.req.Clone(ctx)
	ctx, hook, ok := tracer.StartDirectAttempt(traceReq)
	if !ok {
		return false
	}
	if ctx == nil {
		ctx = traceReq.Context()
	}
	if GetResponseContext(ctx) != rc {
		ctx = context.WithValue(ctx, responseContextKey{}, rc)
	}
	a.ctx, a.hook, a.response = ctx, hook, rc
	if hook != nil {
		// The hook may recycle its headers at completion.
		a.req = a.req.WithContext(ctx)
		a.req.Header = traceReq.Header.Clone()
	} else if ctx != traceReq.Context() {
		a.req = traceReq.WithContext(ctx)
	} else {
		a.req = traceReq
	}
	SetResponseStatus(ctx, a.req, nil)
	return true
}

func (a *directAttempt) finish(parent context.Context, err error) {
	rc := a.response
	SetResponseStatus(parent, rc.Request, rc.Response)
	if a.hook != nil {
		length := int64(-1)
		if rc.Response != nil {
			length = rc.Response.ContentLength
		}
		a.hook.OnDirectFinish(rc.StatusCode, length, err)
	}
}

// do releases the host slot before following a redirect or finishing the attempt.
func (t *DirectHTTP1Transport) do(a *directAttempt, body []byte) (data []byte, redirect *http.Response, handled bool, err error) {
	ctx, req := a.ctx, a.req
	if err := a.err(); err != nil {
		return nil, nil, true, err
	}
	addr := net.JoinHostPort(req.URL.Hostname(), cmp.Or(req.URL.Port(), "80"))
	p, release := t.acquire(addr)
	defer release()
	if p.slots != nil {
		select {
		case p.slots <- struct{}{}:
		default:
			waitCtx, cancel := a.withDeadline()
			defer cancel()
			select {
			case p.slots <- struct{}{}:
			case <-waitCtx.Done():
				return nil, nil, true, waitCtx.Err()
			}
		}
		defer func() { <-p.slots }()
	}
	if tracer := t.cfg.AttemptTracer; tracer != nil {
		if err := a.err(); err != nil {
			return nil, nil, true, err
		}
		if !a.start(tracer) {
			err := a.err()
			return nil, nil, err != nil, err
		}
		ctx, req = a.ctx, a.req
		if !directRequest(req) {
			return nil, nil, true, errors.New("httpclient: invalid direct attempt headers")
		}
	}
	if err := a.err(); err != nil {
		return nil, nil, true, err
	}
	c := t.take(p, a.deadline)
	reused := c != nil
	if !reused {
		if c, err = a.dial(addr); err != nil {
			return nil, nil, true, err
		}
	}
	// Taking an idle socket waits for its reader to stop. Cancellation may
	// have won during that handoff, before the close callback is installed.
	if err := a.err(); err != nil {
		_ = c.Close()
		return nil, nil, true, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	resp, err := c.roundTrip(req, body, &t.cfg, a.deadline)
	if err != nil && reused && c.remaining == t.cfg.MaxResponseHeaderBytes && replayable(req) &&
		!errors.Is(err, os.ErrDeadlineExceeded) && stop() {
		// The server closed the idle connection while the request was on its way.
		// Like net/http, send a request that may run twice again.
		_ = c.Close()
		if c, err = a.dial(addr); err != nil {
			return nil, nil, true, err
		}
		stop = context.AfterFunc(ctx, func() { _ = c.Close() })
		resp, err = c.roundTrip(req, body, &t.cfg, a.deadline)
	}
	if err == nil && shouldRedirect(resp) {
		redirect = resp
	} else if err == nil {
		SetResponseStatus(ctx, req, resp)
		if t.cfg.ResponseHeaderTimeout > 0 {
			err = c.SetReadDeadline(a.deadline)
		}
		if err == nil {
			data, err = readResponseBody(ctx, resp)
		}
		if err != nil {
			_ = c.Close() // Avoid draining an incomplete frame after a decoder error.
		}
		data, err = finishBody(data, err, resp.Body.Close())
	}
	// A complete frame can already be buffered when cancellation closes
	// the socket. Discard it before publishing data or following a redirect.
	stop()
	if canceled := a.err(); canceled != nil {
		_ = c.Close()
		if redirect != nil {
			_ = redirect.Body.Close()
		}
		return nil, nil, true, canceled
	}
	if err == nil && redirect == nil && !resp.Close && c.reader.Buffered() == 0 {
		t.put(p, c)
	} else {
		_ = c.Close()
	}
	return data, redirect, true, err
}

func (a *directAttempt) dial(addr string) (*directConn, error) {
	ctx, cancel := a.withDeadline()
	defer cancel()
	conn, err := directDialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(a.deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	c := &directConn{Conn: conn, writer: bufio.NewWriter(conn), ready: make(chan bool, 1)}
	c.reader = bufio.NewReader(c)
	return c, nil
}

func replayable(req *http.Request) bool {
	return req.Method != http.MethodPost || req.Header["Idempotency-Key"] != nil || req.Header["X-Idempotency-Key"] != nil
}

var errHeaderLimit = errors.New("httpclient: response headers exceed MaxResponseHeaderBytes")

// Read enforces a shared header budget without latching EOF into the body.
func (c *directConn) Read(p []byte) (int, error) {
	if c.remaining <= 0 {
		return 0, errHeaderLimit
	}
	n, err := c.Conn.Read(p[:min(int64(len(p)), c.remaining)])
	c.remaining -= int64(n)
	return n, err
}

func (c *directConn) writeRequest(req *http.Request, body []byte) error {
	// Borrow the writer's array for one small write. For larger requests
	// let bufio fill the first write and send the remaining body directly.
	w := c.writer
	header := appendDirectHeader(w.AvailableBuffer(), req)
	if len(body) <= w.Available()-len(header) {
		_, err := c.Write(append(header, body...))
		return err
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	if _, err := w.Write(body); err != nil {
		return err
	}
	return w.Flush()
}

func (c *directConn) roundTrip(req *http.Request, body []byte, cfg *DirectHTTP1Config, deadline time.Time) (*http.Response, error) {
	c.remaining = cfg.MaxResponseHeaderBytes
	if err := c.writeRequest(req, body); err != nil {
		return nil, err
	}
	if cfg.ResponseHeaderTimeout > 0 {
		header := time.Now().Add(cfg.ResponseHeaderTimeout)
		if !deadline.IsZero() && deadline.Before(header) {
			header = deadline
		}
		if err := c.SetReadDeadline(header); err != nil {
			return nil, err
		}
	}
	for {
		resp, err := http.ReadResponse(c.reader, req)
		if err != nil {
			if c.remaining == 0 {
				err = errHeaderLimit
			}
			return nil, err
		}
		if resp.StatusCode == http.StatusSwitchingProtocols || resp.ProtoMajor != 1 || resp.StatusCode < 100 {
			_ = c.Close()
			_ = resp.Body.Close()
			return nil, errors.New("httpclient: unexpected response protocol")
		}
		if resp.StatusCode < 200 {
			_ = resp.Body.Close()
			continue
		}
		c.remaining = math.MaxInt64
		return resp, nil
	}
}
