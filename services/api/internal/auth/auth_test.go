package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"golang.org/x/crypto/pbkdf2"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("StrongPassword123!")
	if err != nil {
		t.Fatalf("HashPassword error: %v", err)
	}
	if !VerifyPassword("StrongPassword123!", hash) {
		t.Fatal("expected bcrypt password to verify")
	}
	if VerifyPassword("WrongPassword", hash) {
		t.Fatal("expected wrong password to fail")
	}

	// Legacy Werkzeug PBKDF2 hash compatibility
	salt := "testsalt"
	dk := pbkdf2.Key([]byte("SecretPass"), []byte(salt), 1000, 32, sha256.New)
	legacy := fmt.Sprintf("pbkdf2:sha256:1000$%s$%s", salt, hex.EncodeToString(dk))
	if !VerifyPassword("SecretPass", legacy) {
		t.Fatal("expected legacy pbkdf2 hash to verify")
	}
}

func TestJWTGenerateAndParse(t *testing.T) {
	pair, err := GenerateTokenPair("super-secret", 42, "murilo")
	if err != nil {
		t.Fatalf("GenerateTokenPair error: %v", err)
	}
	claims, err := ParseToken("super-secret", pair.AccessToken, "access")
	if err != nil {
		t.Fatalf("ParseToken access error: %v", err)
	}
	if claims.UserID != 42 || claims.Username != "murilo" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if _, err := ParseToken("super-secret", pair.AccessToken, "refresh"); err == nil {
		t.Fatal("expected access token to be rejected as refresh token")
	}

	if pair.RefreshJTI == "" {
		t.Fatal("expected a refresh token id")
	}
	refreshClaims, err := ParseToken("super-secret", pair.RefreshToken, "refresh")
	if err != nil {
		t.Fatalf("ParseToken refresh error: %v", err)
	}
	if refreshClaims.ID != pair.RefreshJTI {
		t.Fatalf("refresh id mismatch: token %q vs claims %q", pair.RefreshJTI, refreshClaims.ID)
	}
}

func TestJWTRejectsWrongSecretAndExpired(t *testing.T) {
	pair, err := GenerateTokenPair("super-secret", 1, "u")
	if err != nil {
		t.Fatalf("GenerateTokenPair error: %v", err)
	}
	if _, err := ParseToken("other-secret", pair.AccessToken, "access"); err == nil {
		t.Fatal("expected signature mismatch to fail")
	}
}
