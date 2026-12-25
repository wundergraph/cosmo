package httpclient

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const (
	h2FrameHeader  = 9
	h2MaxFrameSize = 16 << 10
	// The reader stores a body as it arrives, so the windows only have to be large enough to never stop a server.
	h2StreamWindow = 4 << 20
	h2ConnWindow   = 1 << 30
	// A server that makes the client answer more control frames than this without reading them is broken.
	h2MaxReplies = 64 << 10
	// More than all streams of a usual server can queue. The server stopped reading long ago.
	h2MaxQueued = 16 << 20
	// Several connections let several cores decrypt and parse responses.
	h2ConnsPerHost = 4
)

var (
	errNotHTTP2 = errors.New("httpclient: the server did not negotiate HTTP/2")
	// errH2Unsent means that the server has not processed the request, so it can be sent again.
	errH2Unsent = errors.New("httpclient: the connection closed before the server processed the request")
)

// h2Pool has the connections to one host.
type h2Pool struct {
	conns   []*h2Conn
	dialing bool
	changed chan struct{} // closed when a waiting request should look again
}

func (p *h2Pool) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (t *DirectHTTP1Transport) h2Pool(key hostKey) *h2Pool {
	p := t.h2Hosts[key]
	if p == nil {
		p = &h2Pool{changed: make(chan struct{})}
		t.h2Hosts[key] = p
	}
	return p
}

// addHTTP2 takes over a connection that negotiated HTTP/2.
func (t *DirectHTTP1Transport) addHTTP2(key hostKey, conn net.Conn) {
	t.mu.Lock()
	p := t.h2Pool(key)
	if len(p.conns) >= t.h2Limit() {
		t.mu.Unlock()
		_ = conn.Close()
		return
	}
	c := newH2Conn(t, key, conn)
	p.conns = append(p.conns, c)
	p.notify()
	t.mu.Unlock()
	c.start()
}

// h2Limit returns the number of connections to one host while they accept more streams.
func (t *DirectHTTP1Transport) h2Limit() int {
	if t.cfg.MaxConnsPerHost > 0 {
		return min(h2ConnsPerHost, t.cfg.MaxConnsPerHost)
	}
	return h2ConnsPerHost
}

// reserveHTTP2 returns a connection with room for one more stream.
func (t *DirectHTTP1Transport) reserveHTTP2(a *directAttempt, key hostKey) (*h2Conn, error) {
	host := a.req.URL.Hostname()
	var waitCtx context.Context
	for {
		t.mu.Lock()
		p := t.h2Pool(key)
		var best *h2Conn
		load, refuses := 0, false
		for _, c := range p.conns {
			n, ok := c.load()
			if ok && (best == nil || n < load) {
				best, load = c, n
			}
			// The server allows no streams at all, so another connection would not help.
			refuses = refuses || !ok && n == 0
		}
		limit := t.h2Limit()
		if best == nil {
			// All connections are full. Then the only limit is the configured one.
			limit = cmp.Or(max(0, t.cfg.MaxConnsPerHost), len(p.conns)+1)
		}
		grow := !p.dialing && !refuses && len(p.conns) < limit && (best == nil || load > 0)
		if best != nil && best.reserve() {
			if grow {
				p.dialing = true
				go func() { _ = t.dialHTTP2(context.Background(), key, host, p) }()
			}
			t.mu.Unlock()
			return best, nil
		}
		if best != nil {
			t.mu.Unlock()
			continue // The connection just closed or filled up.
		}
		changed := p.changed
		if grow {
			p.dialing = true
		}
		t.mu.Unlock()
		if waitCtx == nil {
			var cancel context.CancelFunc
			waitCtx, cancel = a.withDeadline() //nolint:fatcontext // Only once per call.
			defer cancel()
		}
		if grow {
			if err := t.dialHTTP2(waitCtx, key, host, p); err != nil {
				return nil, err
			}
			continue
		}
		select {
		case <-changed:
		case <-waitCtx.Done():
			return nil, waitCtx.Err()
		}
	}
}

func (t *DirectHTTP1Transport) dialHTTP2(ctx context.Context, key hostKey, host string, p *h2Pool) error {
	conn, err := t.cfg.Dialer.DialContext(ctx, "tcp", key.addr)
	var c *h2Conn
	if err == nil {
		conn, err = t.handshake(ctx, conn, host)
	}
	if err == nil && !negotiatedHTTP2(conn) {
		_ = conn.Close()
		t.http2.Delete(key.addr)
		err = errNotHTTP2
	}
	if err == nil {
		c = newH2Conn(t, key, conn)
	}
	t.mu.Lock()
	p.dialing = false
	// A request that started with HTTP/1 can have added its connection meanwhile.
	full := t.cfg.MaxConnsPerHost > 0 && len(p.conns) >= t.cfg.MaxConnsPerHost
	if c != nil && !full {
		p.conns = append(p.conns, c)
	}
	p.notify()
	if len(p.conns) == 0 && t.h2Hosts[key] == p {
		delete(t.h2Hosts, key)
	}
	t.mu.Unlock()
	if full && conn != nil {
		_ = conn.Close()
	} else if c != nil {
		c.start()
	}
	return err
}

