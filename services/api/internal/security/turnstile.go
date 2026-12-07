package security

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultTurnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

// TurnstileVerifier validates Cloudflare Turnstile tokens against the siteverify API.
// Verification is fail-closed: when enabled, empty tokens, network errors, or non-success
// responses return false.
type TurnstileVerifier struct {
	siteKey    string
	secretKey  string
	verifyURL  string
	httpClient *http.Client
}

// NewTurnstileVerifier creates a TurnstileVerifier. When either key is empty,
// Enabled() returns false and Verify is a no-op returning true.
func NewTurnstileVerifier(siteKey, secretKey string) *TurnstileVerifier {
	return &TurnstileVerifier{
		siteKey:   strings.TrimSpace(siteKey),
		secretKey: strings.TrimSpace(secretKey),
		verifyURL: defaultTurnstileVerifyURL,
		httpClient: &http.Client{
			Timeout: 5 * time.Second,
		},
	}
}

// Enabled reports whether Cloudflare Turnstile verification is active.
func (v *TurnstileVerifier) Enabled() bool {
	return v != nil && v.siteKey != "" && v.secretKey != ""
}

// SetVerifyURLForTest overrides the siteverify endpoint URL in tests.
func (v *TurnstileVerifier) SetVerifyURLForTest(u string) {
	v.verifyURL = u
}

type turnstileResponse struct {
	Success    bool     `json:"success"`
	ErrorCodes []string `json:"error-codes"`
}

// Verify checks the Turnstile response token with Cloudflare's siteverify endpoint.
func (v *TurnstileVerifier) Verify(ctx context.Context, token, remoteIP string) (bool, error) {
	if !v.Enabled() {
		return true, nil
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return false, nil
	}

	form := url.Values{}
	form.Set("secret", v.secretKey)
	form.Set("response", token)
	if ip := strings.TrimSpace(remoteIP); ip != "" {
		form.Set("remoteip", ip)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.verifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := v.httpClient.Do(req) //nolint:gosec // verifyURL is a fixed Cloudflare endpoint (or test mock)
	if err != nil {
		slog.Warn("turnstile siteverify request failed", "err", err)
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		slog.Warn("turnstile siteverify unexpected status", "status", resp.StatusCode)
		return false, nil
	}

	var parsed turnstileResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		slog.Warn("turnstile siteverify decode failed", "err", err)
		return false, err
	}
	if !parsed.Success {
		slog.Warn("turnstile verification rejected", "error_codes", parsed.ErrorCodes)
		return false, nil
	}
	return true, nil
}
