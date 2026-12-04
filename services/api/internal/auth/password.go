package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/pbkdf2"
	"golang.org/x/crypto/scrypt"
)

const (
	MinPasswordLength = 8
	// bcrypt rejects inputs longer than 72 bytes.
	MaxPasswordBytes = 72
)

// ValidatePassword returns a user-facing error message, or an empty string when
// the password is acceptable.
func ValidatePassword(password string) string {
	if len(password) < MinPasswordLength {
		return "A senha deve ter pelo menos 8 caracteres."
	}
	if len([]byte(password)) > MaxPasswordBytes {
		return "A senha deve ter no máximo 72 caracteres."
	}
	return ""
}

func HashPassword(password string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(b), nil
}

// VerifyPassword supports bcrypt (Go) and legacy Werkzeug scrypt / pbkdf2:sha256 hashes.
func VerifyPassword(password, encodedHash string) bool {
	if strings.HasPrefix(encodedHash, "$2a$") || strings.HasPrefix(encodedHash, "$2b$") || strings.HasPrefix(encodedHash, "$2y$") {
		return bcrypt.CompareHashAndPassword([]byte(encodedHash), []byte(password)) == nil
	}
	if strings.HasPrefix(encodedHash, "scrypt:") {
		return verifyWerkzeugScrypt(password, encodedHash)
	}
	if strings.HasPrefix(encodedHash, "pbkdf2:sha256:") {
		return verifyWerkzeugPBKDF2(password, encodedHash)
	}
	return false
}

func verifyWerkzeugScrypt(password, encoded string) bool {
	parts := strings.SplitN(encoded, "$", 3)
	if len(parts) != 3 {
		return false
	}
	methodParts := strings.Split(parts[0], ":")
	if len(methodParts) != 4 {
		return false
	}
	n, err1 := strconv.Atoi(methodParts[1])
	r, err2 := strconv.Atoi(methodParts[2])
	p, err3 := strconv.Atoi(methodParts[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	expected, err := hex.DecodeString(parts[2])
	if err != nil {
		return false
	}
	dk, err := scrypt.Key([]byte(password), []byte(parts[1]), n, r, p, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(dk, expected) == 1
}

func verifyWerkzeugPBKDF2(password, encoded string) bool {
	parts := strings.SplitN(encoded, "$", 3)
	if len(parts) != 3 {
		return false
	}
	methodParts := strings.Split(parts[0], ":")
	if len(methodParts) != 3 {
		return false
	}
	iters, err := strconv.Atoi(methodParts[2])
	if err != nil || iters <= 0 {
		return false
	}
	expected, err := hex.DecodeString(parts[2])
	if err != nil {
		return false
	}
	dk := pbkdf2.Key([]byte(password), []byte(parts[1]), iters, len(expected), sha256.New)
	return subtle.ConstantTimeCompare(dk, expected) == 1
}
