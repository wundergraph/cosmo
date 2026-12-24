package http1

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type recordingConn struct {
	net.Conn
	wire                        bytes.Buffer
	writes                      int
	err                         error
	readDeadline, writeDeadline time.Time
}

func (c *recordingConn) Write(b []byte) (int, error) {
	c.writes++
	if c.err != nil {
		return 0, c.err
	}
	return c.wire.Write(b)
}

func (c *recordingConn) SetDeadline(t time.Time) error {
	c.readDeadline = t
	c.writeDeadline = t
	return c.err
}

func (c *recordingConn) SetWriteDeadline(t time.Time) error {
	c.writeDeadline = t
	return c.err
}

func (c *recordingConn) SetReadDeadline(t time.Time) error {
	c.readDeadline = t
	return c.err
}

func newWriter(t *testing.T, r *http.Request) (*Response, *recordingConn) {
	t.Helper()
	c := new(recordingConn)
	w := new(Response)
	w.Reset(c, bufio.NewReader(strings.NewReader("pending")), r, nil, nil)
	w.Header()["Date"] = nil
	return w, c
}

func writeBody(t *testing.T, w *Response, body string) {
	t.Helper()
	data := []byte(body)
	n, err := w.Write(data)
	require.NoError(t, err)
	require.Equal(t, len(data), n)
	clear(data)
}

const okLine = "HTTP/1.1 200 OK\r\n"
const textType = "Content-Type: text/plain; charset=utf-8\r\n"
const chunkedHeader = "Transfer-Encoding: chunked\r\n"

func TestResponseSmallWrites(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	w.Header().Set("X-Name", " first\r\nsecond ")
	w.Header().Set("Bad Name", "omitted")
	w.WriteHeader(201)
	w.Header().Set("X-Name", "late")
	w.WriteHeader(400)
	writeBody(t, w, "one")
	writeBody(t, w, "two")
	require.Zero(t, c.writes)
	require.True(t, w.Finish())
	require.Equal(t, 1, c.writes)
	require.Equal(t, "HTTP/1.1 201 Created\r\nX-Name: first  second\r\n"+textType+"Content-Length: 6\r\n\r\nonetwo", c.wire.String())

	c.wire.Reset()
	w.Reset(c, nil, &http.Request{Close: true}, nil, nil)
	before := time.Now().UTC().Truncate(time.Second)
	require.False(t, w.Finish())
	res, err := http.ReadResponse(bufio.NewReader(&c.wire), nil)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	date, err := http.ParseTime(res.Header.Get("Date"))
	require.NoError(t, err)
	require.False(t, date.Before(before))
	require.False(t, date.After(time.Now()))
	require.True(t, res.Close)
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, http.Header{"Date": {date.Format(http.TimeFormat)}, "Content-Length": {"0"}}, res.Header)
}

func TestResponseHeaders(t *testing.T) {
	for _, tc := range []struct {
		name       string
		header     http.Header
		req        http.Request
		body, wire string
		close      bool
	}{
		{"empty head", nil, http.Request{Method: "HEAD"}, "", "", false},
		{"head", nil, http.Request{Method: "HEAD"}, "hello", textType + "Content-Length: 5\r\n", false},
		{"explicit head", http.Header{"Content-Length": {"30"}}, http.Request{Method: "HEAD"}, "", "Content-Length: 30\r\n", false},
		{"close request", http.Header{"Connection": {"keep-alive"}}, http.Request{Close: true}, "", "Connection: close\r\nContent-Length: 0\r\n", true},
		{"close response", http.Header{"Connection": {"CLOSE"}}, http.Request{}, "", "Connection: CLOSE\r\nContent-Length: 0\r\n", true},
		{"date and type", http.Header{"Content-Type": {"application/json"}, "Date": {"Mon, 02 Jan 2006 15:04:05 GMT"}}, http.Request{}, "{}", "Content-Type: application/json\r\nDate: Mon, 02 Jan 2006 15:04:05 GMT\r\nContent-Length: 2\r\n", false},
		{"encoding", http.Header{"Content-Encoding": {"gzip"}}, http.Request{}, "a", "Content-Encoding: gzip\r\nContent-Length: 1\r\n", false},
		{"invalid length", http.Header{"Content-Length": {"-1"}}, http.Request{}, "abc", textType + "Content-Length: 3\r\n", false},
		{"duplicate length", http.Header{"Content-Length": {"1", "2"}}, http.Request{}, "ab", textType + "Content-Length: 2\r\n", false},
		{"identity", http.Header{"Transfer-Encoding": {"identity"}}, http.Request{}, "abc", "Connection: close\r\n", true},
		{"incomplete", http.Header{"Content-Length": {"4"}}, http.Request{}, "abc", "Content-Length: 4\r\n" + textType, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, c := newWriter(t, &tc.req)
			maps.Copy(w.Header(), tc.header)
			writeBody(t, w, tc.body)
			require.Equal(t, !tc.close, w.Finish())
			want := okLine + tc.wire + "\r\n"
			if tc.req.Method != http.MethodHead {
				want += tc.body
			}
			require.Equal(t, want, c.wire.String())
		})
	}
}

