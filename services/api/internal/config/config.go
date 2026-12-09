package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/muriloscolari/attendancemanager/api/internal/security"
)

type Config struct {
	Port                               string
	SecretKey                          string
	SessionCookieSecure                bool
	DatabaseURL                        string
	StorageBasePath                    string
	PartyLogosFolder                   string
	PaymentQRCodesFolder               string
	PaymentProvider                    string
	AbacateAPIKey                      string
	AbacateWebhookSecret               string
	MercadoPagoClientID                string
	MercadoPagoClientSecret            string
	MercadoPagoRedirectURI             string
	MercadoPagoWebhookSecret           string
	MercadoPagoPKCEEnabled             bool
	MercadoPagoTestMode                bool
	MercadoPagoPlatformFeePercent      float64
	MercadoPagoPixFeePercent           float64
	MercadoPagoPixExpirationMinutes    int
	MercadoPagoWebhookToleranceSeconds int
	TokenEncryptionKey                 string
	MediaServiceURL                    string
	MediaInternalToken                 string
	TrustProxyCount                    int
	B2KeyID                            string
	B2AppKey                           string
	B2BucketName                       string
	B2EndpointURL                      string
	TurnstileSiteKey                   string
	TurnstileSecretKey                 string
	GoogleClientID                     string
	GoogleClientSecret                 string
	GoogleRedirectURI                  string
	EmailProvider                      string
	EmailFrom                          string
	ResendAPIKey                       string
	SMTPHost                           string
	SMTPPort                           int
	SMTPUser                           string
	SMTPPass                           string
	PublicBaseURL                      string
	MaxBodyBytes                       int64
	AdminPort                          string
	AdminUsername                      string
	AdminPassword                      string
	AdminAllowedCIDRs                  string
}

func (c Config) IsAdminEnabled() bool {
	return strings.TrimSpace(c.AdminUsername) != "" && strings.TrimSpace(c.AdminPassword) != ""
}

func (c Config) IsTurnstileEnabled() bool {
	return strings.TrimSpace(c.TurnstileSiteKey) != "" && strings.TrimSpace(c.TurnstileSecretKey) != ""
}

func (c Config) IsGoogleOAuthEnabled() bool {
	return strings.TrimSpace(c.GoogleClientID) != "" &&
		strings.TrimSpace(c.GoogleClientSecret) != "" &&
		strings.TrimSpace(c.GoogleRedirectURI) != ""
}

var AllowedInviteFonts = map[string]bool{
	"Birthstone-Regular":  true,
	"Ephesis-Regular":     true,
	"Montserrat-Regular":  true,
	"Radley-Regular":      true,
	"BebasNeue-Regular":   true,
	"Cinzel-Regular":      true,
	"JosefinSans-Regular": true,
}

