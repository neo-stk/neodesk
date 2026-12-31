-- alert_over on PostgreSQL: since when the condition of an alert rule holds
-- for a device without a break, by the readings of its heartbeats (package
-- console/alerts). One stretch raises one alert. condition is the rule's
-- condition the stretch began with; a changed one begins a new stretch.
CREATE TABLE IF NOT EXISTS alert_over (
    rule_id BIGINT NOT NULL,
    device_id TEXT NOT NULL,
    condition TEXT NOT NULL,
    since_ms BIGINT NOT NULL,
    PRIMARY KEY (rule_id, device_id)
);
CREATE INDEX IF NOT EXISTS idx_alert_over_device ON alert_over (device_id);