func TestResponseStatus(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	for _, code := range []int{99, 1000} {
		require.PanicsWithValue(t, "invalid WriteHeader code "+strconv.Itoa(code), func() { w.WriteHeader(code) })
	}
	w.Header().Set("Content-Length", "1")
	w.Header().Set("Link", "</app>")
	w.WriteHeader(http.StatusEarlyHints)
	require.Equal(t, "HTTP/1.1 103 Early Hints\r\nLink: </app>\r\n\r\n", c.wire.String())
	c.wire.Reset()
	w.Header().Del("Link")
	w.WriteHeader(599)
	writeBody(t, w, "a")
	n, err := w.Write([]byte("b"))
	require.Zero(t, n)
	require.ErrorIs(t, err, http.ErrContentLength)
	require.False(t, w.Finish())
	require.Equal(t, "HTTP/1.1 599 status code 599\r\nContent-Length: 1\r\n"+textType+"\r\na", c.wire.String())
	for _, code := range []int{101, 204, 304} {
		w, c := newWriter(t, &http.Request{})
		w.Header().Set("Content-Length", "2")
		w.Header().Set("Transfer-Encoding", "chunked")
		w.Header().Set("Content-Type", "text/xml")
		w.WriteHeader(code)
		n, err := w.Write([]byte("x"))
		require.Zero(t, n)
		require.ErrorIs(t, err, http.ErrBodyNotAllowed)
		require.Equal(t, code != http.StatusSwitchingProtocols, w.Finish())
		want := "HTTP/1.1 " + strconv.Itoa(code) + " " + http.StatusText(code) + "\r\n"
		if code != 304 {
			want += "Content-Type: text/xml\r\n"
		}
		require.Equal(t, want+"\r\n", c.wire.String())
	}
}

func TestResponseSniffsTheTypeAcrossWrites(t *testing.T) {
	rest := "html>" + strings.Repeat("a", 2048)
	w, c := newWriter(t, &http.Request{})
	writeBody(t, w, "<")
	writeBody(t, w, rest)
	require.True(t, w.Finish())
	require.Equal(t, okLine+"Content-Type: text/html; charset=utf-8\r\n"+chunkedHeader+"\r\n806\r\n<"+rest+"\r\n0\r\n\r\n", c.wire.String())
}

func TestResponseStreams(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	w.Header().Set("Trailer", "X-One, X-Two")
	w.Header().Set("X-One", "early")
	writeBody(t, w, "ab")
	w.Flush()
	prefix := okLine + "Trailer: X-One, X-Two\r\n" + textType + chunkedHeader + "\r\n2\r\nab\r\n"
	require.Equal(t, prefix, c.wire.String())
	require.NoError(t, http.NewResponseController(w).Flush())
	writeBody(t, w, "")
	writeBody(t, w, "cd")
	w.Header().Set("X-One", "1")
	w.Header().Set("X-Two", "2")
	require.True(t, w.Finish())
	require.Equal(t, prefix+"2\r\ncd\r\n0\r\nX-One: 1\r\nX-Two: 2\r\n\r\n", c.wire.String())

	w, c = newWriter(t, &http.Request{})
	w.Header().Set("Content-Length", "5")
	writeBody(t, w, "12")
	w.Flush()
	require.Equal(t, okLine+"Content-Length: 5\r\n"+textType+"\r\n12", c.wire.String())
	writeBody(t, w, "345")
	require.Equal(t, 1, c.writes)
	require.True(t, w.Finish())
	require.Equal(t, okLine+"Content-Length: 5\r\n"+textType+"\r\n12345", c.wire.String())
	require.Equal(t, 2, c.writes)
}

