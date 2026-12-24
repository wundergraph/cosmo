package http1

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpguts"
)

// Response buffers small writes until the handler returns. A larger write
// can travel with the headers in one writev without retaining the caller's data.
type Response struct {
	// OnWriteError, if set after Reset, runs when a write to the connection fails.
	// Like net/http, the listener cancels the request then, even if the peer is still connected.
	OnWriteError                            func()
	stopping                                context.Context
	onHijack                                func() error
	parts                                   [3][]byte
	buffers                                 net.Buffers
	conn                                    net.Conn
	reader                                  *bufio.Reader
	header                                  http.Header
	wire                                    *bytes.Buffer
	body                                    []byte
	trailers                                map[string]bool
	length, written                         int64
	committed, sent, exceeded, autoLength   bool
	head, noBody, sniff                     bool
	chunked, identity, closeAfter, hijacked bool
	err                                     error
}

// Reset starts the next response on the connection.
func (w *Response) Reset(c net.Conn, reader *bufio.Reader, r *http.Request, stopping context.Context, onHijack func() error) {
	if w.wire == nil {
		w.wire = new(bytes.Buffer)
	}
	w.wire.Reset()
	*w = Response{
		conn: c, reader: reader, header: make(http.Header),
		stopping: stopping, onHijack: onHijack,
		wire: w.wire, body: w.body[:0], length: -1,
		head: r.Method == http.MethodHead, closeAfter: r.Close,
	}
}

func (w *Response) Header() http.Header { return w.header }

func (w *Response) WriteHeader(code int) {
	if w.committed || w.err != nil {
		return
	}
	if code < 100 || code > 999 {
		panic(fmt.Sprintf("invalid WriteHeader code %v", code))
	}
	w.wire.WriteString("HTTP/1.1 ")
	w.number(int64(code), 10)
	w.wire.WriteByte(' ')
	if text := http.StatusText(code); text != "" {
		w.wire.WriteString(text)
	} else {
		w.wire.WriteString("status code ")
		w.number(int64(code), 10)
	}
	w.wire.WriteString("\r\n")
	h := w.header
	if code < 200 && code != http.StatusSwitchingProtocols {
		// bytes.Buffer writes always succeed.
		_ = h.WriteSubset(w.wire, map[string]bool{"Content-Length": true, "Transfer-Encoding": true})
		w.wire.WriteString("\r\n")
		_, w.err = w.conn.Write(w.wire.Bytes())
		w.wire.Reset()
		w.reportWriteError()
		return
	}

	w.committed = true
	w.noBody = code < 200 || code == http.StatusNoContent || code == http.StatusNotModified
	if code == http.StatusNotModified {
		h.Del("Content-Type")
	}
	for _, names := range h["Trailer"] {
		for name := range strings.SplitSeq(names, ",") {
			key := http.CanonicalHeaderKey(strings.TrimSpace(name))
			if httpguts.ValidHeaderFieldName(key) && httpguts.ValidTrailerHeader(key) {
				if w.trailers == nil {
					w.trailers = make(map[string]bool)
				}
				w.trailers[key] = true
			}
		}
	}
	te := h.Get("Transfer-Encoding")
	w.autoLength = te == "" && len(h["Trailer"]) == 0
	if len(h["Content-Length"]) == 1 && !w.noBody {
		if length, err := strconv.ParseUint(h.Get("Content-Length"), 10, 63); err == nil {
			w.length = int64(length)
		}
	}
	// A non-identity coding overrides the length on the wire. Write still
	// enforces the length the handler declared.
	encoded := te != "" && te != "identity"
	if w.length < 0 || encoded {
		h.Del("Content-Length")
	}
	w.chunked = encoded && !w.head && !w.noBody
	if !w.chunked || te == "chunked" {
		h.Del("Transfer-Encoding")
	}
	w.identity = te == "identity" && !w.head && !w.noBody && w.length < 0
	if code == http.StatusSwitchingProtocols {
		w.closeAfter = true
	} else if w.closeAfter || w.identity || (w.stopping != nil && w.stopping.Err() != nil) {
		w.closeAfter = true
		h.Set("Connection", "close")
	}
	w.closeAfter = w.closeAfter || httpguts.HeaderValuesContainsToken(h["Connection"], "close")
	_, hasType := h["Content-Type"]
	w.sniff = !hasType && h.Get("Content-Encoding") == "" && te == ""
	// Serialize now so later mutations of Header do not affect committed fields.
	_ = h.WriteSubset(w.wire, w.trailers)
	if _, ok := h["Date"]; !ok {
		w.wire.WriteString("Date: ")
		w.wire.WriteString(httpDateAt(time.Now()))
		w.wire.WriteString("\r\n")
	}
}

// Publish the second and its formatted value together so readers cannot
// observe different updates at a second boundary.
var cachedDate atomic.Pointer[dateEntry]

type dateEntry struct {
	second int64
	value  string
}

func httpDateAt(now time.Time) string {
	second := now.Unix()
	if entry := cachedDate.Load(); entry != nil && entry.second == second {
		return entry.value
	}
	value := now.UTC().Format(http.TimeFormat)
	cachedDate.Store(&dateEntry{second: second, value: value})
	return value
}

func (w *Response) number(n int64, base int) {
	w.wire.Write(strconv.AppendInt(w.wire.AvailableBuffer(), n, base))
}

