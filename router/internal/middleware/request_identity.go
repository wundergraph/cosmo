package middleware

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"

	chimw "github.com/go-chi/chi/v5/middleware"
)

var requestIDPrefix = newRequestIDPrefix(os.Hostname())

func newRequestIDPrefix(host string, err error) string {
	if err != nil || host == "" {
		host = "localhost"
	}
	// Use a ten-character alphanumeric token for each process.
	var buf [12]byte
	var token string
	for len(token) < 10 {
		// crypto/rand.Read always fills the buffer.
		_, _ = rand.Read(buf[:])
		token = strings.NewReplacer("+", "", "/", "").Replace(base64.StdEncoding.EncodeToString(buf[:]))
	}
	return host + "/" + token[:10] + "-"
}

func formatRequestID(id uint64) string {
	var buf [20]byte
	digits := strconv.AppendUint(buf[:0], id, 10)
	return requestIDPrefix + "000000"[:max(0, 6-len(digits))] + string(digits)
}

func firstHeader(h http.Header, key string) string {
	if values := h[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// RequestIdentity attaches the request ID and resolves the client address on
// the same request copy. The proxy must supply trustworthy forwarding headers.
func RequestIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id string
		if chimw.RequestIDHeader == "X-Request-Id" {
			id = firstHeader(r.Header, "X-Request-Id")
		} else {
			id = r.Header.Get(chimw.RequestIDHeader)
		}
		if id == "" {
			id = formatRequestID(chimw.NextRequestID())
		}
		r = r.WithContext(context.WithValue(r.Context(), chimw.RequestIDKey, id))

		ip := firstHeader(r.Header, "True-Client-Ip")
		if ip == "" {
			ip = firstHeader(r.Header, "X-Real-Ip")
		}
		if ip == "" {
			ip, _, _ = strings.Cut(firstHeader(r.Header, "X-Forwarded-For"), ",")
		}
		if ip != "" {
			// Like net.ParseIP, reject scoped IPv6 addresses.
			if addr, err := netip.ParseAddr(ip); err == nil && addr.Zone() == "" {
				r.RemoteAddr = ip
			}
		}
		next.ServeHTTP(w, r)
	})
}
