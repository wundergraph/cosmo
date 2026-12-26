package httpclient

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"io"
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
	"syscall"
	"time"
)

// DirectHTTP1Config overrides the base transport's per-host limits, idle
// timeout and response header limits.
type DirectHTTP1Config struct {
	IdleConnTimeout, ResponseHeaderTimeout time.Duration
	MaxConnsPerHost, MaxIdleConnsPerHost   int
	MaxResponseHeaderBytes                 int64
	// Dialer opens the connections. Nil means a timeout and a keep-alive of 30 seconds.
	Dialer *net.Dialer
	// MaxIdleConns limits the idle connections to all hosts. Zero means the limit of the base transport.
	MaxIdleConns int

	// Retry starts to decide about the attempts of one request after its first
	// one failed. The returned function says how long to wait before the next
	// attempt, or false to keep the result. The body of the response must not be read.
	Retry func(req *http.Request) func(resp *http.Response, err error) (time.Duration, bool)

	// Proxy returns the proxy for a request, like in http.Transport. The fallback sends a request with a proxy,
	// and one for which Proxy returns an error. Nil means the function of the base transport.
	Proxy func(*http.Request) (*url.URL, error)

	// LocalhostFallback declines a request when a local host refuses the
	// connection, so that the fallback transport can try another host.
	LocalhostFallback bool

	// TLS is the client configuration for https. It negotiates HTTP/2 or HTTP/1.
	TLS *tls.Config
	// TLSHandshakeTimeout is 10 seconds if it is zero.
	TLSHandshakeTimeout time.Duration

	// AttemptTracer gets a cloned request and a separate response context
	// for every admitted attempt, including unsampled requests. A finish
	// hook requires a second header copy so it can safely reuse its headers.
	AttemptTracer DirectAttemptTracer
}

// DirectHTTP1Transport pools HTTP/1 and HTTP/2 connections and delegates redirects and other requests to its base.
type DirectHTTP1Transport struct {
	base     *http.Transport
	ownBase  bool
	fallback atomic.Pointer[http.Client]
	cfg      DirectHTTP1Config
	mu       sync.Mutex
	hosts    map[hostKey]*hostPool
	idle     int // of all hosts

	tls   *tls.Config
	http2 sync.Map // addresses that negotiated HTTP/2

	h2Hosts map[hostKey]*h2Pool
}

type hostKey struct {
	addr  string
	https bool
}

type hostPool struct {
	key   hostKey
	users int // includes callers waiting for a slot
	slots chan struct{}
	idle  []*directConn
}

type directConn struct {
	net.Conn

	idleSince  time.Time
	remaining  int64
	reader     *bufio.Reader
	writer     *bufio.Writer
	ready      chan bool
	idleProbe  func() bool
	watchTimer *time.Timer
}

// A direct request is written completely before the response is read. The socket
// buffers usually take a body of this size, also when the server answers early.
const maxDirectBody = 64 << 10

var directDialer = net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

