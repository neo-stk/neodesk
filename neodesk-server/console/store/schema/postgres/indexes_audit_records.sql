CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_conn_record ON audit_connections(host_id, record_id) WHERE record_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_files_record ON audit_files(host_id, record_id) WHERE record_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_alarms_record ON audit_alarms(host_id, record_id) WHERE record_id IS NOT NULL;
