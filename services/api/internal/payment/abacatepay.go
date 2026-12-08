package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type CustomerInfo struct {
	Name      string `json:"name"`
	Email     string `json:"email"`
	TaxID     string `json:"taxId"`
	Cellphone string `json:"cellphone"`
}

type ChargeData struct {
	ID           string `json:"id"`
	BRCode       string `json:"brCode"`
	BRCodeBase64 string `json:"brCodeBase64"`
	Status       string `json:"status"`
	// Amount é o valor autoritativo (em centavos) informado pela API no
	// endpoint /transparents/check. Usado para conferir o pagamento sem
	// confiar em campos do corpo do webhook.
	Amount *int64 `json:"amount"`
}

type AbacateClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

func NewAbacateClient(apiKey string) *AbacateClient {
	return &AbacateClient{
		baseURL: "https://api.abacatepay.com/v2",
		apiKey:  apiKey,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (c *AbacateClient) SetBaseURL(u string) {
	c.baseURL = strings.TrimRight(u, "/")
}

func (c *AbacateClient) CreateCharge(ctx context.Context, amountCents int64, description string, customer *CustomerInfo) (ChargeData, error) {
	pixData := map[string]any{
		"amount":      amountCents,
		"expiresIn":   3600,
		"description": description,
	}
	if customer != nil {
		pixData["customer"] = customer
	}
	payload := map[string]any{
		"method": "PIX",
		"data":   pixData,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ChargeData{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/transparents/create", bytes.NewReader(raw))
	if err != nil {
		return ChargeData{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ChargeData{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return ChargeData{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ChargeData{}, fmt.Errorf("abacatepay create status %d: %s", resp.StatusCode, string(body))
	}

	var parsed struct {
		Data ChargeData `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ChargeData{}, err
	}
	if parsed.Data.ID == "" || parsed.Data.BRCode == "" || parsed.Data.BRCodeBase64 == "" {
		return ChargeData{}, errors.New("abacatepay response missing required fields")
	}
	return parsed.Data, nil
}

func (c *AbacateClient) CheckStatus(ctx context.Context, chargeID string) (ChargeData, error) {
	endpoint := fmt.Sprintf("%s/transparents/check?id=%s", c.baseURL, url.QueryEscape(chargeID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ChargeData{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ChargeData{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return ChargeData{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ChargeData{}, fmt.Errorf("abacatepay check status %d: %s", resp.StatusCode, string(body))
	}

	var parsed struct {
		Data ChargeData `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ChargeData{}, err
	}
	if parsed.Data.Status == "" {
		return ChargeData{}, errors.New("abacatepay check response missing status")
	}
	return parsed.Data, nil
}

func VerifyWebhookAuth(r *http.Request, rawBody []byte, secret string) bool {
	if secret == "" {
		return false
	}

	q := r.URL.Query()
	candidates := []string{
		q.Get("webhookSecret"),
		q.Get("secret"),
		r.Header.Get("X-Webhook-Secret"),
		r.Header.Get("X-Abacatepay-Secret"),
		r.Header.Get("X-AbacatePay-Webhook-Secret"),
	}
	for _, provided := range candidates {
		if provided != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) == 1 {
			return true
		}
	}

	sig := r.Header.Get("X-Webhook-Signature")
	if sig == "" {
		sig = r.Header.Get("X-Abacatepay-Signature")
	}
	if sig != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(rawBody)
		digest := mac.Sum(nil)

		candidate := strings.TrimSpace(sig)
		if strings.HasPrefix(strings.ToLower(candidate), "sha256=") {
			candidate = strings.TrimSpace(candidate[len("sha256="):])
		}
		hexExpected := hex.EncodeToString(digest)
		b64Expected := base64.StdEncoding.EncodeToString(digest)
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(candidate)), []byte(hexExpected)) == 1 ||
			subtle.ConstantTimeCompare([]byte(candidate), []byte(b64Expected)) == 1 {
			return true
		}
	}

	return false
}