func TestResponseLargeWrites(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	const size = 96 * 1024
	large := strings.Repeat("x", size)
	w.Header().Set("Content-Length", strconv.Itoa(size))
	writeBody(t, w, large)
	require.Zero(t, w.parts)
	require.Equal(t, okLine+"Content-Length: 98304\r\n"+textType+"\r\n"+large, c.wire.String())
	require.Equal(t, 2, c.writes)
	require.Empty(t, w.body)
	require.True(t, w.Finish())

	w, c = newWriter(t, &http.Request{})
	writeBody(t, w, "a")
	writeBody(t, w, large)
	require.Zero(t, w.parts)
	want := okLine + textType + chunkedHeader + "\r\n18001\r\na" + large + "\r\n"
	require.Equal(t, want, c.wire.String())
	require.Equal(t, 3, c.writes)
	require.True(t, w.Finish())
	require.Equal(t, want+"0\r\n\r\n", c.wire.String())

	w, c = newWriter(t, &http.Request{})
	writeBody(t, w, strings.Repeat("a", 2048))
	require.Zero(t, c.writes)
	writeBody(t, w, "b")
	require.Zero(t, c.writes)
	require.True(t, w.Finish())
	require.Equal(t, okLine+textType+chunkedHeader+"\r\n801\r\n"+strings.Repeat("a", 2048)+"b\r\n0\r\n\r\n", c.wire.String())
	require.Equal(t, 1, c.writes)

	w, c = newWriter(t, &http.Request{})
	writeBody(t, w, strings.Repeat("a", 2049))
	require.Zero(t, c.writes)
	w.Flush()
	require.Equal(t, okLine+textType+chunkedHeader+"\r\n801\r\n"+strings.Repeat("a", 2049)+"\r\n", c.wire.String())
	require.Equal(t, 1, c.writes)
	require.True(t, w.Finish())

	w, c = newWriter(t, &http.Request{})
	w.Header().Set("Content-Length", "5000")
	w.Flush()
	body := strings.Repeat("c", 5000)
	writeBody(t, w, body)
	require.Equal(t, 2, c.writes)
	require.Equal(t, okLine+"Content-Length: 5000\r\n\r\n"+body, c.wire.String())
	require.True(t, w.Finish())
}

func TestResponseWriteFailure(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	c.err = io.ErrClosedPipe
	n, err := w.Write(make([]byte, 4097))
	require.Zero(t, n)
	require.ErrorIs(t, err, c.err)
	require.Zero(t, w.parts)
	c.err = nil
	require.ErrorIs(t, w.FlushError(), io.ErrClosedPipe)
	n, err = w.Write([]byte{1})
	require.Zero(t, n)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.False(t, w.Finish())
	require.Zero(t, c.wire.Len())

	w, c = newWriter(t, &http.Request{})
	c.err = io.ErrClosedPipe
	w.WriteHeader(http.StatusContinue)
	require.ErrorIs(t, w.FlushError(), io.ErrClosedPipe)
	require.False(t, w.Finish())
	require.Equal(t, 1, c.writes)
}

func TestResponseHijackAndDeadlines(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	rc := http.NewResponseController(w)
	read, write := time.Unix(5, 0), time.Unix(7, 0)
	require.NoError(t, rc.SetReadDeadline(read))
	require.NoError(t, rc.SetWriteDeadline(write))
	require.Equal(t, read, c.readDeadline)
	require.Equal(t, write, c.writeDeadline)
	c.err = errors.New("deadline")
	conn, rw, err := rc.Hijack()
	require.Nil(t, conn)
	require.Nil(t, rw)
	require.ErrorIs(t, err, c.err)
	require.False(t, w.Hijacked())
	c.err = nil
	require.NoError(t, c.SetDeadline(read))
	conn, rw, err = rc.Hijack()
	require.NoError(t, err)
	require.Same(t, c, conn)
	require.True(t, w.Hijacked())
	require.Zero(t, c.readDeadline)
	require.Zero(t, c.writeDeadline)
	data, err := io.ReadAll(rw.Reader)
	require.NoError(t, err)
	require.Equal(t, "pending", string(data))
	_, err = rw.WriteString("response")
	require.NoError(t, err)
	require.NoError(t, rw.Flush())
	require.Equal(t, "response", c.wire.String())
	_, _, err = rc.Hijack()
	require.ErrorIs(t, err, http.ErrHijacked)
	require.ErrorIs(t, w.FlushError(), http.ErrHijacked)
	require.False(t, w.Finish())
}