func Load() Config {
	port := getEnv("PORT", "8080")
	storageBase := os.Getenv("STORAGE_BASE_PATH")
	if storageBase == "" {
		wd, _ := os.Getwd()
		storageBase = filepath.Join(wd, "persistent_storage")
	}

	dbURL := os.Getenv("DATABASE_URL")
	if strings.HasPrefix(dbURL, "postgres://") {
		dbURL = "postgresql://" + strings.TrimPrefix(dbURL, "postgres://")
	}

	secret := os.Getenv("SECRET_KEY")

	provider := strings.ToLower(strings.TrimSpace(getEnv("PAYMENT_PROVIDER", "mercadopago")))
	if provider != "mercadopago" && provider != "abacatepay" {
		provider = "mercadopago"
	}

	expMinutes := parseInt(os.Getenv("MERCADOPAGO_PIX_EXPIRATION_MINUTES"), 60)
	if expMinutes < 30 {
		expMinutes = 30
	} else if expMinutes > 43200 {
		expMinutes = 43200
	}

	return Config{
		Port:                               port,
		SecretKey:                          secret,
		SessionCookieSecure:                parseBool(os.Getenv("SESSION_COOKIE_SECURE"), false),
		DatabaseURL:                        dbURL,
		StorageBasePath:                    storageBase,
		PartyLogosFolder:                   "party_logos",
		PaymentQRCodesFolder:               "payment_qrcodes",
		PaymentProvider:                    provider,
		AbacateAPIKey:                      os.Getenv("ABACATE_API_KEY"),
		AbacateWebhookSecret:               os.Getenv("ABACATE_WEBHOOK_SECRET"),
		MercadoPagoClientID:                os.Getenv("MERCADOPAGO_CLIENT_ID"),
		MercadoPagoClientSecret:            os.Getenv("MERCADOPAGO_CLIENT_SECRET"),
		MercadoPagoRedirectURI:             os.Getenv("MERCADOPAGO_REDIRECT_URI"),
		MercadoPagoWebhookSecret:           os.Getenv("MERCADOPAGO_WEBHOOK_SECRET"),
		MercadoPagoPKCEEnabled:             parseBool(os.Getenv("MERCADOPAGO_PKCE_ENABLED"), true),
		MercadoPagoTestMode:                parseBool(os.Getenv("MERCADOPAGO_TEST_MODE"), false),
		MercadoPagoPlatformFeePercent:      parseFloat(os.Getenv("MERCADOPAGO_PLATFORM_FEE_PERCENT"), 0.0),
		MercadoPagoPixFeePercent:           parseFloat(os.Getenv("MERCADOPAGO_PIX_FEE_PERCENT"), 0.99),
		MercadoPagoPixExpirationMinutes:    expMinutes,
		MercadoPagoWebhookToleranceSeconds: parseInt(os.Getenv("MERCADOPAGO_WEBHOOK_TOLERANCE_SECONDS"), 300),
		TokenEncryptionKey:                 os.Getenv("TOKEN_ENCRYPTION_KEY"),
		MediaServiceURL:                    strings.TrimRight(getEnv("MEDIA_SERVICE_URL", "http://media:8000"), "/"),
		MediaInternalToken:                 os.Getenv("MEDIA_INTERNAL_TOKEN"),
		TrustProxyCount:                    maxInt(parseInt(os.Getenv("TRUST_PROXY_COUNT"), 0), 0),
		B2KeyID:                            os.Getenv("B2_KEY_ID"),
		B2AppKey:                           os.Getenv("B2_APP_KEY"),
		B2BucketName:                       os.Getenv("B2_BUCKET_NAME"),
		B2EndpointURL:                      os.Getenv("B2_ENDPOINT_URL"),
		TurnstileSiteKey:                   strings.TrimSpace(os.Getenv("TURNSTILE_SITE_KEY")),
		TurnstileSecretKey:                 strings.TrimSpace(os.Getenv("TURNSTILE_SECRET_KEY")),
		GoogleClientID:                     strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")),
		GoogleClientSecret:                 strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET")),
		GoogleRedirectURI:                  strings.TrimSpace(os.Getenv("GOOGLE_REDIRECT_URI")),
		EmailProvider:                      strings.ToLower(strings.TrimSpace(os.Getenv("EMAIL_PROVIDER"))),
		EmailFrom:                          strings.TrimSpace(os.Getenv("EMAIL_FROM")),
		ResendAPIKey:                       strings.TrimSpace(os.Getenv("RESEND_API_KEY")),
		SMTPHost:                           strings.TrimSpace(os.Getenv("SMTP_HOST")),
		SMTPPort:                           parseInt(os.Getenv("SMTP_PORT"), 587),
		SMTPUser:                           strings.TrimSpace(os.Getenv("SMTP_USER")),
		SMTPPass:                           os.Getenv("SMTP_PASS"),
		PublicBaseURL:                      strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), "/"),
		MaxBodyBytes:                       10 * 1024 * 1024, // 10 MB
		AdminPort:                          getEnv("ADMIN_PORT", "9090"),
		AdminUsername:                      strings.TrimSpace(os.Getenv("ADMIN_USERNAME")),
		AdminPassword:                      os.Getenv("ADMIN_PASSWORD"),
		AdminAllowedCIDRs:                  getEnv("ADMIN_ALLOWED_CIDRS", "100.64.0.0/10,fd7a:115c:a1e0::/48,127.0.0.0/8,::1/128,172.16.0.0/12"),
	}
}