// removeHTTP2 forgets a connection that takes no more streams.
func (t *DirectHTTP1Transport) removeHTTP2(c *h2Conn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.h2Hosts[c.key]
	if p == nil {
		return
	}
	if i := slices.Index(p.conns, c); i >= 0 {
		p.conns = slices.Delete(p.conns, i, i+1)
	}
	p.notify()
	if len(p.conns) == 0 && !p.dialing {
		delete(t.h2Hosts, c.key)
	}
}

func (t *DirectHTTP1Transport) notifyHTTP2(key hostKey) {
	t.mu.Lock()
	if p := t.h2Hosts[key]; p != nil {
		p.notify()
	}
	t.mu.Unlock()
}

// doHTTP2 has the same results as do.
func (t *DirectHTTP1Transport) doHTTP2(a *directAttempt, key hostKey, body []byte) ([]byte, *http.Response, bool, error) {
	data, redirect, err := t.sendHTTP2(a, key, body)
	if canceled := a.err(); canceled != nil {
		return nil, nil, true, canceled
	}
	// The fallback transport can send a request that no connection has seen.
	declined := errors.Is(err, errNotHTTP2) || t.localhostRefused(a.req, err)
	return data, redirect, !declined, err
}

func (t *DirectHTTP1Transport) sendHTTP2(a *directAttempt, key hostKey, body []byte) ([]byte, *http.Response, error) {
	for tries := 0; ; tries++ {
		c, err := t.reserveHTTP2(a, key)
		if err != nil {
			return nil, nil, err
		}
		s, err := c.roundTrip(a, body, t.cfg.ResponseHeaderTimeout)
		if errors.Is(err, errH2Unsent) && tries < 5 {
			continue
		}
		if s.resp != nil {
			a.received = s.resp
			SetResponseStatus(a.ctx, a.req, s.resp)
		}
		if err != nil {
			return nil, nil, err
		}
		resp, data, pooled := s.resp, s.body, s.pooled
		s.recycle()
		if !a.raw && shouldRedirect(resp) {
			SetResponseStatus(a.ctx, a.req, nil)
			resp.Body = http.NoBody
			return nil, resp, nil
		}
		rc := GetResponseContext(a.ctx)
		if rc != nil {
			rc.Body = nil
		}
		encoding := resp.Header.Get(ContentEncodingHeader)
		if !a.raw && len(data) > 0 && (encoding == EncodingGzip || encoding == EncodingDeflate) {
			resp.Body = io.NopCloser(bytes.NewReader(data))
			a.encoded = &encodedBody{ReadCloser: resp.Body}
			decoded, err := readResponseBody(a.ctx, resp)
			resp.Body = http.NoBody
			if pooled != nil {
				pooled.Data = data
				pooled.Release()
			}
			return decoded, nil, err
		}
		resp.Body = http.NoBody
		if pooled != nil && rc != nil {
			pooled.Data, rc.Body = data, pooled
			data = slices.Clip(data)
		}
		if data == nil {
			data = []byte{}
		}
		return data, nil, nil
	}
}

// h2Stream is one request. The reader of the connection owns the body until it signals done.
type h2Stream struct {
	id       uint32
	req      *http.Request
	pool     bool  // the body goes into a pooled buffer
	length   int64 // of the body, or -1. The caller can change resp.
	limit    int64 // for the headers that can still arrive
	hint     int
	resp     *http.Response // guarded by h2Conn.mu until done
	body     []byte
	pooled   *Body
	bodiless bool
	received int64 // bytes since the last window update
	size     int64 // of the whole body
	err      error
	done     chan struct{}
	timer    *time.Timer

	// guarded by h2Conn.mu
	unsent []byte // waits for a window update
	window int64  // to send
	sent   bool   // the last frame is queued
}

var h2Streams = sync.Pool{New: func() any {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	return &h2Stream{done: make(chan struct{}, 1), timer: timer}
}}

// recycle is only for a stream whose reader signaled done.
func (s *h2Stream) recycle() {
	s.timer.Stop()
	*s = h2Stream{done: s.done, timer: s.timer}
	h2Streams.Put(s)
}

type h2Conn struct {
	t      *DirectHTTP1Transport
	key    hostKey
	conn   net.Conn
	tls    *tls.ConnectionState
	reader *bufio.Reader

	mu        sync.Mutex
	wake      sync.Cond // the writer waits for queued frames
	queued    []byte
	streams   map[uint32]*h2Stream
	reserved  int // streams without an ID
	nextID    uint32
	taken     uint32 // streams from this ID on are still in the queue
	replies   int    // queued bytes that answer frames of the server
	encoder   *hpack.Encoder
	block     bytes.Buffer
	names     map[string]string // lower case
	values    map[string]string // the encoder keeps them
	window    int64             // to send
	peer      h2Settings
	closing   bool // takes no more streams
	err       error
	idleSince time.Time
	lastFrame time.Time
	idleTimer *time.Timer

	// used by the reader only
	decoder  *hpack.Decoder
	headers  []byte
	fields   h2Fields
	consumed int64
}