// Compare both the wire bytes and reuse decision. A pipelined 204 can only
// appear when the first response left the connection reusable.
func TestResponseMatchesHTTPServer(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		code         int
		header       http.Header
		writes       []string
	}{
		{"HEAD with a declared trailer", "HEAD", 200, http.Header{"Trailer": {"X-One"}}, []string{"abc"}},
		{"HEAD with an overlong write", "HEAD", 200, http.Header{"Content-Length": {"2"}}, []string{"abc", "a"}},
		{"HEAD with identity encoding", "HEAD", 200, http.Header{"Transfer-Encoding": {"identity"}}, []string{"abc"}},
		{"HEAD with chunked encoding", "HEAD", 200, http.Header{"Transfer-Encoding": {"chunked"}}, []string{"abc"}},
		{"no content with identity encoding", "GET", 204, http.Header{"Transfer-Encoding": {"identity"}}, nil},
		{"not modified with identity encoding", "GET", 304, http.Header{"Transfer-Encoding": {"identity"}}, nil},
		{"explicit length with identity encoding", "GET", 200, http.Header{"Content-Length": {"3"}, "Transfer-Encoding": {"identity"}}, []string{"abc"}},
		{"explicit length with chunked encoding", "GET", 200, http.Header{"Content-Length": {"3"}, "Transfer-Encoding": {"chunked"}}, []string{"abc"}},
		{"explicit length with a declared trailer", "GET", 200, http.Header{"Content-Length": {"3"}, "Trailer": {"X-One"}}, []string{"abc"}},
		{"gzip transfer coding before chunked encoding", "GET", 200, http.Header{"Transfer-Encoding": {"gzip"}}, []string{"abc"}},
		{"prefixed trailer before a write", "GET", 200, http.Header{http.TrailerPrefix + "X-One": {"ok"}}, []string{"abc"}},
		{"smaller write after overflow", "GET", 200, http.Header{"Content-Length": {"4"}}, []string{"a", "bcde", "xyz"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				n   int
				err error
			}
			respond := func(w http.ResponseWriter) []result {
				w.Header()["Date"] = nil
				maps.Copy(w.Header(), tc.header)
				w.WriteHeader(tc.code)
				var results []result
				for _, body := range tc.writes {
					n, err := w.Write([]byte(body))
					results = append(results, result{n, err})
				}
				if tc.method != http.MethodHead {
					w.Header().Set("X-One", "late")
				}
				return results
			}
			results := make(chan []result, 1)
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/next" {
					w.Header()["Date"] = nil
					w.WriteHeader(204)
					return
				}
				results <- respond(w)
			}))
			s.Config.ErrorLog = log.New(io.Discard, "", 0)
			s.Start()
			defer s.Close()
			conn, err := net.DialTimeout("tcp", s.Listener.Addr().String(), time.Second)
			require.NoError(t, err)
			defer conn.Close()
			require.NoError(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
			_, err = io.WriteString(conn, tc.method+" / HTTP/1.1\r\nHost: test\r\n\r\nGET /next HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n")
			require.NoError(t, err)
			want, err := io.ReadAll(conn)
			require.NoError(t, err)

			w, c := newWriter(t, &http.Request{Method: tc.method})
			require.Equal(t, <-results, respond(w))
			if w.Finish() {
				w.Reset(c, nil, &http.Request{Close: true}, nil, nil)
				w.Header()["Date"] = nil
				w.WriteHeader(204)
				require.False(t, w.Finish())
			}
			require.Equal(t, string(want), c.wire.String())
		})
	}
}

