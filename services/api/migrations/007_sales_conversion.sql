-- Ticket tiers (lots/types), promo coupons/promoters, and guest checkout support.

CREATE TABLE IF NOT EXISTS ticket_tier (
    id BIGSERIAL PRIMARY KEY,
    party_id INTEGER NOT NULL REFERENCES party(id) ON DELETE CASCADE,
    name VARCHAR(120) NOT NULL,
    description VARCHAR(255),
    price_cents BIGINT NOT NULL CHECK (price_cents >= 0),
    max_quantity INTEGER CHECK (max_quantity IS NULL OR max_quantity > 0),
    starts_at TIMESTAMPTZ,
    ends_at TIMESTAMPTZ,
    activates_after_tier_id BIGINT REFERENCES ticket_tier(id) ON DELETE SET NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_ticket_tier_no_self_chain CHECK (activates_after_tier_id IS NULL OR activates_after_tier_id <> id)
);

CREATE INDEX IF NOT EXISTS idx_ticket_tier_party_id ON ticket_tier(party_id, sort_order, id);

CREATE TABLE IF NOT EXISTS promo_coupon (
    id BIGSERIAL PRIMARY KEY,
    party_id INTEGER NOT NULL REFERENCES party(id) ON DELETE CASCADE,
    code VARCHAR(40) NOT NULL,
    promoter_name VARCHAR(100),
    discount_type VARCHAR(16) NOT NULL DEFAULT 'none' CHECK (discount_type IN ('none', 'percent', 'fixed_cents')),
    discount_value BIGINT NOT NULL DEFAULT 0 CHECK (discount_value >= 0),
    max_uses INTEGER CHECK (max_uses IS NULL OR max_uses > 0),
    starts_at TIMESTAMPTZ,
    ends_at TIMESTAMPTZ,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_promo_coupon_party_code
    ON promo_coupon(party_id, upper(code));

CREATE TABLE IF NOT EXISTS promo_coupon_tier (
    coupon_id BIGINT NOT NULL REFERENCES promo_coupon(id) ON DELETE CASCADE,
    tier_id BIGINT NOT NULL REFERENCES ticket_tier(id) ON DELETE CASCADE,
    PRIMARY KEY (coupon_id, tier_id)
);

ALTER TABLE ticket_order ALTER COLUMN buyer_user_id DROP NOT NULL;
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS buyer_name VARCHAR(120);
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS buyer_email VARCHAR(120);
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS buyer_tax_id VARCHAR(20);
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS buyer_cellphone VARCHAR(20);
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS manage_token VARCHAR(64);
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS subtotal_cents BIGINT NOT NULL DEFAULT 0;
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS discount_cents BIGINT NOT NULL DEFAULT 0;
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS coupon_id BIGINT REFERENCES promo_coupon(id) ON DELETE SET NULL;
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS coupon_code_snapshot VARCHAR(40);
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS promoter_name_snapshot VARCHAR(100);
ALTER TABLE ticket_order ADD COLUMN IF NOT EXISTS email_sent_at TIMESTAMPTZ;

UPDATE ticket_order
SET subtotal_cents = total_price_cents
WHERE subtotal_cents = 0 AND total_price_cents > 0;

CREATE INDEX IF NOT EXISTS idx_ticket_order_coupon_id
    ON ticket_order(coupon_id) WHERE coupon_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_ticket_order_buyer_email
    ON ticket_order(lower(buyer_email)) WHERE buyer_email IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_ticket_order_one_pending_per_email
    ON ticket_order(party_id, lower(buyer_email))
    WHERE payment_status = 'pending' AND buyer_user_id IS NULL AND buyer_email IS NOT NULL;

CREATE TABLE IF NOT EXISTS ticket_order_item (
    id BIGSERIAL PRIMARY KEY,
    order_id BIGINT NOT NULL REFERENCES ticket_order(id) ON DELETE CASCADE,
    tier_id BIGINT REFERENCES ticket_tier(id) ON DELETE SET NULL,
    tier_name_snapshot VARCHAR(120) NOT NULL,
    unit_price_cents BIGINT NOT NULL CHECK (unit_price_cents >= 0),
    quantity INTEGER NOT NULL CHECK (quantity > 0)
);

CREATE INDEX IF NOT EXISTS idx_ticket_order_item_order_id ON ticket_order_item(order_id);

ALTER TABLE guest ADD COLUMN IF NOT EXISTS ticket_tier_id BIGINT REFERENCES ticket_tier(id) ON DELETE SET NULL;
ALTER TABLE guest ADD COLUMN IF NOT EXISTS ticket_tier_name VARCHAR(120);

CREATE INDEX IF NOT EXISTS idx_guest_ticket_tier_id
    ON guest(ticket_tier_id) WHERE ticket_tier_id IS NOT NULL;