type h2Settings struct {
	maxStreams, maxFrame, maxHeaderList uint32
	window                              int64
}

type h2Fields struct {
	status   int
	header   http.Header
	size     int64
	limit    int64
	invalid  bool
	tooLarge bool
	regular  bool
}

func newH2Conn(t *DirectHTTP1Transport, key hostKey, conn net.Conn) *h2Conn {
	c := &h2Conn{
		t: t, key: key, conn: conn, tls: tlsState(conn), reader: bufio.NewReaderSize(conn, 16<<10),
		streams: make(map[uint32]*h2Stream), nextID: 1, names: make(map[string]string), values: make(map[string]string),
		window: 65535, peer: h2Settings{maxStreams: 100, maxFrame: h2MaxFrameSize, window: 65535},
		idleSince: time.Now(),
	}
	c.wake.L = &c.mu
	c.encoder = hpack.NewEncoder(&c.block)
	c.decoder = hpack.NewDecoder(4096, c.field)
	c.decoder.SetMaxStringLength(int(min(max(t.cfg.MaxResponseHeaderBytes, h2MaxFrameSize), 1<<30)))
	c.queued = append(c.queued, http2.ClientPreface...)
	c.queued = appendH2Header(c.queued, 12, http2.FrameSettings, 0, 0)
	c.queued = appendH2Setting(c.queued, http2.SettingEnablePush, 0)
	c.queued = appendH2Setting(c.queued, http2.SettingInitialWindowSize, h2StreamWindow)
	c.queued = appendH2WindowUpdate(c.queued, 0, h2ConnWindow)
	return c
}

func (c *h2Conn) start() {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return // CloseIdleConnections was faster.
	}
	c.idleTimer = time.AfterFunc(c.t.cfg.IdleConnTimeout, c.closeIfIdle)
	c.mu.Unlock()
	go c.write()
	go c.read()
}

func (c *h2Conn) closeIfIdle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	left := c.t.cfg.IdleConnTimeout
	if len(c.streams)+c.reserved == 0 {
		if left -= time.Since(c.idleSince); left <= 0 {
			c.closing = true
			go c.fail(errH2Unsent)
			return
		}
	}
	c.idleTimer.Reset(left)
}

func (c *h2Conn) closeIfUnused() {
	c.mu.Lock()
	unused := len(c.streams)+c.reserved == 0
	c.closing = c.closing || unused
	c.mu.Unlock()
	if unused {
		c.fail(errH2Unsent)
	}
}

// load returns the number of streams, or false if there is no room.
func (c *h2Conn) load() (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.streams) + c.reserved
	return n, !c.closing && n < int(min(c.peer.maxStreams, 1<<20))
}

func (c *h2Conn) reserve() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing || len(c.streams)+c.reserved >= int(min(c.peer.maxStreams, 1<<20)) {
		return false
	}
	c.reserved++
	return true
}

// roundTrip returns when the whole response is there. After an error, the stream must not be used again.
func (c *h2Conn) roundTrip(a *directAttempt, body []byte, headerTimeout time.Duration) (*h2Stream, error) {
	s := h2Streams.Get().(*h2Stream)
	s.req, s.length, s.limit = a.req, -1, c.t.cfg.MaxResponseHeaderBytes
	s.bodiless = a.req.Method == http.MethodHead
	s.hint, _ = a.ctx.Value(sizeHintKey).(int)
	if rc := GetResponseContext(a.ctx); rc != nil {
		s.pool = rc.PoolBody
	}
	start := time.Now()
	if err := c.send(a, s, body); err != nil {
		return s, err
	}
	var timer <-chan time.Time
	var headerDeadline time.Time
	if headerTimeout > 0 {
		headerDeadline = start.Add(headerTimeout)
		s.timer.Reset(time.Until(headerDeadline))
		timer = s.timer.C
	}
	if !a.deadline.IsZero() && (headerDeadline.IsZero() || a.deadline.Before(headerDeadline)) {
		headerDeadline = time.Time{}
		s.timer.Reset(time.Until(a.deadline))
		timer = s.timer.C
	}
	for {
		select {
		case <-s.done:
			return s, s.err
		case <-a.ctx.Done():
			return c.abandon(s, a.ctx.Err(), start, false)
		case <-timer:
			if headerDeadline.IsZero() {
				return c.abandon(s, context.DeadlineExceeded, start, true)
			}
			c.mu.Lock()
			received := s.resp != nil
			c.mu.Unlock()
			if !received {
				return c.abandon(s, headerTimeoutError{}, start, true)
			}
			headerDeadline, timer = time.Time{}, nil
			if !a.deadline.IsZero() {
				s.timer.Reset(time.Until(a.deadline))
				timer = s.timer.C
			}
		}
	}
}