func TestResponseOverflowLeavesAnIncompleteBody(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	w.Header().Set("Content-Length", "4")
	writeBody(t, w, "a")
	for _, data := range []string{"bcde", "xyz", "x"} {
		n, err := w.Write([]byte(data))
		require.Zero(t, n)
		require.ErrorIs(t, err, http.ErrContentLength)
	}
	writeBody(t, w, "")
	require.False(t, w.Finish())
	res, err := http.ReadResponse(bufio.NewReader(&c.wire), nil)
	require.NoError(t, err)
	b, err := io.ReadAll(res.Body)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, "a", string(b))
	require.NoError(t, res.Body.Close())
}

func TestResponseHeadFlush(t *testing.T) {
	w, c := newWriter(t, &http.Request{Method: "HEAD"})
	writeBody(t, w, "abc")
	w.Flush()
	require.Equal(t, okLine+textType+"\r\n", c.wire.String())
	writeBody(t, w, "def")
	require.True(t, w.Finish())
	require.Equal(t, 1, c.writes)
	require.Equal(t, okLine+textType+"\r\n", c.wire.String())
}

func TestResponseTrailerValues(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	w.Header().Set("Trailer", "X-One, Content-Length")
	w.Header().Set("X-One", "early")
	writeBody(t, w, "abc")
	require.Equal(t, "early", w.Header().Get("X-One"))
	w.Header().Set(http.TrailerPrefix+"x-two", "late")
	w.Header().Set(http.TrailerPrefix+"Content-Length", "10")
	require.True(t, w.Finish())
	require.Equal(t, okLine+"Trailer: X-One, Content-Length\r\n"+textType+chunkedHeader+"\r\n3\r\nabc\r\n0\r\nX-One: early\r\nX-Two: late\r\n\r\n", c.wire.String())

	for _, tc := range []struct {
		name  string
		flush bool
	}{
		{"prefixed trailer after a buffered write", false},
		{"prefixed trailer after a flush", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, c := newWriter(t, &http.Request{})
			writeBody(t, w, "a")
			if tc.flush {
				w.Flush()
			}
			w.Header()[http.TrailerPrefix+"X-Result"] = []string{"one", "two"}
			require.True(t, w.Finish())
			require.Equal(t, okLine+textType+chunkedHeader+"\r\n1\r\na\r\n0\r\nX-Result: one\r\nX-Result: two\r\n\r\n", c.wire.String())
		})
	}
}

func TestResponseResetReusesBuffers(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	w.Header().Set("Trailer", "X-One")
	writeBody(t, w, strings.Repeat("x", 256))
	w.Flush()
	w.Header().Set("X-One", "value")
	require.True(t, w.Finish())
	body, wire := w.body[:cap(w.body)], w.wire.AvailableBuffer()[:w.wire.Cap()]
	for _, tc := range []struct{ length, data, expected string }{
		{"2", "ab", "Content-Length: 2\r\n" + textType},
		{"", "next", textType + "Content-Length: 4\r\n"},
	} {
		c.wire.Reset()
		w.Reset(c, nil, &http.Request{}, nil, nil)
		w.Header()["Date"] = nil
		if tc.length != "" {
			w.Header().Set("Content-Length", tc.length)
		}
		writeBody(t, w, tc.data)
		require.Empty(t, c.wire.String())
		require.Same(t, &body[0], &w.body[0])
		require.Equal(t, len(body), cap(w.body))
		require.True(t, w.Finish())
		require.Same(t, &wire[0], &w.wire.AvailableBuffer()[:1][0])
		require.Equal(t, len(wire), w.wire.Cap())
		require.Equal(t, okLine+tc.expected+"\r\n"+tc.data, c.wire.String())
	}
}

