-- maintenance_summary_queue: where a summary of alerts still has to go, a
-- mail address or '' for the rule's channels (package console/maintenance).
-- claim is the summary_claim of its alerts in maintenance_alert_marks.
CREATE TABLE IF NOT EXISTS maintenance_summary_queue (
    claim TEXT NOT NULL,
    rule_id BIGINT NOT NULL,
    destination TEXT NOT NULL,
    next_ms BIGINT NOT NULL,
    PRIMARY KEY (claim, destination)
);
