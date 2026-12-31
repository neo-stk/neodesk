CREATE INDEX IF NOT EXISTS idx_network_checks_latest ON network_checks (target_id, checked_at DESC, id DESC);