func (w *Response) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.err != nil {
		return 0, w.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if w.noBody {
		return 0, http.ErrBodyNotAllowed
	}
	if w.length >= 0 && (w.exceeded || int64(len(p)) > w.length-w.written) {
		w.exceeded = true
		return 0, http.ErrContentLength
	}
	w.written += int64(len(p))
	if !w.sent && len(w.body)+len(p) <= 2048 {
		w.body = append(w.body, p...)
		return len(p), nil
	}
	if err := w.send(p, false); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *Response) finishHeader(p []byte, final bool) {
	if w.sniff && w.written > 0 {
		sample := p
		if len(w.body) > 0 {
			// The type depends on the start of the body, not on how it was split into writes.
			sample = append(w.body, p[:min(len(p), 512)]...)
		}
		w.wire.WriteString("Content-Type: ")
		w.wire.WriteString(http.DetectContentType(sample))
		w.wire.WriteString("\r\n")
	}
	if w.length < 0 && !w.noBody && w.autoLength && final {
		if !w.head || w.written > 0 {
			w.wire.WriteString("Content-Length: ")
			w.number(w.written, 10)
			w.wire.WriteString("\r\n")
		}
	} else if (w.length < 0 || w.chunked) && !w.noBody && !w.identity && !w.head {
		w.chunked = true
		w.wire.WriteString("Transfer-Encoding: chunked\r\n")
	}
	w.wire.WriteString("\r\n")
	w.sent = true
}

func (w *Response) finalTrailers() http.Header {
	var trailers http.Header
	for key, values := range w.header {
		name, ok := strings.CutPrefix(key, http.TrailerPrefix)
		if ok && httpguts.ValidHeaderFieldName(name) && httpguts.ValidTrailerHeader(name) {
			if trailers == nil {
				trailers = make(http.Header)
			}
			name = http.CanonicalHeaderKey(name)
			trailers[name] = append(trailers[name], values...)
		}
	}
	for name := range w.trailers {
		for _, value := range w.header[name] {
			if trailers == nil {
				trailers = make(http.Header)
			}
			trailers.Add(name, value)
		}
	}
	return trailers
}

var crlf = []byte("\r\n")

func (w *Response) send(p []byte, final bool) error {
	w.WriteHeader(http.StatusOK)
	if w.err != nil {
		return w.err
	}
	var trailers http.Header
	if final && (w.chunked || w.length < 0) {
		trailers = w.finalTrailers()
		w.autoLength = w.autoLength && len(trailers) == 0
	}
	if !w.sent {
		w.finishHeader(p, final)
	}
	if w.head {
		p = nil
		w.body = w.body[:0]
	}
	size := len(w.body) + len(p)
	chunk := w.chunked && size > 0
	if chunk {
		w.number(int64(size), 16)
		w.wire.WriteString("\r\n")
	}
	w.wire.Write(w.body)
	w.body = w.body[:0]
	if chunk && len(p) == 0 {
		w.wire.WriteString("\r\n")
	}
	if final && w.chunked {
		if len(trailers) == 0 {
			w.wire.WriteString("0\r\n\r\n")
		} else {
			w.wire.WriteString("0\r\n")
			_ = trailers.Write(w.wire)
			w.wire.WriteString("\r\n")
		}
	}
	// Like the standard server's connection buffer, hold small output until the handler returns or flushes.
	if !final && len(p) > 0 && w.wire.Len()+len(p)+len(crlf) <= 4096 {
		w.wire.Write(p)
		if chunk {
			w.wire.Write(crlf)
		}
		return nil
	}
	if len(p) > 0 && w.wire.Len() == 0 {
		_, w.err = w.conn.Write(p)
	} else if len(p) > 0 {
		w.parts[0], w.parts[1] = w.wire.Bytes(), p
		w.buffers = w.parts[:2]
		if chunk {
			w.buffers = append(w.buffers, crlf)
		}
		_, w.err = w.buffers.WriteTo(w.conn)
		clear(w.parts[:])
	} else if w.wire.Len() > 0 {
		_, w.err = w.conn.Write(w.wire.Bytes())
	}
	w.wire.Reset()
	w.reportWriteError()
	return w.err
}

func (w *Response) reportWriteError() {
	if w.err != nil && w.OnWriteError != nil {
		w.OnWriteError()
	}
}

func (w *Response) FlushError() error { return w.send(nil, false) }
func (w *Response) Flush()            { _ = w.FlushError() }

// Finish reports whether the connection can read another request.
func (w *Response) Finish() bool {
	err := w.send(nil, true)
	// Drop header values and oversized output before waiting for a new request.
	// The handler may still have a reference to its header map.
	w.header, w.trailers = nil, nil
	// Buffer growth can double capacity even for output held within 4 KiB.
	if w.wire.Cap() > 16<<10 {
		*w.wire = bytes.Buffer{}
	}
	return err == nil && !w.closeAfter && (w.head || w.length < 0 || (!w.exceeded && w.written == w.length))
}

func (w *Response) SetReadDeadline(t time.Time) error  { return w.conn.SetReadDeadline(t) }
func (w *Response) SetWriteDeadline(t time.Time) error { return w.conn.SetWriteDeadline(t) }

func (w *Response) Hijacked() bool { return w.hijacked }

func (w *Response) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.hijacked {
		return nil, nil, http.ErrHijacked
	}
	if w.committed {
		if err := w.FlushError(); err != nil {
			return nil, nil, err
		}
	}
	if err := w.conn.SetDeadline(time.Time{}); err != nil {
		return nil, nil, err
	}
	if w.reader == nil {
		w.reader = bufio.NewReader(w.conn)
	}
	if w.onHijack != nil {
		if err := w.onHijack(); err != nil {
			return nil, nil, err
		}
	}
	w.hijacked = true
	w.err = http.ErrHijacked
	return w.conn, bufio.NewReadWriter(w.reader, bufio.NewWriter(w.conn)), nil
}