// abandon cancels a stream. The reader can still use s, so the caller gets another one.
func (c *h2Conn) abandon(s *h2Stream, err error, start time.Time, timeout bool) (*h2Stream, error) {
	c.mu.Lock()
	result := &h2Stream{resp: s.resp}
	if c.streams[s.id] == s {
		c.queue(appendH2Reset(c.queued, s.id, http2.ErrCodeCancel))
		if timeout && c.lastFrame.Before(start) {
			c.closing = true // Nothing arrived for this long, so the peer is probably gone.
		}
		c.remove(s)
	}
	c.release()
	return result, err
}

// release unlocks c.mu and tells the waiting requests that a stream ended.
func (c *h2Conn) release() {
	closing := c.closing
	c.mu.Unlock()
	if closing {
		c.t.removeHTTP2(c)
	} else {
		c.t.notifyHTTP2(c.key)
	}
}

// queue must be called with c.mu.
func (c *h2Conn) queue(frames []byte) {
	c.queued = frames
	c.wake.Signal()
}

// remove must be called with c.mu.
func (c *h2Conn) remove(s *h2Stream) {
	delete(c.streams, s.id)
	s.unsent = nil // It belongs to the caller.
	if len(c.streams)+c.reserved == 0 {
		c.idleSince = time.Now()
		if c.closing {
			go c.fail(errH2Unsent)
		}
	}
}

func (c *h2Conn) send(a *directAttempt, s *h2Stream, body []byte) error {
	c.mu.Lock()
	c.reserved--
	if err := c.open(a, s, body); err != nil {
		if len(c.streams)+c.reserved == 0 {
			c.idleSince = time.Now()
			if c.closing {
				go c.fail(errH2Unsent)
			}
		}
		c.release()
		return err
	}
	c.mu.Unlock()
	return nil
}

// open must be called with c.mu.
func (c *h2Conn) open(a *directAttempt, s *h2Stream, body []byte) error {
	// The request can have ended, and the server can have lowered its limit since the reservation.
	if err := a.err(); err != nil || len(c.streams) >= int(min(c.peer.maxStreams, 1<<20)) {
		return cmp.Or(err, errH2Unsent)
	}
	if c.err != nil || c.closing || c.nextID > 1<<31-3 || len(c.queued) > h2MaxQueued {
		c.closing = true
		return errH2Unsent
	}
	if c.peer.maxHeaderList > 0 {
		size := uint64(0)
		c.fieldsOf(s.req, len(body), func(f hpack.HeaderField) { size += uint64(f.Size()) })
		if size > uint64(c.peer.maxHeaderList) {
			return errors.New("httpclient: the request headers exceed the limit of the server")
		}
	}
	c.fieldsOf(s.req, len(body), func(f hpack.HeaderField) { _ = c.encoder.WriteField(f) }) // A bytes.Buffer returns no error.
	s.id = c.nextID
	c.nextID += 2
	s.window = c.peer.window
	c.streams[s.id] = s

	out := c.queued
	flags := http2.Flags(0)
	if len(body) == 0 {
		flags = http2.FlagHeadersEndStream
		s.sent = true
	}
	kind := http2.FrameHeaders
	for block := c.block.Bytes(); ; {
		n := min(len(block), int(c.peer.maxFrame))
		if n == len(block) {
			flags |= http2.FlagHeadersEndHeaders
		}
		out = append(appendH2Header(out, n, kind, flags, s.id), block[:n]...)
		if block = block[n:]; len(block) == 0 {
			break
		}
		kind, flags = http2.FrameContinuation, 0
	}
	c.block.Reset()
	s.unsent = body
	c.queue(c.appendBody(out, s))
	return nil
}

// appendBody queues as much of the body as the windows allow.
func (c *h2Conn) appendBody(out []byte, s *h2Stream) []byte {
	for !s.sent {
		n := min(int64(len(s.unsent)), int64(c.peer.maxFrame), c.window, s.window)
		if n <= 0 {
			break
		}
		flags := http2.Flags(0)
		if int(n) == len(s.unsent) {
			flags, s.sent = http2.FlagDataEndStream, true
		}
		out = append(appendH2Header(out, int(n), http2.FrameData, flags, s.id), s.unsent[:n]...)
		s.unsent = s.unsent[n:]
		c.window -= n
		s.window -= n
	}
	return out
}

// fieldsOf must be called with c.mu.
func (c *h2Conn) fieldsOf(req *http.Request, length int, add func(hpack.HeaderField)) {
	field := func(name, value string, sensitive bool) {
		if !sensitive {
			value, sensitive = c.keep(value)
		}
		add(hpack.HeaderField{Name: name, Value: value, Sensitive: sensitive})
	}
	field(":authority", cmp.Or(req.Host, req.URL.Host), false)
	field(":method", req.Method, false)
	field(":path", req.URL.RequestURI(), false)
	field(":scheme", "https", false)
	agent := "Go-http-client/2.0"
	for name, values := range req.Header {
		lower, ok := c.names[name]
		if !ok {
			lower = strings.ToLower(name)
			if len(c.names) < 256 {
				c.names[strings.Clone(name)] = strings.Clone(lower) // The caller can own the name.
			}
		}
		switch lower {
		case "user-agent":
			// The same rules as for HTTP/1: only the first value counts, and an empty one sends none.
			agent = ""
			if len(values) > 0 {
				agent = values[0]
			}
			continue
		case "te", "keep-alive", "proxy-connection":
			continue // They describe an HTTP/1 connection.
		}
		// Only values that repeat are worth a place in the table of the connection.
		repeats := lower == "accept" || lower == "content-type" || lower == "accept-encoding"
		for _, value := range values {
			field(lower, value, !repeats)
		}
	}
	if agent != "" {
		field("user-agent", agent, false)
	}
	if length > 0 || req.Method == http.MethodPost {
		field("content-length", strconv.Itoa(length), true)
	}
}

