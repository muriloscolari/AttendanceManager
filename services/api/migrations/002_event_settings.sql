-- Event-level sales controls: guest capacity and temporary sales pause.
ALTER TABLE party ADD COLUMN IF NOT EXISTS max_guests INTEGER;
ALTER TABLE party ADD COLUMN IF NOT EXISTS sales_paused BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE party ADD COLUMN IF NOT EXISTS sales_paused_until TIMESTAMPTZ;
