-- Support Google OAuth 2.0 / OIDC login and passwordless Google accounts.
ALTER TABLE "user" ADD COLUMN IF NOT EXISTS google_sub VARCHAR(255);
ALTER TABLE "user" ALTER COLUMN password_hash DROP NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_user_google_sub
    ON "user"(google_sub)
    WHERE google_sub IS NOT NULL;