// keep returns a copy of a value for the table of the encoder, because the caller can reuse the memory of its strings.
// If there are too many values, the field must stay out of the table.
func (c *h2Conn) keep(value string) (string, bool) {
	kept, ok := c.values[value]
	if ok {
		return kept, false
	}
	if len(c.values) >= 256 || len(value) > 1<<10 {
		return value, true
	}
	kept = strings.Clone(value)
	c.values[kept] = kept
	return kept, false
}

func (c *h2Conn) write() {
	var out []byte
	for {
		c.mu.Lock()
		for len(c.queued) == 0 && c.err == nil {
			c.wake.Wait()
		}
		if c.err != nil {
			c.mu.Unlock()
			return
		}
		out, c.queued = c.queued, out[:0]
		c.taken, c.replies = c.nextID, 0
		c.mu.Unlock()
		if _, err := c.conn.Write(out); err != nil {
			c.fail(err)
			return
		}
		if cap(out) > 256<<10 {
			out = nil
		}
	}
}

// fail closes the connection and ends all its streams.
func (c *h2Conn) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err, c.closing = err, true
	c.wake.Signal()
	streams := c.streams
	c.streams = nil
	if c.idleTimer != nil {
		c.idleTimer.Stop()
	}
	for _, s := range streams {
		s.unsent = nil
		s.err = err
		if s.id >= c.taken {
			s.err = errH2Unsent
		}
	}
	c.mu.Unlock()
	c.t.removeHTTP2(c)
	for _, s := range streams {
		s.done <- struct{}{}
	}
	_ = c.conn.Close()
}

func (c *h2Conn) read() {
	err := c.readFrames()
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	c.fail(err)
}

func (c *h2Conn) readFrames() error {
	var head [h2FrameHeader]byte
	for first := true; ; first = false {
		if _, err := io.ReadFull(c.reader, head[:]); err != nil {
			return err
		}
		size := int(head[0])<<16 | int(head[1])<<8 | int(head[2])
		kind, flags, id := http2.FrameType(head[3]), http2.Flags(head[4]), binary.BigEndian.Uint32(head[5:])&(1<<31-1)
		if size > h2MaxFrameSize {
			return http2.ConnectionError(http2.ErrCodeFrameSize)
		}
		if first && (kind != http2.FrameSettings || flags.Has(http2.FlagSettingsAck)) {
			return http2.ConnectionError(http2.ErrCodeProtocol)
		}
		if kind == http2.FrameData {
			if err := c.readData(size, flags, id); err != nil {
				return err
			}
			continue
		}
		payload, err := c.reader.Peek(size)
		if err != nil {
			return err
		}
		switch kind {
		case http2.FrameHeaders:
			err = c.readHeaders(payload, flags, id)
		case http2.FrameSettings:
			err = c.readSettings(payload, flags, id)
		case http2.FrameWindowUpdate:
			err = c.readWindowUpdate(payload, id)
		case http2.FramePing:
			err = c.readPing(payload, flags, id)
		case http2.FrameGoAway:
			err = c.readGoAway(payload, id)
		case http2.FrameRSTStream:
			err = c.readReset(payload, id)
		case http2.FrameContinuation, http2.FramePushPromise:
			err = http2.ConnectionError(http2.ErrCodeProtocol)
		}
		if err != nil {
			return err
		}
		// readHeaders has consumed its payload, because more frames can follow.
		if kind != http2.FrameHeaders {
			if _, err := c.reader.Discard(size); err != nil {
				return err
			}
		}
	}
}

// stream returns nil for a stream that ended already.
func (c *h2Conn) stream(id uint32) (*h2Stream, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id&1 == 0 || id >= c.nextID {
		return nil, http2.ConnectionError(http2.ErrCodeProtocol)
	}
	c.lastFrame = time.Now()
	return c.streams[id], nil
}

// finish gives the stream to the caller. An error that is no answer of the server also resets the stream.
func (c *h2Conn) finish(s *h2Stream, err error, code http2.ErrCode) {
	c.mu.Lock()
	if c.streams[s.id] != s {
		c.mu.Unlock()
		return // The caller has left.
	}
	if code != http2.ErrCodeNo || !s.sent {
		// The server answered before it read the whole request, or its answer is unusable.
		c.queue(appendH2Reset(c.queued, s.id, code))
	}
	full := len(c.streams)+c.reserved >= int(min(c.peer.maxStreams, 1<<20))
	c.remove(s)
	c.mu.Unlock()
	if full {
		c.t.notifyHTTP2(c.key)
	}
	s.err = err
	s.done <- struct{}{}
}