// Validate enforces the invariants required to run safely in production. It is
// called at startup so a missing or insecure setting fails fast instead of
// surfacing as a runtime auth/payment failure.
func (c Config) Validate() error {
	var problems []string

	switch {
	case strings.TrimSpace(c.SecretKey) == "":
		problems = append(problems, "SECRET_KEY is required")
	case c.SecretKey == "dev-insecure-change-me":
		problems = append(problems, "SECRET_KEY must not use the insecure default value")
	case len(c.SecretKey) < 32:
		problems = append(problems, "SECRET_KEY must be at least 32 characters")
	}

	if strings.TrimSpace(c.DatabaseURL) == "" {
		problems = append(problems, "DATABASE_URL is required")
	}

	if strings.TrimSpace(c.MediaServiceURL) == "" {
		problems = append(problems, "MEDIA_SERVICE_URL is required")
	}

	if len(strings.TrimSpace(c.MediaInternalToken)) < 16 {
		problems = append(problems, "MEDIA_INTERNAL_TOKEN is required (at least 16 characters)")
	}

	if strings.TrimSpace(c.TokenEncryptionKey) == "" {
		problems = append(problems, "TOKEN_ENCRYPTION_KEY is required to encrypt Mercado Pago OAuth tokens")
	} else if err := security.ValidateFernetKey(c.TokenEncryptionKey); err != nil {
		problems = append(problems, "TOKEN_ENCRYPTION_KEY is invalid: "+err.Error())
	}

	// Payment credentials are optional for deployments that only use free
	// tickets, but a partially configured provider is always a mistake.
	if c.PaymentProvider == "abacatepay" {
		if strings.TrimSpace(c.AbacateAPIKey) == "" {
			problems = append(problems, "ABACATE_API_KEY is required when PAYMENT_PROVIDER=abacatepay")
		}
		if strings.TrimSpace(c.AbacateWebhookSecret) == "" {
			problems = append(problems, "ABACATE_WEBHOOK_SECRET is required when PAYMENT_PROVIDER=abacatepay")
		}
	}

	if c.PaymentProvider == "mercadopago" {
		mpConfigured := []string{
			c.MercadoPagoClientID,
			c.MercadoPagoClientSecret,
			c.MercadoPagoRedirectURI,
		}
		anySet := false
		for _, v := range mpConfigured {
			if strings.TrimSpace(v) != "" {
				anySet = true
			}
		}
		if anySet {
			for name, v := range map[string]string{
				"MERCADOPAGO_CLIENT_ID":      c.MercadoPagoClientID,
				"MERCADOPAGO_CLIENT_SECRET":  c.MercadoPagoClientSecret,
				"MERCADOPAGO_REDIRECT_URI":   c.MercadoPagoRedirectURI,
				"MERCADOPAGO_WEBHOOK_SECRET": c.MercadoPagoWebhookSecret,
			} {
				if strings.TrimSpace(v) == "" {
					problems = append(problems, name+" is required when Mercado Pago is configured")
				}
			}
		}
	}

	if (strings.TrimSpace(c.AdminUsername) != "") != (strings.TrimSpace(c.AdminPassword) != "") {
		problems = append(problems, "ADMIN_USERNAME and ADMIN_PASSWORD must both be set when admin panel is enabled")
	}
	if c.IsAdminEnabled() {
		validCIDR := 0
		for _, part := range strings.Split(c.AdminAllowedCIDRs, ",") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			if _, _, err := net.ParseCIDR(p); err != nil {
				problems = append(problems, "ADMIN_ALLOWED_CIDRS contains invalid CIDR: "+p)
			} else {
				validCIDR++
			}
		}
		if validCIDR == 0 {
			problems = append(problems, "ADMIN_ALLOWED_CIDRS must contain at least one valid CIDR when admin panel is enabled")
		}
	}

	if c.TurnstileSiteKey != "" || c.TurnstileSecretKey != "" {
		if c.TurnstileSiteKey == "" {
			problems = append(problems, "TURNSTILE_SITE_KEY is required when Turnstile is configured")
		}
		if c.TurnstileSecretKey == "" {
			problems = append(problems, "TURNSTILE_SECRET_KEY is required when Turnstile is configured")
		}
	}

	if c.GoogleClientID != "" || c.GoogleClientSecret != "" || c.GoogleRedirectURI != "" {
		for name, v := range map[string]string{
			"GOOGLE_CLIENT_ID":     c.GoogleClientID,
			"GOOGLE_CLIENT_SECRET": c.GoogleClientSecret,
			"GOOGLE_REDIRECT_URI":  c.GoogleRedirectURI,
		} {
			if v == "" {
				problems = append(problems, name+" is required when Google OAuth is configured")
			}
		}
	}

	switch c.EmailProvider {
	case "":
		// Email delivery is optional; when unset, orders still work via direct link.
	case "resend":
		if c.ResendAPIKey == "" {
			problems = append(problems, "RESEND_API_KEY is required when EMAIL_PROVIDER=resend")
		}
		if c.EmailFrom == "" {
			problems = append(problems, "EMAIL_FROM is required when EMAIL_PROVIDER=resend")
		}
	case "smtp":
		if c.SMTPHost == "" {
			problems = append(problems, "SMTP_HOST is required when EMAIL_PROVIDER=smtp")
		}
		if c.SMTPPort <= 0 || c.SMTPPort > 65535 {
			problems = append(problems, "SMTP_PORT must be between 1 and 65535 when EMAIL_PROVIDER=smtp")
		}
		if c.EmailFrom == "" {
			problems = append(problems, "EMAIL_FROM is required when EMAIL_PROVIDER=smtp")
		}
	default:
		problems = append(problems, "EMAIL_PROVIDER must be 'resend', 'smtp', or empty")
	}

	if len(problems) > 0 {
		return fmt.Errorf("invalid configuration:\n- %s", strings.Join(problems, "\n- "))
	}
	return nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func parseBool(v string, fallback bool) bool {
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func parseInt(v string, fallback int) int {
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return n
}

func parseFloat(v string, fallback float64) float64 {
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return fallback
	}
	return f
}
