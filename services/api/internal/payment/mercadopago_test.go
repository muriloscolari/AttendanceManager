package payment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

func TestValidateCPForCNPJ(t *testing.T) {
	if ok, typ, digits := ValidateCPForCNPJ("529.982.247-25"); !ok || typ != "CPF" || digits != "52998224725" {
		t.Fatalf("expected valid CPF, got ok=%v typ=%s digits=%s", ok, typ, digits)
	}
	if ok, _, _ := ValidateCPForCNPJ("111.111.111-11"); ok {
		t.Fatal("expected repeated CPF digits to be rejected")
	}
	if ok, typ, digits := ValidateCPForCNPJ("11.222.333/0001-81"); !ok || typ != "CNPJ" || digits != "11222333000181" {
		t.Fatalf("expected valid CNPJ, got ok=%v typ=%s digits=%s", ok, typ, digits)
	}
}

func TestVerifyMercadoPagoWebhookSignature(t *testing.T) {
	secret := "mp-webhook-secret-123" //nolint:gosec // test fixture
	ts := fmt.Sprintf("%d", time.Now().Unix())
	dataID := "99887766"
	reqID := "req-abc-1"
	manifest := fmt.Sprintf("id:%s;request-id:%s;ts:%s;", dataID, reqID, ts)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(manifest))
	v1 := hex.EncodeToString(mac.Sum(nil))
	sig := fmt.Sprintf("ts=%s,v1=%s", ts, v1)

	if !VerifyMercadoPagoWebhookSignature(sig, reqID, dataID, secret, 300) {
		t.Fatal("expected valid MP webhook signature to pass")
	}
	if VerifyMercadoPagoWebhookSignature(sig, reqID, "tampered-id", secret, 300) {
		t.Fatal("expected tampered data.id to fail")
	}
	if VerifyMercadoPagoWebhookSignature(sig, reqID, dataID, "", 300) {
		t.Fatal("expected empty secret to fail closed")
	}

	oldTS := fmt.Sprintf("%d", time.Now().Add(-2*time.Hour).Unix())
	oldManifest := fmt.Sprintf("id:%s;request-id:%s;ts:%s;", dataID, reqID, oldTS)
	oldMAC := hmac.New(sha256.New, []byte(secret))
	oldMAC.Write([]byte(oldManifest))
	oldSig := fmt.Sprintf("ts=%s,v1=%s", oldTS, hex.EncodeToString(oldMAC.Sum(nil)))
	if VerifyMercadoPagoWebhookSignature(oldSig, reqID, dataID, secret, 300) {
		t.Fatal("expected expired timestamp to fail anti-replay check")
	}
}

func TestMercadoPagoCreatePixAndInvariants(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Idempotency-Key") == "" {
			t.Fatal("missing X-Idempotency-Key")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 123456789,
			"point_of_interaction": map[string]any{
				"transaction_data": map[string]any{
					"qr_code":        "000201010212...",
					"qr_code_base64": "iVBORw0KGgoAAAANSUhEUg==",
					"ticket_url":     "https://www.mercadopago.com.br/payments/123456789/ticket",
				},
			},
		})
	}))
	defer srv.Close()

	cfg := config.Config{
		PaymentProvider:                 "mercadopago",
		MercadoPagoPlatformFeePercent:   5.0,
		MercadoPagoPixExpirationMinutes: 60,
		MercadoPagoTestMode:             false,
	}
	client := NewMercadoPagoClient(cfg)
	client.SetEndpointsForTest("", "", srv.URL)

	sellerEmail := "seller@entriq.com.br"
	acc := &models.MercadoPagoAccount{
		ID:       1,
		UserID:   10,
		MPUserID: "555111",
		MPEmail:  &sellerEmail,
		IsActive: true,
	}
	party := models.Party{ID: 7, Name: "Entriq Launch", TicketPriceCents: 5000}
	guest := models.Guest{ID: 9, Name: "Maria", QRHash: "qr-hash-9"}

	// Self-payment must be rejected before HTTP call
	_, _, err := client.CreatePixCharge(context.Background(), acc, "tok", party, guest, PayerInput{
		Name:  "Seller",
		Email: "seller@entriq.com.br",
		TaxID: "52998224725",
	}, "idem-1")
	if !errors.Is(err, ErrSelfPayment) {
		t.Fatalf("expected ErrSelfPayment, got %v", err)
	}

	// Valid Pix charge
	res, status, err := client.CreatePixCharge(context.Background(), acc, "tok", party, guest, PayerInput{
		Name:  "Maria Silva",
		Email: "maria@example.com",
		TaxID: "52998224725",
	}, "idem-2")
	if err != nil || status != http.StatusOK {
		t.Fatalf("CreatePixCharge failed: status=%d err=%v", status, err)
	}
	if res.ChargeID != "123456789" || res.TicketURL == nil {
		t.Fatalf("unexpected PixChargeResult: %+v", res)
	}

	// Validate invariants: valid approved payment
	st, err := client.ValidatePaymentInvariants(acc, party, guest, map[string]any{
		"status":             "approved",
		"payment_method_id":  "pix",
		"currency_id":        "BRL",
		"transaction_amount": 50.0,
		"external_reference": "qr-hash-9",
		"collector_id":       float64(555111),
		"live_mode":          true,
	})
	if err != nil || st.Status != "PAID" {
		t.Fatalf("expected PAID, got st=%+v err=%v", st, err)
	}

	// Collector mismatch must fail as a GatewayError (400, not 502).
	_, err = client.ValidatePaymentInvariants(acc, party, guest, map[string]any{
		"status":             "approved",
		"payment_method_id":  "pix",
		"currency_id":        "BRL",
		"transaction_amount": 50.0,
		"external_reference": "qr-hash-9",
		"collector_id":       float64(999999),
		"live_mode":          true,
	})
	var gatewayErr *GatewayError
	if !errors.As(err, &gatewayErr) || !errors.Is(err, ErrPaymentMismatch) {
		t.Fatalf("expected ErrPaymentMismatch GatewayError, got %v", err)
	}
}