func TestResponseLargeTCPWrite(t *testing.T) {
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	defer listener.Close()
	client, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	require.NoError(t, err)
	defer client.Close()
	server, err := listener.AcceptTCP()
	require.NoError(t, err)
	defer server.Close()
	deadline := time.Now().Add(3 * time.Second)
	require.NoError(t, client.SetDeadline(deadline))
	require.NoError(t, server.SetDeadline(deadline))
	var w Response
	w.Reset(server, nil, &http.Request{}, nil, nil)
	w.Header()["Date"] = nil
	payload := strings.Repeat("x", 8192)
	writeBody(t, &w, payload)
	require.Zero(t, w.parts)
	require.True(t, w.Finish())
	require.NoError(t, server.CloseWrite())
	wire, err := io.ReadAll(client)
	require.NoError(t, err)
	require.Equal(t, okLine+textType+chunkedHeader+"\r\n2000\r\n"+payload+"\r\n0\r\n\r\n", string(wire))
}

func TestResponseShutdownAndSwitch(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var w Response
	c := new(recordingConn)
	w.Reset(c, nil, &http.Request{}, ctx, nil)
	w.Header()["Date"] = nil
	stop()
	require.False(t, w.Finish())
	require.Equal(t, okLine+"Connection: close\r\nContent-Length: 0\r\n\r\n", c.wire.String())
	c.wire.Reset()
	w.Reset(c, nil, &http.Request{Close: true}, ctx, nil)
	w.Header()["Date"] = nil
	w.Header().Set("Connection", "Upgrade")
	w.Header().Set("Upgrade", "websocket")
	w.WriteHeader(101)
	require.False(t, w.Finish())
	require.Equal(t, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", c.wire.String())
}

func TestResponseHijackFlushesPendingBytes(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	var calls int
	w.Reset(c, nil, &http.Request{}, nil, func() error { calls++; return nil })
	w.Header()["Date"] = nil
	writeBody(t, w, "abc")
	_, rw, err := w.Hijack()
	require.NoError(t, err)
	require.NotNil(t, rw.Reader)
	require.Equal(t, 1, calls)
	require.Equal(t, okLine+textType+chunkedHeader+"\r\n3\r\nabc\r\n", c.wire.String())
	_, _, err = w.Hijack()
	require.ErrorIs(t, err, http.ErrHijacked)
	require.Equal(t, 1, calls)

	w, c = newWriter(t, &http.Request{})
	w.WriteHeader(101)
	_, _, err = w.Hijack()
	require.NoError(t, err)
	require.Equal(t, "HTTP/1.1 101 Switching Protocols\r\n\r\n", c.wire.String())

	w, c = newWriter(t, &http.Request{})
	w.WriteHeader(200)
	c.err = io.ErrClosedPipe
	_, _, err = w.Hijack()
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Equal(t, 1, c.writes)
	require.False(t, w.Hijacked())
}

func TestResponseHijackRefused(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	w.Reset(c, nil, &http.Request{}, nil, func() error { return io.ErrClosedPipe })
	conn, rw, err := w.Hijack()
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Nil(t, conn)
	require.Nil(t, rw)
	require.False(t, w.Hijacked())
}

func TestResponseReleasesOversizedHeadersBeforeIdle(t *testing.T) {
	w, c := newWriter(t, &http.Request{})
	large := strings.Repeat("x", 64<<10)
	fields := w.Header()
	fields.Set("X-Large", large)
	fields.Set("Trailer", "X-End")
	writeBody(t, w, "one")
	fields.Set("X-End", "done")
	require.True(t, w.Finish())
	require.Equal(t, okLine+"Trailer: X-End\r\nX-Large: "+large+"\r\n"+textType+chunkedHeader+"\r\n3\r\none\r\n0\r\nX-End: done\r\n\r\n", c.wire.String())
	require.Zero(t, w.wire.Cap())
	require.Nil(t, w.header)
	require.Nil(t, w.trailers)

	c.wire.Reset()
	w.Reset(c, nil, &http.Request{}, nil, nil)
	w.Header()["Date"] = nil
	writeBody(t, w, "two")
	require.True(t, w.Finish())
	require.Equal(t, okLine+textType+"Content-Length: 3\r\n\r\ntwo", c.wire.String())
	require.Equal(t, http.Header{
		"Date": nil, "X-Large": {large}, "Trailer": {"X-End"}, "X-End": {"done"},
	}, fields)
}

func TestResponseWireBufferLimit(t *testing.T) {
	for _, tc := range []struct{ capacity, retained int }{
		{16384, 16384},
		{16385, 0},
	} {
		w, c := newWriter(t, &http.Request{})
		w.wire = bytes.NewBuffer(make([]byte, 0, tc.capacity))
		writeBody(t, w, "abc")
		require.True(t, w.Finish())
		require.Equal(t, tc.retained, w.wire.Cap())
		require.Equal(t, okLine+textType+"Content-Length: 3\r\n\r\nabc", c.wire.String())
	}
}

func TestResponseContentLengthHoldLimit(t *testing.T) {
	// The hold check counts two bytes for CRLF even without chunk framing.
	for _, tc := range []struct{ size, writesBeforeFinish int }{
		{4094, 0},
		{4095, 2},
	} {
		w, c := newWriter(t, &http.Request{})
		const header = okLine + "Content-Length: 0000\r\n" + textType + "\r\n"
		body := strings.Repeat("x", tc.size-len(header))
		length := strconv.Itoa(len(body))
		w.Header().Set("Content-Length", length)
		writeBody(t, w, body)
		require.Equal(t, tc.writesBeforeFinish, c.writes)
		require.True(t, w.Finish())
		require.Equal(t, okLine+"Content-Length: "+length+"\r\n"+textType+"\r\n"+body, c.wire.String())
	}
}

func TestResponseChunkedHoldLimit(t *testing.T) {
	// The final empty chunk is appended only when the handler returns.
	for _, tc := range []struct{ size, writesBeforeFinish int }{
		{4096, 0},
		{4097, 3},
	} {
		w, c := newWriter(t, &http.Request{})
		const prefix = okLine + textType + chunkedHeader + "\r\n"
		// Both chunk lengths have three hexadecimal digits.
		body := strings.Repeat("x", tc.size-len(prefix+"000\r\n\r\n"))
		writeBody(t, w, body)
		require.Equal(t, tc.writesBeforeFinish, c.writes)
		require.True(t, w.Finish())
		require.Equal(t, prefix+strconv.FormatInt(int64(len(body)), 16)+"\r\n"+body+"\r\n0\r\n\r\n", c.wire.String())
	}
}

// Reuse the connection, writer and payload across keep-alive responses.
func keepAliveResponse(tb testing.TB, w *Response, size, piece int, fixed bool) func() {
	c := new(recordingConn)
	r := new(http.Request)
	body := bytes.Repeat([]byte("x"), size)
	length := strconv.Itoa(size)
	return func() {
		c.wire.Reset()
		w.Reset(c, nil, r, nil, nil)
		w.Header()["Date"] = nil
		w.Header().Set("Content-Type", "text/plain")
		if fixed {
			w.Header().Set("Content-Length", length)
		}
		for start := 0; start < size; start += piece {
			if _, err := w.Write(body[start:min(start+piece, size)]); err != nil {
				tb.Fatal(err)
			}
		}
		if !w.Finish() {
			tb.Fatal("response closed the connection")
		}
	}
}

func TestResponseKeepsWireBuffer(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size, piece int
		fixed       bool
		allocs      float64
	}{
		{"fixed 2253 bytes in one write", 2253, 2253, true, 4},
		{"fixed 2253 bytes in pieces", 2253, 1024, true, 4},
		{"fixed 4000 bytes in one write", 4000, 4000, true, 4},
		{"fixed 4000 bytes in pieces", 4000, 1024, true, 4},
		{"chunked 2253 bytes in one write", 2253, 2253, false, 3},
		{"chunked 2253 bytes in pieces", 2253, 1024, false, 3},
		{"chunked 3 KiB in one write", 3072, 3072, false, 3},
		{"chunked 3 KiB in pieces", 3072, 1024, false, 3},
		{"chunked 4 KiB in one write", 4096, 4096, false, 3},
		{"chunked 4 KiB in pieces", 4096, 1024, false, 3},
		{"chunked 6 KiB in pieces", 6144, 1024, false, 3},
		{"chunked 12 KiB in pieces", 12288, 1024, false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w Response
			respond := keepAliveResponse(t, &w, tc.size, tc.piece, tc.fixed)
			respond()
			require.Equal(t, !tc.fixed, w.chunked)
			capacity := w.wire.Cap()
			require.Positive(t, capacity)
			require.LessOrEqual(t, capacity, 16<<10)
			// Setting Content-Length allocates one more header value.
			require.Equal(t, tc.allocs, testing.AllocsPerRun(200, respond))
			require.Equal(t, capacity, w.wire.Cap())
		})
	}
}

