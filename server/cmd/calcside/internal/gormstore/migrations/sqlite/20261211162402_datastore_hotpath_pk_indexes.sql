-- Schema hardening: add primary key to application_releases and indexes
-- for hot-path reads and retention pruning.
CREATE TABLE application_releases_new (
    application_id  text NOT NULL,
    workspace_id    text NOT NULL,
    seq             bigint NOT NULL,
    release_id      text NOT NULL,
    draft_version   bigint NOT NULL,
    published_by    text NOT NULL,
    note            text NOT NULL DEFAULT '',
    published_at    datetime NOT NULL,
    rollback_of_seq bigint NULL,
    PRIMARY KEY (application_id, seq)
);
INSERT INTO application_releases_new (
    application_id, workspace_id, seq, release_id, draft_version, published_by, note, published_at, rollback_of_seq
)
SELECT application_id, workspace_id, seq, release_id, draft_version, published_by, note, published_at, rollback_of_seq
FROM application_releases;
DROP TABLE application_releases;
ALTER TABLE application_releases_new RENAME TO application_releases;
CREATE INDEX idx_application_releases_ws_app ON application_releases (workspace_id, application_id);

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