// NewDirectHTTP1Transport uses cfg for the fallback when supplied is nil.
// A clone of http.DefaultTransport always falls back due to its dial hook.
func NewDirectHTTP1Transport(supplied *http.Transport, cfg DirectHTTP1Config) *DirectHTTP1Transport {
	base := cmp.Or(supplied, &http.Transport{})
	cfg.Dialer = cmp.Or(cfg.Dialer, &directDialer)
	cfg.TLSHandshakeTimeout = cmp.Or(cfg.TLSHandshakeTimeout, base.TLSHandshakeTimeout, 10*time.Second)
	cfg.IdleConnTimeout = cmp.Or(cfg.IdleConnTimeout, base.IdleConnTimeout, 90*time.Second)
	cfg.ResponseHeaderTimeout = cmp.Or(cfg.ResponseHeaderTimeout, base.ResponseHeaderTimeout)
	cfg.MaxIdleConns = cmp.Or(cfg.MaxIdleConns, base.MaxIdleConns)
	cfg.MaxConnsPerHost = cmp.Or(cfg.MaxConnsPerHost, base.MaxConnsPerHost)
	cfg.MaxIdleConnsPerHost = cmp.Or(cfg.MaxIdleConnsPerHost, base.MaxIdleConnsPerHost, http.DefaultMaxIdleConnsPerHost)
	cfg.MaxResponseHeaderBytes = cmp.Or(max(0, cfg.MaxResponseHeaderBytes), max(0, base.MaxResponseHeaderBytes), 10<<20)
	if cfg.Proxy == nil {
		cfg.Proxy = base.Proxy
	}
	config := &tls.Config{}
	if c := cmp.Or(cfg.TLS, base.TLSClientConfig); c != nil {
		config = c.Clone()
	}
	if len(config.NextProtos) == 0 {
		config.NextProtos = []string{"h2", "http/1.1"}
		// An empty map is the older way to turn HTTP/2 off.
		if (base.Protocols != nil && !base.Protocols.HTTP2()) || (base.TLSNextProto != nil && len(base.TLSNextProto) == 0) {
			config.NextProtos = []string{"http/1.1"}
		}
	}
	if supplied == nil {
		base.TLSClientConfig = cfg.TLS.Clone()
		base.IdleConnTimeout, base.ResponseHeaderTimeout = cfg.IdleConnTimeout, cfg.ResponseHeaderTimeout
		base.MaxConnsPerHost, base.MaxIdleConnsPerHost = cfg.MaxConnsPerHost, cfg.MaxIdleConnsPerHost
		base.MaxIdleConns = cfg.MaxIdleConns
		base.MaxResponseHeaderBytes = cfg.MaxResponseHeaderBytes
		base.TLSHandshakeTimeout, base.ExpectContinueTimeout = cfg.TLSHandshakeTimeout, time.Second
		base.DialContext, base.ForceAttemptHTTP2 = cfg.Dialer.DialContext, true
		base.Proxy = cfg.Proxy
	}
	return &DirectHTTP1Transport{base: base, ownBase: supplied == nil, cfg: cfg, tls: config, hosts: make(map[hostKey]*hostPool), h2Hosts: make(map[hostKey]*h2Pool)}
}

func (t *DirectHTTP1Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *DirectHTTP1Transport) CloseIdleConnections() {
	t.mu.Lock()
	for _, p := range t.hosts {
		for _, c := range p.idle {
			c.closeIdle()
		}
		t.idle -= len(p.idle)
		p.idle = nil
		t.prune(p)
	}
	var conns []*h2Conn
	for _, p := range t.h2Hosts {
		conns = append(conns, p.conns...)
	}
	t.mu.Unlock()
	for _, c := range conns {
		c.closeIfUnused()
	}
	t.base.CloseIdleConnections()
}

