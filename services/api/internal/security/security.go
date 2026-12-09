package security

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const (
	CSRFCookieName = "qrpass_csrf"
	CSRFFormField  = "csrf_token"
	CSRFHeaderName = "X-CSRFToken"
)

func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	const csp = "default-src 'self'; " +
		"script-src 'self' 'unsafe-inline' https://cdn.tailwindcss.com https://unpkg.com https://cdn.jsdelivr.net https://cdnjs.cloudflare.com https://static.cloudflareinsights.com https://challenges.cloudflare.com; " +
		"style-src 'self' 'unsafe-inline' https://cdnjs.cloudflare.com https://api.fontshare.com https://fonts.googleapis.com; " +
		"img-src 'self' data: blob: https:; " +
		"font-src 'self' data: https://cdnjs.cloudflare.com https://cdn.fontshare.com https://fonts.gstatic.com; " +
		"connect-src 'self' https://cloudflareinsights.com https://challenges.cloudflare.com; media-src 'self' blob:; worker-src 'self' blob:; " +
		"frame-src https://challenges.cloudflare.com; " +
		"frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'"

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=()")
		h.Set("X-Permitted-Cross-Domain-Policies", "none")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Content-Security-Policy", csp)
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		if isSensitivePath(r.URL.Path) {
			h.Set("Cache-Control", "no-store, max-age=0")
			h.Set("Pragma", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

// sensitivePrefixes never get stored by browsers, CDNs or proxies because they
// may contain payment tokens, tickets or personal data.
var sensitivePrefixes = []string{
	"/dashboard",
	"/quickstart",
	"/my_invitations",
	"/complete_profile",
	"/party/",
	"/payment/",
	"/show_ticket_payment/",
	"/show_ticket_order/",
	"/tickets/",
	"/buy_ticket/",
	"/integrations/",
	"/oauth/mercadopago/",
	"/auth/google/",
	"/scanner",
	"/api/v1/",
}

func isSensitivePath(path string) bool {
	for _, prefix := range sensitivePrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func MaxBodyMiddleware(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			next.ServeHTTP(w, r)
		})
	}
}

// SafeRedirectTarget aceita apenas URLs relativas ou do mesmo host (anti open redirect).
func SafeRedirectTarget(target, requestHost, fallback string) string {
	if target == "" {
		return fallback
	}
	for _, r := range target {
		if r < 0x20 || r == 0x7f {
			return fallback
		}
	}
	if strings.ContainsRune(target, '\\') {
		return fallback
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return fallback
	}
	if parsed.Scheme != "" || parsed.Host != "" {
		if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host != requestHost {
			return fallback
		}
		return target
	}
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return fallback
	}
	return target
}

func GenerateCSRFToken(secret string) string {
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	nonceStr := base64.RawURLEncoding.EncodeToString(nonce)
	sig := signCSRF(secret, nonceStr)
	return nonceStr + "." + sig
}

func signCSRF(secret, nonceStr string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(nonceStr))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func ValidateCSRFToken(secret, token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	expected := signCSRF(secret, parts[0])
	return subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expected)) == 1
}

// EnsureCSRFCookie guarantees a CSRF cookie exists for GET requests and returns its token.
func EnsureCSRFCookie(w http.ResponseWriter, r *http.Request, secret string, secure bool) string {
	if c, err := r.Cookie(CSRFCookieName); err == nil && ValidateCSRFToken(secret, c.Value) {
		return c.Value
	}
	token := GenerateCSRFToken(secret)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is configured by the caller
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	return token
}

// CSRFMiddleware validates CSRF tokens for browser-based state-changing requests.
// Requests using Authorization: Bearer (mobile API clients) or exempt paths skip CSRF.
func CSRFMiddleware(secret string, exemptPrefixes ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			for _, prefix := range exemptPrefixes {
				if strings.HasPrefix(r.URL.Path, prefix) {
					next.ServeHTTP(w, r)
					return
				}
			}
			if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				next.ServeHTTP(w, r)
				return
			}

			cookie, err := r.Cookie(CSRFCookieName)
			if err != nil || !ValidateCSRFToken(secret, cookie.Value) {
				http.Error(w, "Bad Request: CSRF token missing or invalid", http.StatusBadRequest)
				return
			}

			provided := r.Header.Get(CSRFHeaderName)
			if provided == "" {
				if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
					if err := r.ParseMultipartForm(12 << 20); err != nil { //nolint:gosec // bounded by MaxBodyMiddleware
						var maxErr *http.MaxBytesError
						if errors.As(err, &maxErr) {
							http.Error(w, "Arquivo muito grande (limite de 10 MB).", http.StatusRequestEntityTooLarge)
							return
						}
					}
				}
				provided = r.FormValue(CSRFFormField)
			}
			if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(cookie.Value)) != 1 {
				http.Error(w, "Bad Request: CSRF token mismatch", http.StatusBadRequest)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