func (c *h2Conn) readData(size int, flags http2.Flags, id uint32) error {
	s, err := c.stream(id)
	if err != nil {
		return err
	}
	length, padding := size, 0
	if flags.Has(http2.FlagDataPadded) {
		if size == 0 {
			return http2.ConnectionError(http2.ErrCodeProtocol)
		}
		b, err := c.reader.ReadByte()
		if err != nil {
			return err
		}
		length, padding = size-1-int(b), int(b)
		if length < 0 {
			return http2.ConnectionError(http2.ErrCodeProtocol)
		}
	}
	if s != nil && (s.resp == nil || (length > 0 && (s.bodiless || (s.length >= 0 && s.size+int64(length) > s.length)))) {
		c.finish(s, http2.StreamError{StreamID: id, Code: http2.ErrCodeProtocol}, http2.ErrCodeProtocol)
		s = nil
	}
	if s == nil {
		padding += length
	} else if length > 0 {
		if s.body == nil {
			s.allocate()
		}
		s.body = slices.Grow(s.body, length)
		n := len(s.body)
		s.body = s.body[:n+length]
		if _, err := io.ReadFull(c.reader, s.body[n:]); err != nil {
			return err
		}
		s.size += int64(length)
	}
	if _, err := c.reader.Discard(padding); err != nil {
		return err
	}
	end := flags.Has(http2.FlagDataEndStream)
	c.consumed += int64(size)
	if s != nil {
		s.received += int64(size)
	}
	conn, stream := c.consumed >= h2ConnWindow/2, s != nil && !end && s.received >= h2StreamWindow/2
	if conn || stream {
		c.mu.Lock()
		out := c.queued
		if conn {
			out = appendH2WindowUpdate(out, 0, uint32(c.consumed))
			c.consumed = 0
		}
		if stream && c.streams[id] == s {
			out = appendH2WindowUpdate(out, id, uint32(s.received))
			s.received = 0
		}
		c.queue(out)
		c.mu.Unlock()
	}
	if s != nil && end {
		c.end(s)
	}
	return nil
}

func (s *h2Stream) allocate() {
	hint := s.hint
	if hint <= 0 || hint > 1<<31-1 {
		hint = 1024
	}
	if s.length > 0 {
		hint = int(min(s.length, int64(max(hint, 1<<20))))
	}
	if s.pool {
		s.pooled = acquireBody(hint)
		s.body = s.pooled.Data[:0]
		return
	}
	s.body = make([]byte, 0, hint)
}

func (c *h2Conn) end(s *h2Stream) {
	if s.length >= 0 && s.size != s.length && !s.bodiless {
		c.finish(s, io.ErrUnexpectedEOF, http2.ErrCodeProtocol)
		return
	}
	c.finish(s, nil, http2.ErrCodeNo)
}

func (c *h2Conn) readHeaders(payload []byte, flags http2.Flags, id uint32) error {
	s, err := c.stream(id)
	if err != nil {
		return err
	}
	size := len(payload)
	padding := 0
	if flags.Has(http2.FlagHeadersPadded) {
		if len(payload) == 0 {
			return http2.ConnectionError(http2.ErrCodeProtocol)
		}
		padding, payload = int(payload[0]), payload[1:]
	}
	if flags.Has(http2.FlagHeadersPriority) {
		if len(payload) < 5 {
			return http2.ConnectionError(http2.ErrCodeProtocol)
		}
		payload = payload[5:]
	}
	if padding > len(payload) {
		return http2.ConnectionError(http2.ErrCodeProtocol)
	}
	payload = payload[:len(payload)-padding]
	c.fields = h2Fields{size: -1, limit: c.t.cfg.MaxResponseHeaderBytes}
	if s != nil {
		c.fields.header, c.fields.limit = make(http.Header, 8), s.limit
	}
	if !flags.Has(http2.FlagHeadersEndHeaders) {
		c.headers = append(c.headers[:0], payload...)
		if _, err := c.reader.Discard(size); err != nil {
			return err
		}
		if err := c.readContinuations(id); err != nil {
			return err
		}
		payload, size = c.headers, 0
	}
	if _, err := c.decoder.Write(payload); err != nil {
		return http2.ConnectionError(http2.ErrCodeCompression)
	}
	if err := c.decoder.Close(); err != nil {
		return http2.ConnectionError(http2.ErrCodeCompression)
	}
	if _, err := c.reader.Discard(size); err != nil {
		return err
	}
	if s == nil {
		return nil
	}
	end := flags.Has(http2.FlagHeadersEndStream)
	f := &c.fields
	s.limit = f.limit
	switch {
	case f.tooLarge:
		c.finish(s, errHeaderLimit, http2.ErrCodeCancel)
	case s.resp != nil:
		if !end || f.status != 0 || f.invalid {
			c.finish(s, http2.StreamError{StreamID: id, Code: http2.ErrCodeProtocol}, http2.ErrCodeProtocol)
			return nil
		}
		c.mu.Lock()
		if c.streams[id] == s && len(f.header) > 0 {
			if s.resp.Trailer == nil {
				s.resp.Trailer = make(http.Header, len(f.header))
			}
			maps.Copy(s.resp.Trailer, f.header)
		}
		c.mu.Unlock()
		c.end(s)
	case f.invalid || f.status < 100 || f.status == http.StatusSwitchingProtocols || (f.status < 200 && end):
		c.finish(s, http2.StreamError{StreamID: id, Code: http2.ErrCodeProtocol}, http2.ErrCodeProtocol)
	case f.status < 200: // The final response follows.
	default:
		resp := &http.Response{
			Status: strconv.Itoa(f.status) + " " + http.StatusText(f.status), StatusCode: f.status,
			Proto: "HTTP/2.0", ProtoMajor: 2, Header: f.header, ContentLength: f.size, Request: s.req, Body: http.NoBody,
		}
		resp.TLS = c.tls
		if end && f.size < 0 && !s.bodiless {
			resp.ContentLength = 0
		}
		s.bodiless = s.bodiless || f.status == http.StatusNotModified || f.status == http.StatusNoContent
		for _, names := range resp.Header["Trailer"] {
			for name := range strings.SplitSeq(names, ",") {
				if resp.Trailer == nil {
					resp.Trailer = make(http.Header)
				}
				resp.Trailer[http.CanonicalHeaderKey(strings.TrimSpace(name))] = nil
			}
		}
		delete(resp.Header, "Trailer")
		s.length = resp.ContentLength
		c.mu.Lock()
		if c.streams[id] != s {
			c.mu.Unlock()
			return nil // The caller has left.
		}
		s.resp = resp
		c.mu.Unlock()
		if end {
			c.end(s)
		}
	}
	return nil
}