func BenchmarkResponseMultiWrite(b *testing.B) {
	for _, size := range []int{3, 6, 12} {
		b.Run(strconv.Itoa(size)+"KiB", func(b *testing.B) {
			var w Response
			respond := keepAliveResponse(b, &w, size<<10, 1024, false)
			respond()
			b.ReportAllocs()
			for b.Loop() {
				respond()
			}
			b.ReportMetric(float64(w.wire.Cap()), "wire-B/conn")
		})
	}
}

func BenchmarkResponseIdleStorage(b *testing.B) {
	large := strings.Repeat("x", 64<<10)
	c := new(recordingConn)
	var w Response
	respond := func() {
		c.wire.Reset()
		w.Reset(c, nil, &http.Request{}, nil, nil)
		w.Header()["Date"] = nil
		w.Header().Set("X-Large", large)
		if !w.Finish() {
			b.Fatal("response closed the connection")
		}
	}
	respond()
	b.ReportAllocs()
	for b.Loop() {
		respond()
	}
	b.ReportMetric(float64(w.wire.Cap()), "wire-B/conn")
}

func BenchmarkResponseDate(b *testing.B) {
	var w Response
	r := new(http.Request)
	w.Reset(nil, nil, r, nil, nil)
	w.WriteHeader(http.StatusOK)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		w.Reset(nil, nil, r, nil, nil)
		w.WriteHeader(http.StatusOK)
	}
}

