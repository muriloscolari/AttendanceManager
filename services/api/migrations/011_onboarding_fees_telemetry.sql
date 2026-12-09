-- 011_onboarding_fees_telemetry.sql
-- Adds user onboarding tracking & created_at, fee breakdown snapshots on
-- ticket_order and guest, and privacy-safe daily traffic telemetry tables.

ALTER TABLE "user"
    ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ADD COLUMN IF NOT EXISTS onboarding_completed_at TIMESTAMPTZ;

ALTER TABLE ticket_order
    ADD COLUMN IF NOT EXISTS service_fee_cents BIGINT,
    ADD COLUMN IF NOT EXISTS platform_fee_cents BIGINT,
    ADD COLUMN IF NOT EXISTS pix_fee_cents BIGINT;

ALTER TABLE guest
    ADD COLUMN IF NOT EXISTS service_fee_cents BIGINT,
    ADD COLUMN IF NOT EXISTS platform_fee_cents BIGINT,
    ADD COLUMN IF NOT EXISTS pix_fee_cents BIGINT;

CREATE TABLE IF NOT EXISTS site_traffic_daily (
    day DATE NOT NULL,
    path_group VARCHAR(64) NOT NULL,
    page_views BIGINT NOT NULL DEFAULT 0,
    unique_visitors BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (day, path_group)
);

CREATE TABLE IF NOT EXISTS site_visitor_daily (
    day DATE NOT NULL,
    visitor_hash VARCHAR(64) NOT NULL,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (day, visitor_hash)
);

CREATE INDEX IF NOT EXISTS idx_site_visitor_daily_day ON site_visitor_daily(day);
CREATE INDEX IF NOT EXISTS idx_user_created_at ON "user"(created_at);
CREATE INDEX IF NOT EXISTS idx_party_created_at ON party(created_at);
CREATE INDEX IF NOT EXISTS idx_ticket_order_paid_at ON ticket_order(paid_at);