func (t *DirectHTTP1Transport) acquire(key hostKey) (*hostPool, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.hosts[key]
	if p == nil {
		p = &hostPool{key: key}
		if t.cfg.MaxConnsPerHost > 0 {
			p.slots = make(chan struct{}, t.cfg.MaxConnsPerHost)
		}
		t.hosts[key] = p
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
		delete(t.hosts, p.key)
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
	t.idle--
	t.mu.Unlock()
	// A recently returned TCP socket may still be waiting for its watcher.
	if c.watchTimer != nil && c.watchTimer.Stop() {
		if time.Since(c.idleSince) < t.cfg.IdleConnTimeout && c.idleProbe() && c.SetDeadline(deadline) == nil {
			return c
		}
		_ = c.Close()
		return nil
	}
	// Interrupt the watcher and wait for it to leave the buffered reader.
	// A timer can fire before its reader runs. Check a TCP socket once
	// more in case the interrupt arrived before the read could begin.
	if c.SetReadDeadline(time.Now()) == nil && <-c.ready && time.Since(c.idleSince) < t.cfg.IdleConnTimeout && (c.idleProbe == nil || c.idleProbe()) && c.SetDeadline(deadline) == nil {
		return c
	}
	_ = c.Close()
	return nil
}

func (t *DirectHTTP1Transport) put(p *hostPool, c *directConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c.idleSince = time.Now()
	if t.cfg.MaxIdleConns < 0 || len(p.idle) >= t.cfg.MaxIdleConnsPerHost || (c.idleProbe == nil && c.SetDeadline(c.idleSince.Add(t.cfg.IdleConnTimeout)) != nil) {
		_ = c.Close()
		return
	}
	if t.cfg.MaxIdleConns > 0 && t.idle >= t.cfg.MaxIdleConns {
		t.closeOldestIdle()
	}
	p.idle = append(p.idle, c)
	t.idle++
	if c.idleProbe == nil {
		go t.watch(p, c)
		return
	}
	// take checks the connection, so the watcher only has to close those that nobody uses.
	// Starting it for each request costs more than the check.
	const watchDelay = time.Second
	delay := min(t.cfg.IdleConnTimeout, watchDelay)
	if c.watchTimer == nil {
		c.watchTimer = time.AfterFunc(delay, func() {
			// A borrower may already have interrupted the watcher. Set an
			// idle deadline only while the connection is still in the pool.
			t.mu.Lock()
			if slices.Contains(p.idle, c) {
				if err := c.SetReadDeadline(c.idleSince.Add(t.cfg.IdleConnTimeout)); err != nil {
					_ = c.Close()
				}
			}
			t.mu.Unlock()
			t.watch(p, c)
		})
	} else {
		c.watchTimer.Reset(delay)
	}
}

// closeOldestIdle must be called with t.mu.
func (t *DirectHTTP1Transport) closeOldestIdle() {
	var oldest *hostPool
	for _, p := range t.hosts {
		if len(p.idle) > 0 && (oldest == nil || p.idle[0].idleSince.Before(oldest.idle[0].idleSince)) {
			oldest = p
		}
	}
	oldest.idle[0].closeIdle()
	oldest.idle = slices.Delete(oldest.idle, 0, 1)
	t.idle--
	t.prune(oldest)
}

func (c *directConn) closeIdle() {
	if c.watchTimer != nil {
		c.watchTimer.Stop()
	}
	_ = c.Close()
}

func (t *DirectHTTP1Transport) watch(p *hostPool, c *directConn) {
	_, err := c.reader.Peek(1) // Detect peer closure before reuse.
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := slices.Index(p.idle, c); i >= 0 {
		p.idle = slices.Delete(p.idle, i, i+1)
		t.idle--
		t.prune(p)
		_ = c.Close()
	} else {
		c.ready <- errors.Is(err, os.ErrDeadlineExceeded)
	}
}

// supported returns false if the base transport has settings that only net/http knows.
func (t *DirectHTTP1Transport) supported() bool {
	return (t.ownBase || t.base.DialContext == nil) && !t.base.DisableKeepAlives && t.base.DialTLSContext == nil &&
		t.base.DialTLS == nil && //nolint:staticcheck // As below.
		t.base.Dial == nil && //nolint:staticcheck // Legacy dial hooks must also run on the fallback path.
		(t.base.Protocols == nil || (t.base.Protocols.HTTP1() && !t.base.Protocols.UnencryptedHTTP2()))
}

// DoDirect applies one timeout to admission, dialing and the whole response.
func (t *DirectHTTP1Transport) DoDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte, timeout time.Duration) ([]byte, bool, error) {
	return t.doDirect(ctx, baseHeaders, rawURL, method, extraHeaders, body, timeout, nil, nil, false)
}

