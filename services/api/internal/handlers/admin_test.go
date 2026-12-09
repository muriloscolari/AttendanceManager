package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	apiembed "github.com/muriloscolari/attendancemanager/api"
	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func newTestAdminServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Config{
		SecretKey:                     "test-secret-key-at-least-32-chars-long!",
		AdminPort:                     "9090",
		AdminUsername:                 "devadmin",
		AdminPassword:                 "super-secret-pass",
		AdminAllowedCIDRs:             "100.64.0.0/10,127.0.0.0/8",
		MercadoPagoPlatformFeePercent: 2.5,
		MercadoPagoPixFeePercent:      0.99,
		PaymentProvider:               "mercadopago",
	}
	brLoc := time.FixedZone("BRT", -3*3600)
	renderer, err := web.NewRendererFromFS(apiembed.WebFS, cfg, brLoc)
	if err != nil {
		t.Fatalf("NewRendererFromFS: %v", err)
	}
	srv, err := NewServer(cfg, nil, nil, nil, nil, nil, renderer, apiembed.WebFS, brLoc)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv
}

func TestAdminIPAndProxyHeaderGuard(t *testing.T) {
	srv := newTestAdminServer(t)
	h := srv.AdminRouter()

	// Public internet IP must be blocked
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	req.RemoteAddr = "203.0.113.50:44321"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for public IP, got %d", rec.Code)
	}

	// Tailscale IP with proxy header must be blocked (prevents Cloudflare/Nginx bypass)
	for _, hdr := range []string{"X-Forwarded-For", "Forwarded", "CF-Connecting-IP", "X-Real-IP", "True-Client-IP", "X-Forwarded-Proto"} {
		reqProxy := httptest.NewRequest(http.MethodGet, "/login", nil)
		reqProxy.RemoteAddr = "100.79.234.97:44321"
		reqProxy.Header.Set(hdr, "100.79.234.97")
		recProxy := httptest.NewRecorder()
		h.ServeHTTP(recProxy, reqProxy)
		if recProxy.Code != http.StatusForbidden {
			t.Fatalf("expected 403 when %s header is present, got %d", hdr, recProxy.Code)
		}
	}

	// Tailscale IP without proxy header is allowed to reach /login
	reqTS := httptest.NewRequest(http.MethodGet, "/login", nil)
	reqTS.RemoteAddr = "100.79.234.97:44321"
	recTS := httptest.NewRecorder()
	h.ServeHTTP(recTS, reqTS)
	if recTS.Code != http.StatusOK {
		t.Fatalf("expected 200 on /login from Tailscale IP, got %d", recTS.Code)
	}
}

func TestAdminAuthFlowAndSessionVerification(t *testing.T) {
	srv := newTestAdminServer(t)
	h := srv.AdminRouter()

	// Unauthenticated API returns 401
	reqAPI := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	reqAPI.RemoteAddr = "100.79.234.97:12345"
	recAPI := httptest.NewRecorder()
	h.ServeHTTP(recAPI, reqAPI)
	if recAPI.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on /api/overview without cookie, got %d", recAPI.Code)
	}

	// Fetch /login to get CSRF token & cookie
	reqGet := httptest.NewRequest(http.MethodGet, "/login", nil)
	reqGet.RemoteAddr = "100.79.234.97:12345"
	recGet := httptest.NewRecorder()
	h.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /login: %d", recGet.Code)
	}
	var csrfCookie *http.Cookie
	for _, c := range recGet.Result().Cookies() {
		if c.Name == adminCSRFCookieName {
			csrfCookie = c
		}
	}
	if csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatal("expected csrf_token cookie on /login")
	}

	// Wrong password fails
	formBad := url.Values{"username": {"devadmin"}, "password": {"wrong"}, "csrf_token": {csrfCookie.Value}}
	reqBad := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formBad.Encode()))
	reqBad.RemoteAddr = "100.79.234.97:12345"
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.AddCookie(csrfCookie)
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusOK {
		t.Fatalf("expected 200 on failed login, got %d", recBad.Code)
	}
	for _, c := range recBad.Result().Cookies() {
		if c.Name == adminSessionCookieName && c.Value != "" {
			t.Fatal("did not expect admin session cookie on wrong password")
		}
	}

	// Valid credentials issue session cookie & redirect to /
	formGood := url.Values{"username": {"devadmin"}, "password": {"super-secret-pass"}, "csrf_token": {csrfCookie.Value}}
	reqGood := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(formGood.Encode()))
	reqGood.RemoteAddr = "100.79.234.97:12345"
	reqGood.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqGood.AddCookie(csrfCookie)
	recGood := httptest.NewRecorder()
	h.ServeHTTP(recGood, reqGood)
	if recGood.Code != http.StatusFound || recGood.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 -> /, got %d (%s)", recGood.Code, recGood.Header().Get("Location"))
	}
	var sessCookie *http.Cookie
	for _, c := range recGood.Result().Cookies() {
		if c.Name == adminSessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || sessCookie.Value == "" {
		t.Fatal("expected admin session cookie after login")
	}

	// Authenticated GET / renders dashboard
	reqDash := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDash.RemoteAddr = "100.79.234.97:12345"
	reqDash.AddCookie(sessCookie)
	recDash := httptest.NewRecorder()
	h.ServeHTTP(recDash, reqDash)
	if recDash.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated /, got %d", recDash.Code)
	}

	// Tampered session cookie is rejected
	tampered := &http.Cookie{Name: adminSessionCookieName, Value: sessCookie.Value + "x"} //nolint:gosec // test request cookie
	reqTamper := httptest.NewRequest(http.MethodGet, "/", nil)
	reqTamper.RemoteAddr = "100.79.234.97:12345"
	reqTamper.AddCookie(tampered)
	recTamper := httptest.NewRecorder()
	h.ServeHTTP(recTamper, reqTamper)
	if recTamper.Code != http.StatusFound {
		t.Fatalf("expected 302 -> /login on tampered cookie, got %d", recTamper.Code)
	}

	// Logout revokes session server-side so replaying sessCookie fails
	logoutForm := url.Values{"csrf_token": {csrfCookie.Value}}
	reqLogout := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(logoutForm.Encode()))
	reqLogout.RemoteAddr = "100.79.234.97:12345"
	reqLogout.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqLogout.AddCookie(csrfCookie)
	reqLogout.AddCookie(sessCookie)
	recLogout := httptest.NewRecorder()
	h.ServeHTTP(recLogout, reqLogout)
	if recLogout.Code != http.StatusFound {
		t.Fatalf("expected 302 on logout, got %d", recLogout.Code)
	}

	reqReplay := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	reqReplay.RemoteAddr = "100.79.234.97:12345"
	reqReplay.AddCookie(sessCookie)
	recReplay := httptest.NewRecorder()
	h.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when replaying revoked admin cookie, got %d", recReplay.Code)
	}
}
