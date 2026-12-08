package auth

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

type contextKey string

const userContextKey contextKey = "current_user"

type UserFinder interface {
	GetUserByID(ctx context.Context, id int64) (*models.User, error)
}

// SessionValidator is an optional capability of a UserFinder. When present, an
// access token carrying a session id is only accepted while its refresh session
// is still active, so logout and rotation revoke access tokens immediately.
type SessionValidator interface {
	IsRefreshSessionActive(ctx context.Context, userID int64, tokenID string) (bool, error)
}

func UserFromContext(ctx context.Context) *models.User {
	u, _ := ctx.Value(userContextKey).(*models.User)
	return u
}

func ContextWithUser(ctx context.Context, u *models.User) context.Context {
	return context.WithValue(ctx, userContextKey, u)
}

// OptionalAuthMiddleware populates the authenticated user from Bearer header or HttpOnly cookie.
func OptionalAuthMiddleware(secret string, finder UserFinder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenStr := extractAccessToken(r)
			if tokenStr != "" {
				if claims, err := ParseToken(secret, tokenStr, "access"); err == nil {
					if user, err := finder.GetUserByID(r.Context(), claims.UserID); err == nil && claims.TokenVersion == user.TokenVersion {
						authorized := true
						if claims.SessionID != "" {
							if validator, ok := finder.(SessionValidator); ok {
								active, vErr := validator.IsRefreshSessionActive(r.Context(), user.ID, claims.SessionID)
								if vErr != nil || !active {
									authorized = false
								}
							}
						}
						if authorized {
							r = r.WithContext(ContextWithUser(r.Context(), user))
						}
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func RequireAuthPage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFromContext(r.Context()) == nil {
			target := "/auth/login?next=" + url.QueryEscape(r.URL.RequestURI())
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func RequireAuthAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFromContext(r.Context()) == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Unauthorized"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func SetAuthCookies(w http.ResponseWriter, pair TokenPair, secure bool) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is enabled in production via config
		Name:     AccessCookieName,
		Value:    pair.AccessToken,
		Path:     "/",
		MaxAge:   int(AccessTokenTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is enabled in production via config
		Name:     RefreshCookieName,
		Value:    pair.RefreshToken,
		Path:     "/",
		MaxAge:   int(RefreshTokenTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

func ClearAuthCookies(w http.ResponseWriter, secure bool) {
	for _, name := range []string{AccessCookieName, RefreshCookieName} {
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is enabled in production via config
			Name:     name,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
		})
	}
}

func extractAccessToken(r *http.Request) string {
	if authHeader := r.Header.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	}
	if c, err := r.Cookie(AccessCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}
