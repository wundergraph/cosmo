package httpclient

import (
	"cmp"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
)

// appendDirectHeader appends the HTTP/1.1 request line and headers for a
// validated request to buf, ending with a blank line before the body.
func appendDirectHeader(buf []byte, req *http.Request) []byte {
	buf = append(buf, req.Method...)
	buf = append(buf, ' ')
	buf = append(buf, req.URL.RequestURI()...)
	buf = append(buf, " HTTP/1.1\r\nHost: "...)
	buf = append(buf, cmp.Or(req.Host, req.URL.Host)...)
	buf = append(buf, "\r\n"...)
	if req.ContentLength > 0 || req.Method == http.MethodPost {
		buf = append(buf, "Content-Length: "...)
		buf = strconv.AppendInt(buf, req.ContentLength, 10)
		buf = append(buf, '\r', '\n')
	}
	if _, set := req.Header["User-Agent"]; !set {
		buf = append(buf, "User-Agent: Go-http-client/1.1\r\n"...)
	}
	names := make([]string, 0, 8)
	for name := range req.Header {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		values := req.Header[name]
		if name == "User-Agent" && len(values) > 0 {
			if values[0] == "" {
				continue
			}
			values = values[:1]
		}
		for _, value := range values {
			buf = append(buf, name...)
			buf = append(buf, ':', ' ')
			buf = append(buf, textproto.TrimString(value)...)
			buf = append(buf, '\r', '\n')
		}
	}
	buf = append(buf, '\r', '\n')
	return buf
}
