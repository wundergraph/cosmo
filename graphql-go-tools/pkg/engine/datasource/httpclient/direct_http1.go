package httpclient

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"math"
	"net"
	"net/http"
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

func (t *DirectHTTP1Transport) take(p *hostPool) *directConn {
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
	if c.SetReadDeadline(time.Now()) == nil && <-c.ready && c.SetReadDeadline(time.Time{}) == nil {
		return c
	}
	_ = c.Close()
	return nil
}

func (t *DirectHTTP1Transport) put(p *hostPool, c *directConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p.idle) >= t.cfg.MaxIdleConnsPerHost || c.SetReadDeadline(time.Now().Add(t.cfg.IdleConnTimeout)) != nil {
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

// doDirect applies one timeout to admission, dialing and the whole response.
func (t *DirectHTTP1Transport) doDirect(ctx context.Context, baseHeaders http.Header, rawURL, method, extraHeaders, body []byte, timeout time.Duration) ([]byte, bool, error) {
	if t == nil || t.base.Proxy != nil || (!t.ownBase && t.base.DialContext != nil) || t.base.DisableKeepAlives ||
		t.base.Dial != nil || //nolint:staticcheck // Legacy dial hooks must also run on the fallback path.
		(t.base.Protocols != nil && (!t.base.Protocols.HTTP1() || t.base.Protocols.UnencryptedHTTP2())) {
		return nil, false, nil
	}
	req, ok := buildDirectHTTPRequest(ctx, baseHeaders, rawURL, method, extraHeaders, body)
	if !ok {
		return nil, false, nil
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	SetResponseStatus(ctx, req, nil)
	data, redirect, err := t.do(ctx, req, body)
	if redirect != nil {
		data, err = followRedirect(ctx, t.base, redirect, body)
	}
	if _, wrapped := errors.AsType[*url.Error](err); err != nil && !wrapped {
		err = &url.Error{Op: req.Method[:1] + strings.ToLower(req.Method[1:]), URL: req.URL.String(), Err: err}
	}
	return data, true, err
}

// do releases the host slot and the connection before handing off a redirect.
func (t *DirectHTTP1Transport) do(ctx context.Context, req *http.Request, body []byte) (data []byte, redirect *http.Response, err error) {
	addr := net.JoinHostPort(req.URL.Hostname(), cmp.Or(req.URL.Port(), "80"))
	p, release := t.acquire(addr)
	defer release()
	if p.slots != nil {
		select {
		case p.slots <- struct{}{}:
			defer func() { <-p.slots }()
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c := t.take(p)
	if c == nil {
		conn, err := directDialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, nil, err
		}
		c = &directConn{Conn: conn, writer: bufio.NewWriter(conn), ready: make(chan bool, 1)}
		c.reader = bufio.NewReader(c)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	resp, err := c.roundTrip(req, body, t.cfg)
	if err == nil && shouldRedirect(resp) {
		redirect = resp
	} else if err == nil {
		SetResponseStatus(ctx, req, resp)
		if t.cfg.ResponseHeaderTimeout > 0 {
			err = c.SetReadDeadline(time.Time{})
		}
		if err == nil {
			data, err = readResponseBody(ctx, resp)
		}
		if err != nil {
			_ = c.Close() // Avoid draining an incomplete frame after a decoder error.
		}
		data, err = finishBody(data, err, resp.Body.Close())
	}
	if stop() && err == nil && redirect == nil && !resp.Close && c.reader.Buffered() == 0 {
		t.put(p, c)
	} else {
		_ = c.Close()
	}
	if err != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	return data, redirect, err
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

func (c *directConn) roundTrip(req *http.Request, body []byte, cfg DirectHTTP1Config) (*http.Response, error) {
	c.remaining = cfg.MaxResponseHeaderBytes
	if err := c.writeRequest(req, body); err != nil {
		return nil, err
	}
	if cfg.ResponseHeaderTimeout > 0 {
		if err := c.SetReadDeadline(time.Now().Add(cfg.ResponseHeaderTimeout)); err != nil {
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
