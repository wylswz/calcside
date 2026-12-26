CREATE TABLE application_triggers (
  id text NOT NULL,
  workspace_id text NOT NULL,
  application_id text NOT NULL,
  user_id text NOT NULL,
  name text NOT NULL,
  provider text NOT NULL,
  mode text NOT NULL DEFAULT 'webhook',
  connection_id text NOT NULL DEFAULT '',
  config text NOT NULL DEFAULT '{}',
  encrypted_secret bytea NULL,
  cursor text NOT NULL DEFAULT '',
  enabled boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  PRIMARY KEY (id)
);
CREATE UNIQUE INDEX idx_application_triggers_app_name ON application_triggers (application_id, name);
CREATE INDEX idx_application_triggers_workspace ON application_triggers (workspace_id, application_id);

CREATE TABLE trigger_deliveries (
  id text NOT NULL,
  trigger_id text NOT NULL,
  workspace_id text NOT NULL,
  application_id text NOT NULL,
  delivery_id text NOT NULL,
  event_type text NOT NULL DEFAULT '',
  status text NOT NULL,
  run_id text NOT NULL DEFAULT '',
  error_message text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL,
  PRIMARY KEY (id)
);
CREATE UNIQUE INDEX idx_trigger_deliveries_dedup ON trigger_deliveries (trigger_id, delivery_id);
CREATE INDEX idx_trigger_deliveries_trigger_created ON trigger_deliveries (trigger_id, created_at DESC);
