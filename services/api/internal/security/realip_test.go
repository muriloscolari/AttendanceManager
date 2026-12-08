package security

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRealIPMiddlewareIgnoresForwardedForWhenNoTrustedProxy(t *testing.T) {
	mw := RealIPMiddleware(0)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")

	mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.RemoteAddr != "10.0.0.5:1234" {
			t.Fatalf("RemoteAddr changed unexpectedly: %s", r.RemoteAddr)
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
}

func TestRealIPMiddlewareUsesClientBeforeTrustedHops(t *testing.T) {
	mw := RealIPMiddleware(1)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Set("X-Forwarded-For", "9.9.9.9, 203.0.113.7")

	mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.RemoteAddr != "203.0.113.7:0" {
			t.Fatalf("unexpected RemoteAddr: %s", r.RemoteAddr)
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
}

func TestRealIPMiddlewareRejectsInvalidHeader(t *testing.T) {
	mw := RealIPMiddleware(1)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Set("X-Forwarded-For", "not-an-ip")

	mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.RemoteAddr != "10.0.0.5:1234" {
			t.Fatalf("invalid IP should be ignored, got %s", r.RemoteAddr)
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
}

func TestRealIPMiddlewareUsesLastHeaderWhenMultiplePresent(t *testing.T) {
	mw := RealIPMiddleware(1)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Add("X-Forwarded-For", "1.2.3.4")
	req.Header.Add("X-Forwarded-For", "198.51.100.7")

	mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.RemoteAddr != "198.51.100.7:0" {
			t.Fatalf("expected proxy-appended IP 198.51.100.7:0, got %s", r.RemoteAddr)
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
}