func BenchmarkResponseDateParallel(b *testing.B) {
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		var w Response
		r := new(http.Request)
		for pb.Next() {
			w.Reset(nil, nil, r, nil, nil)
			w.WriteHeader(http.StatusOK)
		}
	})
}

func TestResponseDateCache(t *testing.T) {
	// This test must not run in parallel because it resets the shared date cache.
	previous := cachedDate.Swap(nil)
	t.Cleanup(func() { cachedDate.Store(previous) })

	synctest.Test(t, func(t *testing.T) {
		var w Response
		c := new(recordingConn)
		send := func() string {
			c.wire.Reset()
			w.Reset(c, nil, &http.Request{}, nil, nil)
			require.True(t, w.Finish())
			return c.wire.String()
		}
		first := time.Now()
		want := okLine + "Date: Sat, 01 Jan 2000 00:00:00 GMT\r\nContent-Length: 0\r\n\r\n"
		require.Equal(t, want, send())
		entry := cachedDate.Load()
		require.NotNil(t, entry)
		require.Equal(t, first.Unix(), entry.second)
		require.Equal(t, "Sat, 01 Jan 2000 00:00:00 GMT", entry.value)

		time.Sleep(time.Second - time.Nanosecond)
		require.Equal(t, want, send())
		require.Same(t, entry, cachedDate.Load())
		time.Sleep(time.Nanosecond)
		require.Equal(t, okLine+"Date: Sat, 01 Jan 2000 00:00:01 GMT\r\nContent-Length: 0\r\n\r\n", send())
		next := cachedDate.Load()
		require.NotSame(t, entry, next)
		require.Equal(t, first.Unix()+1, next.second)
		require.Equal(t, "Sat, 01 Jan 2000 00:00:01 GMT", next.value)
		require.Equal(t, "Sat, 01 Jan 2000 00:00:00 GMT", entry.value)
	})
}

func TestHTTPDateConcurrentSeconds(t *testing.T) {
	first := time.Unix(1700000000, 0).In(time.FixedZone("east", 3600))
	times := [2]time.Time{first, first.Add(time.Second)}
	want := [2]string{"Tue, 14 Nov 2023 22:13:20 GMT", "Tue, 14 Nov 2023 22:13:21 GMT"}
	start := make(chan struct{})
	var writers sync.WaitGroup
	for i := range 8 {
		writers.Go(func() {
			<-start
			for j := range 10000 {
				k := (i + j) % 2
				if got := httpDateAt(times[k]); got != want[k] {
					t.Errorf("Date = %q, want %q", got, want[k])
					return
				}
			}
		})
	}
	close(start)
	writers.Wait()
}