func (c *h2Conn) readContinuations(id uint32) error {
	for {
		head, err := c.reader.Peek(h2FrameHeader)
		if err != nil {
			return err
		}
		size := int(head[0])<<16 | int(head[1])<<8 | int(head[2])
		flags := http2.Flags(head[4])
		if http2.FrameType(head[3]) != http2.FrameContinuation || binary.BigEndian.Uint32(head[5:])&(1<<31-1) != id || size > h2MaxFrameSize ||
			(size == 0 && !flags.Has(http2.FlagContinuationEndHeaders)) {
			return http2.ConnectionError(http2.ErrCodeProtocol)
		}
		if int64(len(c.headers)+size) > c.t.cfg.MaxResponseHeaderBytes {
			return errHeaderLimit
		}
		_, _ = c.reader.Discard(h2FrameHeader)
		n := len(c.headers)
		c.headers = slices.Grow(c.headers, size)[:n+size]
		if _, err := io.ReadFull(c.reader, c.headers[n:]); err != nil {
			return err
		}
		if flags.Has(http2.FlagContinuationEndHeaders) {
			return nil
		}
	}
}

func (c *h2Conn) field(field hpack.HeaderField) {
	f := &c.fields
	if f.limit -= int64(field.Size()); f.limit < 0 {
		f.tooLarge = true
	}
	if f.header == nil || f.tooLarge {
		return
	}
	if strings.HasPrefix(field.Name, ":") {
		status, err := strconv.Atoi(field.Value)
		if field.Name != ":status" || f.status != 0 || f.regular || err != nil || len(field.Value) != 3 {
			f.invalid = true
			return
		}
		f.status = status
		return
	}
	f.regular = true
	if field.Name != strings.ToLower(field.Name) || !httpguts.ValidHeaderFieldName(field.Name) || !httpguts.ValidHeaderFieldValue(field.Value) {
		f.invalid = true
		return
	}
	if field.Name == "content-length" {
		size, err := strconv.ParseUint(field.Value, 10, 63)
		if err != nil || (f.size >= 0 && f.size != int64(size)) {
			f.invalid = true
			return
		}
		f.size = int64(size)
	}
	name := http.CanonicalHeaderKey(field.Name)
	f.header[name] = append(f.header[name], field.Value)
}

func (c *h2Conn) readSettings(payload []byte, flags http2.Flags, id uint32) error {
	if id != 0 || len(payload)%6 != 0 || (flags.Has(http2.FlagSettingsAck) && len(payload) > 0) {
		return http2.ConnectionError(http2.ErrCodeProtocol)
	}
	if flags.Has(http2.FlagSettingsAck) {
		return nil
	}
	c.mu.Lock()
	for ; len(payload) > 0; payload = payload[6:] {
		value := binary.BigEndian.Uint32(payload[2:])
		switch http2.SettingID(binary.BigEndian.Uint16(payload)) {
		case http2.SettingHeaderTableSize:
			c.encoder.SetMaxDynamicTableSizeLimit(value)
			c.encoder.SetMaxDynamicTableSize(min(value, 4096))
		case http2.SettingMaxConcurrentStreams:
			c.peer.maxStreams = value
		case http2.SettingInitialWindowSize:
			if value > 1<<31-1 {
				c.mu.Unlock()
				return http2.ConnectionError(http2.ErrCodeFlowControl)
			}
			for _, s := range c.streams {
				if s.window += int64(value) - c.peer.window; s.window > 1<<31-1 {
					c.mu.Unlock()
					return http2.ConnectionError(http2.ErrCodeFlowControl)
				}
			}
			c.peer.window = int64(value)
		case http2.SettingMaxFrameSize:
			if value < 16<<10 || value > 1<<24-1 {
				c.mu.Unlock()
				return http2.ConnectionError(http2.ErrCodeProtocol)
			}
			c.peer.maxFrame = value
		case http2.SettingMaxHeaderListSize:
			c.peer.maxHeaderList = value
		}
	}
	err := c.reply(appendH2Header(nil, 0, http2.FrameSettings, http2.FlagSettingsAck, 0))
	c.sendUnsent()
	c.mu.Unlock()
	c.t.notifyHTTP2(c.key)
	return err
}

