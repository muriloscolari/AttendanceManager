package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"time"
)

const fernetVersion byte = 0x80

// decodeFernetKey parses a 32-byte URL-safe base64 Fernet key into (signingKey, encKey).
func decodeFernetKey(rawKey string) ([]byte, []byte, error) {
	trimmed := strings.TrimSpace(rawKey)
	if trimmed == "" {
		return nil, nil, errors.New("TOKEN_ENCRYPTION_KEY not configured")
	}
	keyBytes, err := base64.URLEncoding.DecodeString(trimmed)
	if err != nil {
		keyBytes, err = base64.RawURLEncoding.DecodeString(trimmed)
	}
	if err != nil || len(keyBytes) != 32 {
		return nil, nil, errors.New("invalid TOKEN_ENCRYPTION_KEY (expected 32-byte url-safe base64 Fernet key)")
	}
	return keyBytes[:16], keyBytes[16:], nil
}

// ValidateFernetKey reports whether rawKey is a usable 32-byte url-safe base64
// Fernet key. It is used at startup so a bad key fails fast.
func ValidateFernetKey(rawKey string) error {
	_, _, err := decodeFernetKey(rawKey)
	return err
}

// EncryptSecret encrypts plaintext using the Fernet specification (AES-128-CBC + HMAC-SHA256).
func EncryptSecret(fernetKey, plaintext string) (string, error) {
	if plaintext == "" {
		return "", errors.New("empty plaintext")
	}
	signingKey, encKey, err := decodeFernetKey(fernetKey)
	if err != nil {
		return "", err
	}

	block, err := aes.NewCipher(encKey)
	if err != nil {
		return "", err
	}

	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return "", err
	}

	padded := pkcs7Pad([]byte(plaintext), aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)

	payload := make([]byte, 0, 1+8+len(iv)+len(ciphertext)+sha256.Size)
	payload = append(payload, fernetVersion)
	ts := make([]byte, 8)
	binary.BigEndian.PutUint64(ts, uint64(time.Now().Unix())) //nolint:gosec // Unix timestamp is non-negative
	payload = append(payload, ts...)
	payload = append(payload, iv...)
	payload = append(payload, ciphertext...)

	mac := hmac.New(sha256.New, signingKey)
	mac.Write(payload)
	payload = append(payload, mac.Sum(nil)...)

	return base64.URLEncoding.EncodeToString(payload), nil
}

// DecryptSecret verifies HMAC-SHA256 and decrypts a Fernet-encoded token.
func DecryptSecret(fernetKey, token string) (string, error) {
	if strings.TrimSpace(token) == "" {
		return "", errors.New("empty ciphertext")
	}
	signingKey, encKey, err := decodeFernetKey(fernetKey)
	if err != nil {
		return "", err
	}

	raw, err := base64.URLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	}
	// Minimum Fernet token: 1 (version) + 8 (ts) + 16 (iv) + 16 (min 1 AES block) + 32 (hmac) = 73 bytes.
	if err != nil || len(raw) < 73 || raw[0] != fernetVersion {
		return "", errors.New("invalid Fernet token format")
	}

	msgLen := len(raw) - sha256.Size
	msg := raw[:msgLen]
	givenMAC := raw[msgLen:]

	mac := hmac.New(sha256.New, signingKey)
	mac.Write(msg)
	if !hmac.Equal(mac.Sum(nil), givenMAC) {
		return "", errors.New("invalid Fernet token signature")
	}

	iv := msg[9 : 9+aes.BlockSize]
	ciphertext := msg[9+aes.BlockSize:]
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return "", errors.New("invalid Fernet ciphertext length")
	}

	block, err := aes.NewCipher(encKey)
	if err != nil {
		return "", err
	}
	plainPadded := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plainPadded, ciphertext)

	plain, err := pkcs7Unpad(plainPadded, aes.BlockSize)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad) //nolint:gosec // pad is bounded to 1..aes.BlockSize
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid PKCS7 padding")
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > blockSize || pad > len(data) {
		return nil, errors.New("invalid PKCS7 padding byte")
	}
	for i := len(data) - pad; i < len(data); i++ {
		if int(data[i]) != pad {
			return nil, errors.New("corrupt PKCS7 padding")
		}
	}
	return data[:len(data)-pad], nil
}
