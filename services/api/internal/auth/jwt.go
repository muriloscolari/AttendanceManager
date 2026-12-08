package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	AccessCookieName  = "qrpass_access"
	RefreshCookieName = "qrpass_refresh"
	AccessTokenTTL    = 24 * time.Hour
	RefreshTokenTTL   = 30 * 24 * time.Hour
)

type Claims struct {
	UserID       int64  `json:"uid"`
	Username     string `json:"username"`
	TokenType    string `json:"typ"`
	TokenVersion int64  `json:"tv,omitempty"`
	// SessionID binds an access token to the refresh session it was issued
	// with, so revoking that session (logout, rotation) also invalidates the
	// access token instead of leaving it valid until it expires.
	SessionID string `json:"sid,omitempty"`
	jwt.RegisteredClaims
}

type TokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	// RefreshJTI is the identifier persisted server-side so the refresh token
	// can be rotated and revoked. It is not part of the JSON response.
	RefreshJTI string `json:"-"`
}

func newTokenID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func GenerateTokenPair(secret string, userID int64, username string, tokenVersion ...int64) (TokenPair, error) {
	var tv int64
	if len(tokenVersion) > 0 {
		tv = tokenVersion[0]
	}
	now := time.Now()
	jti, err := newTokenID()
	if err != nil {
		return TokenPair{}, fmt.Errorf("generate refresh token id: %w", err)
	}
	accessClaims := Claims{
		UserID:       userID,
		Username:     username,
		TokenType:    "access",
		TokenVersion: tv,
		SessionID:    jti,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(AccessTokenTTL)),
		},
	}
	accessTok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims).SignedString([]byte(secret))
	if err != nil {
		return TokenPair{}, fmt.Errorf("sign access token: %w", err)
	}

	refreshClaims := Claims{
		UserID:    userID,
		Username:  username,
		TokenType: "refresh",
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        jti,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(RefreshTokenTTL)),
		},
	}
	refreshTok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, refreshClaims).SignedString([]byte(secret))
	if err != nil {
		return TokenPair{}, fmt.Errorf("sign refresh token: %w", err)
	}

	return TokenPair{
		AccessToken:  accessTok,
		RefreshToken: refreshTok,
		TokenType:    "Bearer",
		ExpiresIn:    int64(AccessTokenTTL.Seconds()),
		RefreshJTI:   jti,
	}, nil
}

func ParseToken(secret, tokenStr, expectedType string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return []byte(secret), nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid || claims.TokenType != expectedType {
		return nil, errors.New("invalid token")
	}
	return claims, nil
}
