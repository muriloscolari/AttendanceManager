package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

type fakeUserStore struct {
	user   *models.User
	active bool
}

func (f *fakeUserStore) GetUserByID(context.Context, int64) (*models.User, error) {
	return f.user, nil
}

func (f *fakeUserStore) IsRefreshSessionActive(context.Context, int64, string) (bool, error) {
	return f.active, nil
}

func TestOptionalAuthRejectsRevokedSession(t *testing.T) {
	const secret = "01234567890123456789012345678901"
	user := &models.User{ID: 7, TokenVersion: 3}
	store := &fakeUserStore{user: user, active: true}

	pair, err := GenerateTokenPair(secret, user.ID, "user", user.TokenVersion)
	if err != nil {
		t.Fatalf("GenerateTokenPair: %v", err)
	}

	handler := OptionalAuthMiddleware(secret, store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFromContext(r.Context()) == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	status := func(token string) int {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if got := status(pair.AccessToken); got != http.StatusOK {
		t.Fatalf("active session token status = %d, want 200", got)
	}

	store.active = false
	if got := status(pair.AccessToken); got != http.StatusUnauthorized {
		t.Fatalf("revoked session token status = %d, want 401", got)
	}
}

func TestOptionalAuthAcceptsLegacyTokenWithoutSessionID(t *testing.T) {
	const secret = "01234567890123456789012345678901"
	user := &models.User{ID: 8, TokenVersion: 1}
	store := &fakeUserStore{user: user, active: false}

	// Tokens minted before the session binding rollout have no sid and must keep
	// working until they expire; only new tokens are bound to a session.
	claims := Claims{
		UserID:       user.ID,
		TokenType:    "access",
		TokenVersion: user.TokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign legacy token: %v", err)
	}

	handler := OptionalAuthMiddleware(secret, store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFromContext(r.Context()) == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy token status = %d, want 200", rec.Code)
	}
}
