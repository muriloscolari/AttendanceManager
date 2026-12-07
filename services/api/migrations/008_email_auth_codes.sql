-- 6-digit email verification codes for account signup and password recovery.

CREATE TABLE IF NOT EXISTS email_verification_code (
    id BIGSERIAL PRIMARY KEY,
    email VARCHAR(120) NOT NULL,
    purpose VARCHAR(32) NOT NULL CHECK (purpose IN ('signup', 'password_reset')),
    code_hash VARCHAR(64) NOT NULL,
    payload_json TEXT,
    attempts INTEGER NOT NULL DEFAULT 0,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_email_code_lookup
    ON email_verification_code(lower(email), purpose, created_at DESC);
