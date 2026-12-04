package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

func TestPaymentHelpers(t *testing.T) {
	expired := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Hour)
	createdOld := time.Now().Add(-2 * time.Hour)

	if isPixExpired(models.Guest{PixExpiresAt: &future}) {
		t.Fatal("future expiration should not be expired")
	}
	if !isPixExpired(models.Guest{PixExpiresAt: &expired}) {
		t.Fatal("past expiration should be expired")
	}
	if !isPixExpired(models.Guest{PixCreatedAt: &createdOld}) {
		t.Fatal("pix older than one hour should be expired")
	}
	if isPixExpired(models.Guest{}) {
		t.Fatal("guest without pix should not be expired")
	}

	token := "public-token"
	charge := "charge-id"
	if got := publicPaymentIdentifier(models.Guest{PaymentToken: &token, PaymentChargeID: &charge}); got != token {
		t.Fatalf("expected payment token, got %q", got)
	}
	if got := publicPaymentIdentifier(models.Guest{PaymentChargeID: &charge}); got != charge {
		t.Fatalf("expected charge id fallback, got %q", got)
	}
	if got := publicPaymentIdentifier(models.Guest{}); got != "" {
		t.Fatalf("expected empty identifier, got %q", got)
	}

	if a, b := randomURLToken(16), randomURLToken(16); a == b || len(a) == 0 {
		t.Fatal("tokens must be random and non-empty")
	}
}

func TestOAuthCookieSigning(t *testing.T) {
	s := &Server{Cfg: config.Config{SecretKey: strings.Repeat("s", 32)}}
	ctx := mpOAuthContext{State: "state", CodeVerifier: "verifier", UserID: 7, CreatedAt: 123}

	cookie, err := s.signOAuthCookie(ctx)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	got, ok := s.verifyOAuthCookie(cookie)
	if !ok || got.UserID != 7 || got.State != "state" {
		t.Fatalf("verify failed: ok=%v ctx=%+v", ok, got)
	}

	if _, ok := s.verifyOAuthCookie(cookie + "x"); ok {
		t.Fatal("tampered cookie must be rejected")
	}
	if _, ok := s.verifyOAuthCookie("not-a-cookie"); ok {
		t.Fatal("malformed cookie must be rejected")
	}

	other := &Server{Cfg: config.Config{SecretKey: strings.Repeat("d", 32)}}
	if _, ok := other.verifyOAuthCookie(cookie); ok {
		t.Fatal("cookie signed with another key must be rejected")
	}
}

func TestWebhooksFailClosedWithoutValidSignature(t *testing.T) {
	s := &Server{Cfg: config.Config{
		SecretKey:                strings.Repeat("s", 32),
		MercadoPagoWebhookSecret: "mp-secret",
		AbacateWebhookSecret:     "",
	}}

	post := func(path, body string, headers map[string]string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler := s.Router()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := post("/webhooks/mercadopago", `{"id":1}`, nil); code != http.StatusUnauthorized && code != http.StatusBadRequest {
		t.Fatalf("mercado pago webhook without signature = %d", code)
	}
	if code := post("/webhooks/abacatepay", `{"id":1}`, nil); code != http.StatusUnauthorized && code != http.StatusBadRequest {
		t.Fatalf("abacate webhook without configured secret = %d", code)
	}
	if code := post("/webhooks/abacatepay?secret=wrong", `{"id":1}`, nil); code != http.StatusUnauthorized && code != http.StatusBadRequest {
		t.Fatalf("abacate webhook with wrong secret = %d", code)
	}
}

func TestResolveMPConnectUserIDUsesSignedDataID(t *testing.T) {
	cases := []struct {
		name    string
		dataID  string
		payload map[string]any
		wantID  string
		wantOK  bool
	}{
		{"signed id only", "111222", map[string]any{}, "111222", true},
		{"matching body", "111222", map[string]any{"user_id": "111222"}, "111222", true},
		{"mismatched body is rejected", "111222", map[string]any{"user_id": "999999"}, "", false},
		{"missing signed id is rejected", "", map[string]any{"user_id": "999999"}, "", false},
	}
	for _, tc := range cases {
		got, ok := resolveMPConnectUserID(tc.dataID, tc.payload)
		if got != tc.wantID || ok != tc.wantOK {
			t.Fatalf("%s: got (%q,%v) want (%q,%v)", tc.name, got, ok, tc.wantID, tc.wantOK)
		}
	}
}
