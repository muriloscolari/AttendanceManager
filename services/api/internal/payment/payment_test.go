package payment

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerifyWebhookAuth(t *testing.T) {
	body := []byte(`{"event":"pix_qr_code.paid","data":{"id":"tx_1"}}`)
	secret := "whsec_test_123" //nolint:gosec // test fixture

	// Fail closed when secret empty
	req := httptest.NewRequest(http.MethodPost, "/webhooks/abacatepay", strings.NewReader(string(body)))
	if VerifyWebhookAuth(req, body, "") {
		t.Fatal("expected empty secret to fail closed")
	}

	// Valid query param
	reqQ := httptest.NewRequest(http.MethodPost, "/webhooks/abacatepay?webhookSecret="+secret, nil)
	if !VerifyWebhookAuth(reqQ, body, secret) {
		t.Fatal("expected valid query secret to pass")
	}

	// Valid HMAC-SHA256 header
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	reqH := httptest.NewRequest(http.MethodPost, "/webhooks/abacatepay", nil)
	reqH.Header.Set("X-Webhook-Signature", sig)
	if !VerifyWebhookAuth(reqH, body, secret) {
		t.Fatal("expected valid HMAC signature to pass")
	}

	// Invalid signature
	reqBad := httptest.NewRequest(http.MethodPost, "/webhooks/abacatepay", nil)
	reqBad.Header.Set("X-Webhook-Signature", "sha256=deadbeef")
	if VerifyWebhookAuth(reqBad, body, secret) {
		t.Fatal("expected invalid signature to fail")
	}
}

func TestChargeDataIncludesAuthoritativeAmount(t *testing.T) {
	var d ChargeData
	if err := json.Unmarshal([]byte(`{"id":"tx","status":"PAID","amount":2500}`), &d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if d.Amount == nil || *d.Amount != 2500 {
		t.Fatalf("expected amount 2500, got %v", d.Amount)
	}
}