func (t *DirectHTTP1Transport) doDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte, timeout time.Duration, hops http.RoundTripper, observer DirectObserver, publish bool) ([]byte, bool, error) {
	if t == nil || len(body) > maxDirectBody || !t.supported() || httptrace.ContextClientTrace(ctx) != nil {
		return nil, false, nil
	}
	req, ok := prepareDirectHTTPRequest(ctx, baseHeaders, rawURL, method, extraHeaders, body, publish)
	if !ok {
		return nil, false, nil
	}
	SetResponseStatus(ctx, req, nil)
	attempt := directAttempt{ctx: ctx, req: req, observer: observer}
	if timeout > 0 {
		attempt.deadline = time.Now().Add(timeout)
	}
	if t.cfg.AttemptTracer != nil {
		// The tracer and its hook can read the deadline.
		var cancel context.CancelFunc
		attempt.ctx, cancel = attempt.withDeadline()
		defer cancel()
	}
	first := attempt
	var finishFetch func(*http.Response, bool)
	if observer != nil {
		finishFetch = observer.StartFetch(req) //nolint:bodyclose // It returns no response, but takes one.
	}
	data, redirect, handled, err := t.observe(&attempt, body, true)
	if t.cfg.Retry != nil && handled && attempt.failed(err) {
		retry := t.cfg.Retry(req) //nolint:bodyclose // do closes the body.
		for attempt.failed(err) {
			again, canceled := attempt.wait(retry, err)
			if !again && canceled == nil {
				break
			}
			if redirect != nil {
				_ = redirect.Body.Close()
			}
			if attempt.response != nil {
				attempt.finish(ctx, err)
			}
			SetResponseStatus(ctx, req, nil)
			attempt = first
			if canceled != nil {
				data, redirect, err = nil, nil, canceled
				break
			}
			data, redirect, handled, err = t.observe(&attempt, body, false)
			if !handled {
				// The fallback would start again with all its retries.
				handled, err = true, cmp.Or(err, errRetryDeclined)
			}
		}
	}
	if finishFetch != nil {
		finishFetch(attempt.received, handled) // The fallback observes further hops.
	}
	if !handled {
		if attempt.response != nil {
			attempt.finish(ctx, err)
		}
		SetResponseStatus(ctx, nil, nil)
		return nil, false, nil
	}
	if redirect != nil {
		// The client handles subsequent hops. Leave its URL and body errors intact.
		hopCtx, cancel := attempt.withDeadline()
		defer cancel()
		if hops == nil {
			hops = t.base
		}
		data, err = followRedirect(hopCtx, hops, redirect, body)
	} else if err != nil {
		err = &url.Error{Op: req.Method[:1] + strings.ToLower(req.Method[1:]), URL: req.URL.String(), Err: attempt.cause(err)}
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
	received *http.Response // nil until the response headers are complete
	response *ResponseContext
	hook     DirectAttemptFinishHook
	raw      bool // do returns the body of every response as it is
	observer DirectObserver
	encoded  *encodedBody // of the response, if there is an observer
}

// failed is false for an error in the body of a successful response, because
// a RoundTripper that retries has returned the response at that point.
func (a *directAttempt) failed(err error) bool {
	if a.received != nil {
		return a.received.StatusCode < 200 || a.received.StatusCode > 299
	}
	return err != nil
}

// wait returns false when there is no further attempt, with an error if the request ended before it.
func (a *directAttempt) wait(retry func(*http.Response, error) (time.Duration, bool), err error) (bool, error) {
	if a.received != nil {
		err = nil
	}
	delay, ok := retry(a.received, err)
	if !ok {
		return false, nil
	}
	if canceled := a.err(); canceled != nil {
		return false, canceled
	}
	ctx, cancel := a.withDeadline()
	defer cancel()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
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

// admit starts the trace of the attempt. It returns false if the attempt must not be sent.
func (a *directAttempt) admit(t *DirectHTTP1Transport) (bool, error) {
	if t.cfg.AttemptTracer == nil || a.raw || a.response != nil {
		return true, nil
	}
	if err := a.err(); err != nil {
		return false, err
	}
	if !a.start(t.cfg.AttemptTracer) {
		return false, a.err()
	}
	if !directRequest(a.req) {
		return false, errors.New("httpclient: invalid direct attempt headers")
	}
	err := a.err()
	return err == nil, err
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

// observe does not finish a first attempt that the fallback sends instead.
func (t *DirectHTTP1Transport) observe(a *directAttempt, body []byte, first bool) (data []byte, redirect *http.Response, handled bool, err error) {
	if a.observer == nil {
		return t.do(a, body)
	}
	req := a.req
	sent, finish := a.observer.StartAttempt(req)
	a.req = sent
	if directRequest(sent) {
		data, redirect, handled, err = t.do(a, body)
	} else {
		handled, err = true, errInvalidHeader // The observer can add headers.
	}
	a.req = req
	if rc := GetResponseContext(a.ctx); rc != nil && rc.Request == sent {
		rc.Request = req
	}
	if redirect != nil {
		redirect.Request = req // The next hop starts with the headers of the caller.
	}
	if first && !handled {
		return data, redirect, handled, err
	}
	observed := err
	if !handled {
		observed = cmp.Or(err, errRetryDeclined)
	}
	if a.encoded != nil && a.err() == nil {
		observed = a.encoded.err // The response was complete if only the decoder failed.
	} else if err != nil {
		observed = a.cause(err)
	}
	finish(a.received, observed)
	return data, redirect, handled, err
}

// encodedBody keeps the error of the connection apart from the one of the decoder.
type encodedBody struct {
	io.ReadCloser

	err error
}

func (b *encodedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

// do releases the host slot before following a redirect or finishing the attempt.
func (t *DirectHTTP1Transport) do(a *directAttempt, body []byte) (data []byte, redirect *http.Response, handled bool, err error) {
	req := a.req
	if err := a.err(); err != nil {
		return nil, nil, true, err
	}
	if t.cfg.Proxy != nil {
		// Some networks allow connections only through the proxy, so never connect if it is unclear.
		if proxy, err := t.cfg.Proxy(req); proxy != nil || err != nil {
			return nil, nil, false, nil //nolint:nilerr // The fallback asks again and returns the error.
		}
	}
	key := hostKey{https: req.URL.Scheme == "https"}
	if key.https {
		key.addr = net.JoinHostPort(req.URL.Hostname(), cmp.Or(req.URL.Port(), "443"))
		if _, ok := t.http2.Load(key.addr); ok {
			if admitted, err := a.admit(t); !admitted {
				return nil, nil, err != nil, err
			}
			data, redirect, handled, err = t.doHTTP2(a, key, body)
			if !errors.Is(err, errNotHTTP2) {
				return data, redirect, handled, err
			}
		}
	} else {
		key.addr = net.JoinHostPort(req.URL.Hostname(), cmp.Or(req.URL.Port(), "80"))
	}
	data, redirect, handled, err = t.doHTTP1(a, key, body)
	if errors.Is(err, errHTTP2) {
		sent := handled
		data, redirect, handled, err = t.doHTTP2(a, key, body)
		return data, redirect, handled || sent, err
	}
	return data, redirect, handled, err
}

// doHTTP1 returns errHTTP2 if the server offers HTTP/2. handled is then true if the server can have seen the request.
func (t *DirectHTTP1Transport) doHTTP1(a *directAttempt, key hostKey, body []byte) (data []byte, redirect *http.Response, handled bool, err error) {
	p, release := t.acquire(key)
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
		if _, ok := t.http2.Load(key.addr); ok && key.https {
			return nil, nil, false, errHTTP2 // Learned while this request waited.
		}
	}
	if admitted, err := a.admit(t); !admitted {
		return nil, nil, err != nil, err
	}
	ctx, req := a.ctx, a.req
	if err := a.err(); err != nil {
		return nil, nil, true, err
	}
	c := t.take(p, a.deadline)
	reused := c != nil
	if !reused {
		if c, err = a.dial(t, key); err != nil {
			return nil, nil, !errors.Is(err, errHTTP2) && !t.localhostRefused(req, err), err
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
	if err != nil && reused && c.remaining == t.cfg.MaxResponseHeaderBytes && a.replayable() &&
		!errors.Is(err, os.ErrDeadlineExceeded) && stop() {
		// The server closed the idle connection while the request was on its way.
		// Like net/http, send a request that may run twice again, but never a third time through the fallback.
		_ = c.Close()
		if c, err = a.dial(t, key); err != nil {
			return nil, nil, true, err
		}
		stop = context.AfterFunc(ctx, func() { _ = c.Close() })
		resp, err = c.roundTrip(req, body, &t.cfg, a.deadline)
	}
	if err == nil {
		resp.TLS = tlsState(c.Conn)
		a.received = resp
	}
	if err == nil && !a.raw && shouldRedirect(resp) {
		redirect = resp
	} else if err == nil {
		SetResponseStatus(ctx, req, resp)
		if t.cfg.ResponseHeaderTimeout > 0 {
			err = c.SetReadDeadline(a.deadline)
		}
		if err == nil && a.raw {
			data, err = readIdentityBody(ctx, resp)
		} else if err == nil {
			if a.observer != nil && resp.Body != http.NoBody && resp.Header.Get(ContentEncodingHeader) != "" {
				a.encoded = &encodedBody{ReadCloser: resp.Body}
				resp.Body = a.encoded
			}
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

// localhostRefused returns true if the fallback transport should try another host.
func (t *DirectHTTP1Transport) localhostRefused(req *http.Request, err error) bool {
	return t.cfg.LocalhostFallback && errors.Is(err, syscall.ECONNREFUSED) && isLocalhost(req.URL.Hostname())
}

func isLocalhost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

var errHTTP2 = errors.New("httpclient: the server negotiated HTTP/2")

func (a *directAttempt) dial(t *DirectHTTP1Transport, key hostKey) (*directConn, error) {
	ctx, cancel := a.withDeadline()
	defer cancel()
	conn, err := t.cfg.Dialer.DialContext(ctx, "tcp", key.addr)
	if err != nil {
		return nil, err
	}
	if key.https {
		if conn, err = t.handshake(ctx, conn, a.req.URL.Hostname()); err != nil {
			return nil, err
		}
		if negotiatedHTTP2(conn) {
			t.addHTTP2(key, conn)
			t.http2.Store(key.addr, true)
			return nil, errHTTP2
		}
	}
	if err := conn.SetDeadline(a.deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	c := &directConn{Conn: conn, writer: bufio.NewWriter(conn), ready: make(chan bool, 1), idleProbe: newIdleProbe(conn)}
	c.reader = bufio.NewReader(c)
	return c, nil
}

func (t *DirectHTTP1Transport) handshake(ctx context.Context, conn net.Conn, host string) (net.Conn, error) {
	config := t.tls.Clone()
	if config.ServerName == "" {
		config.ServerName = host
	}
	ctx, cancel := context.WithTimeout(ctx, t.cfg.TLSHandshakeTimeout)
	defer cancel()
	secure := tls.Client(conn, config)
	if err := secure.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		var record tls.RecordHeaderError
		if errors.As(err, &record) && string(record.RecordHeader[:]) == "HTTP/" {
			err = http.ErrSchemeMismatch
		}
		return nil, err
	}
	return secure, nil
}

func tlsState(conn net.Conn) *tls.ConnectionState {
	secure, ok := conn.(*tls.Conn)
	if !ok {
		return nil
	}
	state := secure.ConnectionState()
	return &state
}

func negotiatedHTTP2(conn net.Conn) bool {
	secure, ok := conn.(*tls.Conn)
	return ok && secure.ConnectionState().NegotiatedProtocol == "h2"
}

func (a *directAttempt) replayable() bool {
	req := a.req
	if a.raw && req.ContentLength > 0 && req.GetBody == nil {
		return false
	}
	return req.Method != http.MethodPost || req.Header["Idempotency-Key"] != nil || req.Header["X-Idempotency-Key"] != nil
}

var errInvalidHeader = errors.New("httpclient: the observer added an invalid header")

var errRetryDeclined = errors.New("httpclient: the attempt tracer declined a retry")

var errHeaderLimit = errors.New("httpclient: response headers exceed MaxResponseHeaderBytes")

type headerTimeoutError struct{}

func (headerTimeoutError) Error() string   { return "net/http: timeout awaiting response headers" }
func (headerTimeoutError) Timeout() bool   { return true }
func (headerTimeoutError) Temporary() bool { return true }
func (headerTimeoutError) Is(err error) bool {
	return err == os.ErrDeadlineExceeded || err == context.DeadlineExceeded
}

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
	headerTimeout := false
	if cfg.ResponseHeaderTimeout > 0 {
		header := time.Now().Add(cfg.ResponseHeaderTimeout)
		if headerTimeout = deadline.IsZero() || header.Before(deadline); !headerTimeout {
			header = deadline
		}
		if err := c.SetReadDeadline(header); err != nil {
			return nil, err
		}
	}
	for {
		resp, err := http.ReadResponse(c.reader, req)
		if err != nil {
			// Return the errors of net/http, because retry rules distinguish them.
			switch {
			case c.remaining == 0:
				err = errHeaderLimit
			case headerTimeout && errors.Is(err, os.ErrDeadlineExceeded):
				err = headerTimeoutError{}
			case c.remaining == cfg.MaxResponseHeaderBytes && errors.Is(err, io.ErrUnexpectedEOF):
				err = io.EOF // The server closed the connection without a response.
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
