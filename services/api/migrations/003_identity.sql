-- Replace the public username with first/last name while keeping the legacy
-- username column for backward compatibility and historical display.
ALTER TABLE "user" ADD COLUMN IF NOT EXISTS first_name VARCHAR(80);
ALTER TABLE "user" ADD COLUMN IF NOT EXISTS last_name VARCHAR(80);

UPDATE "user"
SET first_name = CASE
        WHEN position(' ' in username) > 0 THEN split_part(username, ' ', 1)
        ELSE username
    END,
    last_name = CASE
        WHEN position(' ' in username) > 0
            THEN NULLIF(trim(substring(username from position(' ' in username) + 1)), '')
        ELSE NULL
    END
WHERE first_name IS NULL AND username IS NOT NULL;

ALTER TABLE "user" ALTER COLUMN username DROP NOT NULL;
ALTER TABLE "user" DROP CONSTRAINT IF EXISTS "user_username_key";
