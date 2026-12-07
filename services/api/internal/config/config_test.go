package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func validConfig() Config {
	key := base64.URLEncoding.EncodeToString(make([]byte, 32))
	return Config{ //nolint:gosec // test fixtures with fake secrets
		SecretKey:                strings.Repeat("s", 32),
		DatabaseURL:              "postgresql://user:pass@localhost/db", //nolint:gosec // test fixture
		MediaServiceURL:          "http://media:8000",
		MediaInternalToken:       strings.Repeat("m", 32),
		TokenEncryptionKey:       key,
		PaymentProvider:          "mercadopago",
		MercadoPagoClientID:      "client",
		MercadoPagoClientSecret:  "secret",
		MercadoPagoRedirectURI:   "https://example.com/cb",
		MercadoPagoWebhookSecret: "webhook",
	}
}

func TestValidateAcceptsProductionConfig(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidateAllowsFreeOnlyDeploymentWithoutMercadoPago(t *testing.T) {
	cfg := validConfig()
	cfg.MercadoPagoClientID = ""
	cfg.MercadoPagoClientSecret = ""
	cfg.MercadoPagoRedirectURI = ""
	cfg.MercadoPagoWebhookSecret = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("free-only config rejected: %v", err)
	}
}

func TestValidateRejectsInsecureSettings(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"missing secret", func(c *Config) { c.SecretKey = "" }, "SECRET_KEY is required"},
		{"short secret", func(c *Config) { c.SecretKey = "short" }, "at least 32"},
		{"default secret", func(c *Config) { c.SecretKey = "dev-insecure-change-me" }, "insecure default"},
		{"missing database", func(c *Config) { c.DatabaseURL = "" }, "DATABASE_URL"},
		{"short media token", func(c *Config) { c.MediaInternalToken = "abc" }, "MEDIA_INTERNAL_TOKEN"},
		{"missing token key", func(c *Config) { c.TokenEncryptionKey = "" }, "TOKEN_ENCRYPTION_KEY is required"},
		{"invalid token key", func(c *Config) { c.TokenEncryptionKey = "not-base64" }, "TOKEN_ENCRYPTION_KEY is invalid"},
		{"partial mercado pago", func(c *Config) { c.MercadoPagoWebhookSecret = "" }, "MERCADOPAGO_WEBHOOK_SECRET"},
		{"abacate without key", func(c *Config) {
			c.PaymentProvider = "abacatepay"
			c.AbacateAPIKey = ""
			c.AbacateWebhookSecret = "secret"
		}, "ABACATE_API_KEY"},
		{"partial turnstile secret missing", func(c *Config) {
			c.TurnstileSiteKey = "site-key"
		}, "TURNSTILE_SECRET_KEY"},
		{"partial turnstile site missing", func(c *Config) {
			c.TurnstileSecretKey = "secret-key"
		}, "TURNSTILE_SITE_KEY"},
		{"partial google oauth", func(c *Config) {
			c.GoogleClientID = "gid"
			c.GoogleClientSecret = "gsecret"
		}, "GOOGLE_REDIRECT_URI"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}
