package security

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSafeRedirectTarget(t *testing.T) {
	cases := []struct {
		target   string
		expected string
	}{
		{"", "/dashboard"},
		{"/party/1", "/party/1"},
		{"http://localhost:8080/dashboard", "http://localhost:8080/dashboard"},
		{"https://evil.com", "/dashboard"},
		{"//evil.com", "/dashboard"},
		{`/\evil.com`, "/dashboard"},
		{"/dashboard\r\nSet-Cookie: a=b", "/dashboard"},
	}

	for _, tc := range cases {
		got := SafeRedirectTarget(tc.target, "localhost:8080", "/dashboard")
		if got != tc.expected {
			t.Errorf("SafeRedirectTarget(%q) = %q, want %q", tc.target, got, tc.expected)
		}
	}
}

func TestCSRFMiddleware(t *testing.T) {
	secret := "test-secret"
	handler := CSRFMiddleware(secret, "/webhooks/")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// POST without CSRF -> 400
	req := httptest.NewRequest(http.MethodPost, "/party/create", strings.NewReader("party_name=Test"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without CSRF, got %d", rec.Code)
	}

	// POST with valid double-submit CSRF -> 200
	tok := GenerateCSRFToken(secret)
	form := url.Values{"party_name": {"Test"}, "csrf_token": {tok}}
	req2 := httptest.NewRequest(http.MethodPost, "/party/create", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok}) //nolint:gosec // test fixture
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid CSRF, got %d", rec2.Code)
	}

	// POST to exempt webhook -> 200
	req3 := httptest.NewRequest(http.MethodPost, "/webhooks/abacatepay", strings.NewReader(`{}`))
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 on exempt webhook, got %d", rec3.Code)
	}
}

func TestSecurityHeadersAndNoStore(t *testing.T) {
	handler := SecurityHeadersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/show_ticket_payment/token", nil)
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("expected HSTS header on HTTPS request")
	}
	if rec.Header().Get("Cache-Control") != "no-store, max-age=0" {
		t.Fatalf("expected no-store on sensitive path, got %q", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("X-Permitted-Cross-Domain-Policies") != "none" {
		t.Fatal("expected X-Permitted-Cross-Domain-Policies")
	}

	reqPublic := httptest.NewRequest(http.MethodGet, "/about", nil)
	recPublic := httptest.NewRecorder()
	handler.ServeHTTP(recPublic, reqPublic)
	if recPublic.Header().Get("Cache-Control") == "no-store, max-age=0" {
		t.Fatal("public page should remain cacheable")
	}

	csp := recPublic.Header().Get("Content-Security-Policy")
	for _, directive := range []string{
		"https://challenges.cloudflare.com",
		"frame-src https://challenges.cloudflare.com",
	} {
		if !strings.Contains(csp, directive) {
			t.Fatalf("CSP missing %q: %s", directive, csp)
		}
	}

	reqGoogle := httptest.NewRequest(http.MethodGet, "/auth/google/callback", nil)
	recGoogle := httptest.NewRecorder()
	handler.ServeHTTP(recGoogle, reqGoogle)
	if recGoogle.Header().Get("Cache-Control") != "no-store, max-age=0" {
		t.Fatalf("expected no-store on /auth/google/*, got %q", recGoogle.Header().Get("Cache-Control"))
	}
}
