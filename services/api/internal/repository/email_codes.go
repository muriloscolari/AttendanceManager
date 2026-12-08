package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrCodeInvalid = errors.New("verification code is invalid or expired")
	ErrCodeTooMany = errors.New("too many verification attempts")
)

func HashVerificationCode(code string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(code)))
	return hex.EncodeToString(sum[:])
}

func GenerateSixDigitCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func (r *Repo) UpdateUserPassword(ctx context.Context, userID int64, passwordHash string) error {
	_, err := r.pool.Exec(ctx, `UPDATE "user" SET password_hash = $1 WHERE id = $2`, passwordHash, userID)
	return err
}

// CreateEmailCode invalidates any previous unconsumed codes for (email, purpose)
// and inserts a new 6-digit code hash with TTL.
func (r *Repo) CreateEmailCode(ctx context.Context, email, purpose, code, payloadJSON string, ttl time.Duration) error {
	norm := strings.ToLower(strings.TrimSpace(email))
	codeHash := HashVerificationCode(code)
	expiresAt := time.Now().UTC().Add(ttl)

	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE email_verification_code
			SET consumed_at = NOW()
			WHERE lower(email) = $1 AND purpose = $2 AND consumed_at IS NULL`, norm, purpose); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO email_verification_code (email, purpose, code_hash, payload_json, expires_at)
			VALUES ($1, $2, $3, $4, $5)`, norm, purpose, codeHash, nullIfEmpty(payloadJSON), expiresAt)
		return err
	})
}

// VerifyAndConsumeEmailCode checks the latest unconsumed code for (email, purpose).
// Wrong codes increment attempts (max 5). Correct codes mark consumed_at and
// return the stored payloadJSON.
func (r *Repo) VerifyAndConsumeEmailCode(ctx context.Context, email, purpose, code string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	cleanCode := strings.TrimSpace(code)
	if norm == "" || len(cleanCode) != 6 {
		return "", ErrCodeInvalid
	}
	providedHash := HashVerificationCode(cleanCode)

	var payloadOut string
	var verifyErr error
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var id int64
		var storedHash string
		var payload *string
		var attempts int
		var expiresAt time.Time

		err := tx.QueryRow(ctx, `
			SELECT id, code_hash, payload_json, attempts, expires_at
			FROM email_verification_code
			WHERE lower(email) = $1 AND purpose = $2 AND consumed_at IS NULL
			ORDER BY created_at DESC, id DESC
			LIMIT 1
			FOR UPDATE`, norm, purpose).Scan(&id, &storedHash, &payload, &attempts, &expiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCodeInvalid
		}
		if err != nil {
			return err
		}
		if !time.Now().UTC().Before(expiresAt) {
			return ErrCodeInvalid
		}
		if attempts >= 5 {
			return ErrCodeTooMany
		}

		if subtle.ConstantTimeCompare([]byte(providedHash), []byte(storedHash)) != 1 {
			if _, updErr := tx.Exec(ctx, `UPDATE email_verification_code SET attempts = attempts + 1 WHERE id = $1`, id); updErr != nil {
				return updErr
			}
			if attempts+1 >= 5 {
				verifyErr = ErrCodeTooMany
			} else {
				verifyErr = ErrCodeInvalid
			}
			return nil
		}

		if _, updErr := tx.Exec(ctx, `UPDATE email_verification_code SET consumed_at = NOW() WHERE id = $1`, id); updErr != nil {
			return updErr
		}
		if payload != nil {
			payloadOut = *payload
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if verifyErr != nil {
		return "", verifyErr
	}
	return payloadOut, nil
}

// GetPendingEmailCodePayload returns the latest active (unconsumed, unexpired)
// payload_json for (email, purpose) so a user can request a code resend.
func (r *Repo) GetPendingEmailCodePayload(ctx context.Context, email, purpose string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	var payload *string
	err := r.pool.QueryRow(ctx, `
		SELECT payload_json
		FROM email_verification_code
		WHERE lower(email) = $1 AND purpose = $2 AND consumed_at IS NULL AND expires_at > NOW()
		ORDER BY created_at DESC, id DESC
		LIMIT 1`, norm, purpose).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if payload == nil {
		return "", nil
	}
	return *payload, nil
}
