// Package http1 parses complete, buffered HTTP/1.1 requests.
package http1

import (
	"bytes"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// ParseRequest returns the first request and the number of bytes it consumed.
// A nil request leaves the entire input for net/http, including partial bodies
// and requests whose framing or connection semantics need the full server.
// Explicit event streams (Accept or wg_sse) and multipart Accept values
// also use the standard server. A nonpositive limit uses the HTTP default.
func ParseRequest(data []byte, maxHeaderBytes int) (*http.Request, int) {
	if maxHeaderBytes <= 0 {
		maxHeaderBytes = http.DefaultMaxHeaderBytes
	}
	end := bytes.Index(data[:min(len(data), maxHeaderBytes)], []byte("\r\n\r\n"))
	if end < 0 {
		return nil, 0
	}

	// Header strings must survive the next read into data.
	line, fields, _ := strings.Cut(string(data[:end]), "\r\n")
	method, rest, _ := strings.Cut(line, " ")
	target, proto, _ := strings.Cut(rest, " ")
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions:
	default:
		return nil, 0
	}
	if proto != "HTTP/1.1" || !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "%#") {
		return nil, 0
	}
	u, err := url.ParseRequestURI(target)
	if err != nil || (strings.Contains(u.RawQuery, "wg_sse") && u.Query().Has("wg_sse")) {
		return nil, 0
	}

	r := &http.Request{
		Method: method, URL: u, RequestURI: target,
		Proto: proto, ProtoMajor: 1, ProtoMinor: 1,
		Header: make(http.Header), Body: http.NoBody,
	}
	// Host lives on Request. Reserve one slot for each remaining field and
	// cap each slice so appends cannot overwrite its neighbor.
	values := make([]string, strings.Count(fields, "\r\n"))
	for field := range strings.SplitSeq(fields, "\r\n") {
		name, value, ok := strings.Cut(field, ":")
		if !ok || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return nil, 0
		}
		key := textproto.CanonicalMIMEHeaderKey(name)
		value = strings.Trim(value, " \t")
		switch key {
		case "Host":
			if r.Host != "" || value == "" || !httpguts.ValidHostHeader(value) {
				return nil, 0
			}
			r.Host = value
			continue
		case "Content-Length":
			n, err := strconv.ParseUint(value, 10, 63)
			if err != nil || r.Header[key] != nil || n > uint64(len(data)-end-4) {
				return nil, 0
			}
			r.ContentLength = int64(n)
		case "Transfer-Encoding", "Trailer", "Expect", "Upgrade", "Pragma":
			return nil, 0
		case "Accept":
			accept := strings.ToLower(value)
			if strings.Contains(accept, "text/event-stream") || strings.Contains(accept, "multipart/") {
				return nil, 0
			}
		}

		if existing := r.Header[key]; existing != nil {
			r.Header[key] = append(existing, value)
		} else if len(values) == 0 {
			return nil, 0 // No room left for the required Host field.
		} else {
			values[0] = value
			r.Header[key] = values[:1:1]
			values = values[1:]
		}
	}

	connection := r.Header["Connection"]
	if r.Host == "" || httpguts.HeaderValuesContainsToken(connection, "upgrade") {
		return nil, 0
	}
	r.Close = httpguts.HeaderValuesContainsToken(connection, "close")
	body := end + 4
	next := body + int(r.ContentLength)
	if next > body {
		r.Body = io.NopCloser(strings.NewReader(string(data[body:next])))
	}
	return r, next
}