// reply must be called with c.mu.
func (c *h2Conn) reply(frames []byte) error {
	if c.replies += len(frames); c.replies > h2MaxReplies {
		return http2.ConnectionError(http2.ErrCodeEnhanceYourCalm)
	}
	c.queue(append(c.queued, frames...))
	return nil
}

// sendUnsent must be called with c.mu.
func (c *h2Conn) sendUnsent() {
	for _, s := range c.streams {
		if c.window <= 0 {
			return
		}
		if !s.sent {
			c.queue(c.appendBody(c.queued, s))
		}
	}
}

func (c *h2Conn) readWindowUpdate(payload []byte, id uint32) error {
	if len(payload) != 4 {
		return http2.ConnectionError(http2.ErrCodeFrameSize)
	}
	add := int64(binary.BigEndian.Uint32(payload) & (1<<31 - 1))
	if add == 0 {
		return http2.ConnectionError(http2.ErrCodeProtocol)
	}
	if id == 0 {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.window += add; c.window > 1<<31-1 {
			return http2.ConnectionError(http2.ErrCodeFlowControl)
		}
		c.sendUnsent()
		return nil
	}
	s, err := c.stream(id)
	if s == nil || err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s.window += add; s.window > 1<<31-1 {
		return http2.ConnectionError(http2.ErrCodeFlowControl)
	}
	if !s.sent {
		c.queue(c.appendBody(c.queued, s))
	}
	return nil
}

func (c *h2Conn) readPing(payload []byte, flags http2.Flags, id uint32) error {
	if len(payload) != 8 || id != 0 {
		return http2.ConnectionError(http2.ErrCodeProtocol)
	}
	if flags.Has(http2.FlagPingAck) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reply(append(appendH2Header(nil, 8, http2.FramePing, http2.FlagPingAck, 0), payload...))
}

func (c *h2Conn) readGoAway(payload []byte, id uint32) error {
	if len(payload) < 8 || id != 0 {
		return http2.ConnectionError(http2.ErrCodeProtocol)
	}
	last := binary.BigEndian.Uint32(payload) & (1<<31 - 1)
	c.mu.Lock()
	c.closing = true
	var unsent []*h2Stream
	for id, s := range c.streams {
		if id > last && s.resp == nil {
			unsent = append(unsent, s)
		}
	}
	for _, s := range unsent {
		c.remove(s)
		s.err = errH2Unsent
	}
	idle := len(c.streams)+c.reserved == 0
	c.mu.Unlock()
	c.t.removeHTTP2(c)
	for _, s := range unsent {
		s.done <- struct{}{}
	}
	if idle {
		return errH2Unsent
	}
	return nil
}

func (c *h2Conn) readReset(payload []byte, id uint32) error {
	if len(payload) != 4 {
		return http2.ConnectionError(http2.ErrCodeFrameSize)
	}
	s, err := c.stream(id)
	if s == nil || err != nil {
		return err
	}
	code := http2.ErrCode(binary.BigEndian.Uint32(payload))
	err = http2.StreamError{StreamID: id, Code: code}
	if code == http2.ErrCodeRefusedStream && s.resp == nil {
		err = errH2Unsent
	}
	c.mu.Lock()
	s.sent = true // The stream is closed, so it needs no reset.
	c.mu.Unlock()
	c.finish(s, err, http2.ErrCodeNo)
	return nil
}

func appendH2Header(b []byte, size int, kind http2.FrameType, flags http2.Flags, id uint32) []byte {
	return append(b, byte(size>>16), byte(size>>8), byte(size), byte(kind), byte(flags), byte(id>>24), byte(id>>16), byte(id>>8), byte(id))
}

func appendH2Setting(b []byte, id http2.SettingID, value uint32) []byte {
	return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint16(b, uint16(id)), value)
}

func appendH2WindowUpdate(b []byte, id, add uint32) []byte {
	return binary.BigEndian.AppendUint32(appendH2Header(b, 4, http2.FrameWindowUpdate, 0, id), add)
}

func appendH2Reset(b []byte, id uint32, code http2.ErrCode) []byte {
	return binary.BigEndian.AppendUint32(appendH2Header(b, 4, http2.FrameRSTStream, 0, id), uint32(code))
}
