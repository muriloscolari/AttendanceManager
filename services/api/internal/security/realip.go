package security

import (
	"net"
	"net/http"
	"strings"
)

// RealIPMiddleware derives the client IP from X-Forwarded-For only when the
// deployment declares how many trusted proxies sit in front of the app. With
// trustedHops=0 the header is ignored, preventing spoofing.
//
// The rightmost trustedHops entries are appended by our own proxies; the entry
// immediately before them is the client address.
func RealIPMiddleware(trustedHops int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if trustedHops <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if vals := r.Header.Values("X-Forwarded-For"); len(vals) > 0 {
				xff := strings.Join(vals, ",")
				parts := strings.Split(xff, ",")
				idx := len(parts) - trustedHops
				if idx >= 0 && idx < len(parts) {
					if ip := net.ParseIP(strings.TrimSpace(parts[idx])); ip != nil {
						r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
