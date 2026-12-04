CREATE TABLE IF NOT EXISTS "user" (
    id SERIAL PRIMARY KEY,
    username VARCHAR(80) UNIQUE NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    email VARCHAR(120) UNIQUE NOT NULL,
    tax_id VARCHAR(20) UNIQUE,
    cellphone VARCHAR(20)
);

CREATE TABLE IF NOT EXISTS party (
    id SERIAL PRIMARY KEY,
    name VARCHAR(120) NOT NULL,
    party_code VARCHAR(6) UNIQUE NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    user_id INTEGER NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    logo_filename VARCHAR(255),
    shareable_link_id VARCHAR(32) UNIQUE NOT NULL,
    public_description TEXT,
    show_guest_count BOOLEAN NOT NULL DEFAULT TRUE,
    share_code VARCHAR(8) UNIQUE NOT NULL,
    ticket_price DOUBLE PRECISION NOT NULL DEFAULT 0.0,
    ticket_price_cents BIGINT NOT NULL DEFAULT 0,
    allow_public_purchase BOOLEAN NOT NULL DEFAULT FALSE,
    location VARCHAR(255),
    event_date DATE,
    event_time TIME,
    invite_font VARCHAR(100) NOT NULL DEFAULT 'Montserrat-Regular'
);

ALTER TABLE party ADD COLUMN IF NOT EXISTS ticket_price_cents BIGINT NOT NULL DEFAULT 0;

UPDATE party
SET ticket_price_cents = ROUND(ticket_price * 100)::BIGINT
WHERE ticket_price_cents = 0 AND ticket_price > 0;

CREATE TABLE IF NOT EXISTS party_collaborators (
    user_id INTEGER NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    party_id INTEGER NOT NULL REFERENCES party(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, party_id)
);

CREATE TABLE IF NOT EXISTS guest (
    id SERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    qr_hash VARCHAR(64) UNIQUE NOT NULL,
    entered BOOLEAN NOT NULL DEFAULT FALSE,
    check_in_time TIMESTAMPTZ,
    party_id INTEGER NOT NULL REFERENCES party(id) ON DELETE CASCADE,
    added_by_user_id INTEGER NOT NULL REFERENCES "user"(id),
    payment_status VARCHAR(30) NOT NULL DEFAULT 'not_applicable',
    payment_provider VARCHAR(30) NOT NULL DEFAULT 'abacatepay',
    payment_charge_id VARCHAR(120) UNIQUE,
    payment_token VARCHAR(64) UNIQUE,
    pix_qr_code_filename VARCHAR(255),
    pix_emv_code TEXT,
    pix_created_at TIMESTAMPTZ,
    pix_expires_at TIMESTAMPTZ,
    payment_ticket_url VARCHAR(512),
    payment_idempotency_key VARCHAR(64),
    purchase_link_id VARCHAR(64) UNIQUE,
    purchased_by_user_id INTEGER REFERENCES "user"(id),
    purchase_price DOUBLE PRECISION,
    purchase_price_cents BIGINT
);

CREATE TABLE IF NOT EXISTS mercado_pago_account (
    id SERIAL PRIMARY KEY,
    user_id INTEGER UNIQUE NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    mp_user_id VARCHAR(64) UNIQUE NOT NULL,
    mp_email VARCHAR(120),
    mp_nickname VARCHAR(120),
    public_key VARCHAR(255),
    access_token_encrypted TEXT NOT NULL,
    refresh_token_encrypted TEXT NOT NULL,
    scope TEXT,
    live_mode BOOLEAN NOT NULL DEFAULT TRUE,
    token_expires_at TIMESTAMPTZ NOT NULL,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    connected_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE guest ADD COLUMN IF NOT EXISTS purchase_price_cents BIGINT;
ALTER TABLE guest ADD COLUMN IF NOT EXISTS payment_provider VARCHAR(30) NOT NULL DEFAULT 'abacatepay';
ALTER TABLE guest ADD COLUMN IF NOT EXISTS payment_token VARCHAR(64);
ALTER TABLE guest ADD COLUMN IF NOT EXISTS pix_expires_at TIMESTAMPTZ;
ALTER TABLE guest ADD COLUMN IF NOT EXISTS payment_ticket_url VARCHAR(512);
ALTER TABLE guest ADD COLUMN IF NOT EXISTS payment_idempotency_key VARCHAR(64);

UPDATE guest
SET purchase_price_cents = ROUND(purchase_price * 100)::BIGINT
WHERE purchase_price_cents IS NULL AND purchase_price IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_guest_party_id ON guest(party_id);
CREATE INDEX IF NOT EXISTS idx_guest_qr_hash ON guest(qr_hash);
CREATE INDEX IF NOT EXISTS idx_guest_payment_charge_id ON guest(payment_charge_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_guest_payment_token ON guest(payment_token) WHERE payment_token IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_guest_purchased_by_user_id ON guest(purchased_by_user_id);
CREATE INDEX IF NOT EXISTS idx_party_user_id ON party(user_id);
CREATE INDEX IF NOT EXISTS idx_party_shareable_link_id ON party(shareable_link_id);
CREATE INDEX IF NOT EXISTS idx_mp_account_mp_user_id ON mercado_pago_account(mp_user_id);

-- Refresh token rotation/revocation. Only a hash-friendly opaque id is stored,
-- never the token itself.
CREATE TABLE IF NOT EXISTS refresh_session (
    id SERIAL PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    token_id VARCHAR(64) UNIQUE NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_refresh_session_user_id ON refresh_session(user_id);
CREATE INDEX IF NOT EXISTS idx_refresh_session_expires_at ON refresh_session(expires_at);
