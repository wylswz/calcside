-- Expand-only schema hardening: add primary key to application_releases for
-- stable replication identity and indexes for hot-path reads and retention pruning.
ALTER TABLE application_releases
  ADD CONSTRAINT application_releases_pkey PRIMARY KEY (application_id, seq);

CREATE INDEX idx_sessions_expires_at ON sessions (expires_at);
CREATE INDEX idx_sessions_user_id ON sessions (user_id);
CREATE INDEX idx_instances_status_expires_at ON instances (status, expires_at);
CREATE INDEX idx_instances_ws_created_at ON instances (workspace_id, created_at DESC);
CREATE INDEX idx_instances_status_ended_at ON instances (status, ended_at);
CREATE INDEX idx_executions_created_at ON executions (created_at);
CREATE INDEX idx_executions_instance_created_desc ON executions (instance_id, created_at DESC, id DESC);
CREATE INDEX idx_audit_events_ts ON audit_events (ts);
CREATE INDEX idx_runs_status_ended_at ON runs (status, ended_at);
CREATE INDEX idx_interrupts_status_updated_at ON interrupts (status, updated_at);
CREATE INDEX idx_serving_replicas_state_lease ON serving_replicas (state, lease_until);
CREATE INDEX idx_workspace_changes_created_at ON workspace_changes (created_at);
