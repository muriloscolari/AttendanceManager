package security

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func generateTestFernetKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.URLEncoding.EncodeToString(b)
}

func TestFernetEncryptDecryptRoundTrip(t *testing.T) {
	key := generateTestFernetKey(t)
	secret := "APP_USR-1234567890-abcdef-token"

	enc, err := EncryptSecret(key, secret)
	if err != nil {
		t.Fatalf("EncryptSecret failed: %v", err)
	}
	if enc == secret || !strings.HasPrefix(enc, "gAAA") {
		t.Fatalf("unexpected Fernet token format: %q", enc)
	}

	dec, err := DecryptSecret(key, enc)
	if err != nil {
		t.Fatalf("DecryptSecret failed: %v", err)
	}
	if dec != secret {
		t.Fatalf("got %q, want %q", dec, secret)
	}
}

func TestFernetFailures(t *testing.T) {
	key1 := generateTestFernetKey(t)
	key2 := generateTestFernetKey(t)

	if _, err := EncryptSecret("", "abc"); err == nil {
		t.Fatal("expected error for missing key")
	}
	if _, err := EncryptSecret("not-a-valid-key", "abc"); err == nil {
		t.Fatal("expected error for invalid key")
	}

	enc, err := EncryptSecret(key1, "sensitive-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptSecret(key2, enc); err == nil {
		t.Fatal("expected error decrypting with wrong key")
	}
	tampered := enc[:len(enc)-4] + "AAAA"
	if _, err := DecryptSecret(key1, tampered); err == nil {
		t.Fatal("expected error decrypting tampered token")
	}
}
