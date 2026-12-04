-- A ticket order owns one Pix charge and can contain several guests. This lets
-- a buyer purchase tickets for family members in a single payment while the
-- legacy single-guest flow keeps working (order_id stays NULL).
CREATE TABLE IF NOT EXISTS ticket_order (
    id BIGSERIAL PRIMARY KEY,
    party_id INTEGER NOT NULL REFERENCES party(id) ON DELETE CASCADE,
    buyer_user_id INTEGER NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    public_token VARCHAR(64) UNIQUE NOT NULL,
    quantity INTEGER NOT NULL CHECK (quantity > 0 AND quantity <= 50),
    unit_price_cents BIGINT NOT NULL,
    total_price_cents BIGINT NOT NULL,
    payment_status VARCHAR(30) NOT NULL DEFAULT 'pending',
    payment_provider VARCHAR(30) NOT NULL,
    payment_charge_id VARCHAR(120),
    payment_token VARCHAR(64),
    pix_qr_code_filename VARCHAR(255),
    pix_emv_code TEXT,
    pix_created_at TIMESTAMPTZ,
    pix_expires_at TIMESTAMPTZ,
    payment_ticket_url VARCHAR(512),
    payment_idempotency_key VARCHAR(64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    paid_at TIMESTAMPTZ
);

ALTER TABLE guest ADD COLUMN IF NOT EXISTS order_id BIGINT
    REFERENCES ticket_order(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_guest_order_id ON guest(order_id);
CREATE INDEX IF NOT EXISTS idx_ticket_order_party_id ON ticket_order(party_id);
CREATE INDEX IF NOT EXISTS idx_ticket_order_buyer_user_id ON ticket_order(buyer_user_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ticket_order_payment_charge_id
    ON ticket_order(payment_charge_id) WHERE payment_charge_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_ticket_order_payment_token
    ON ticket_order(payment_token) WHERE payment_token IS NOT NULL;
-- Avoid accidental duplicate orders from double submits while one Pix is open.
CREATE UNIQUE INDEX IF NOT EXISTS idx_ticket_order_one_pending_per_buyer
    ON ticket_order(party_id, buyer_user_id) WHERE payment_status = 'pending';
