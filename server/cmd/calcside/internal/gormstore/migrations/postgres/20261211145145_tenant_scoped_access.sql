-- Expand-only migration: add owning workspace_id to shares and executions
-- (backfilled from instances) plus composite (workspace_id, id) indexes for
-- workspace-scoped tenant reads/writes and narrow tenant-locator queries.

ALTER TABLE shares ADD COLUMN workspace_id text NOT NULL DEFAULT '';
UPDATE shares
SET workspace_id = COALESCE(
  (SELECT instances.workspace_id FROM instances WHERE instances.id = shares.instance_id),
  ''
)
WHERE workspace_id = '';
CREATE INDEX idx_shares_ws_instance_user ON shares (workspace_id, instance_id, user_id);

ALTER TABLE executions ADD COLUMN workspace_id text NOT NULL DEFAULT '';
UPDATE executions
SET workspace_id = COALESCE(
  (SELECT instances.workspace_id FROM instances WHERE instances.id = executions.instance_id),
  ''
)
WHERE workspace_id = '';
CREATE INDEX idx_executions_ws_id ON executions (workspace_id, id);
CREATE INDEX idx_executions_ws_instance_created ON executions (workspace_id, instance_id, created_at);

CREATE INDEX idx_instances_ws_id ON instances (workspace_id, id);
CREATE INDEX idx_api_keys_ws_id ON api_keys (workspace_id, id);
CREATE INDEX idx_policies_ws_id ON policies (workspace_id, id);
CREATE INDEX idx_llm_providers_ws_id ON llm_providers (workspace_id, id);
CREATE INDEX idx_secrets_ws_id ON secrets (workspace_id, id);
CREATE INDEX idx_runs_ws_id ON runs (workspace_id, id);
CREATE INDEX idx_interrupts_ws_id ON interrupts (workspace_id, id);
CREATE INDEX idx_modules_ws_id ON modules (workspace_id, id);
CREATE INDEX idx_module_versions_ws_module ON module_versions (workspace_id, module_id, version);
