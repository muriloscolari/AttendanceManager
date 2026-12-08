ALTER TABLE "user" ADD COLUMN IF NOT EXISTS email_verified_at TIMESTAMPTZ;
UPDATE "user" SET email_verified_at = COALESCE(email_verified_at, NOW()) WHERE email_verified_at IS NULL;
