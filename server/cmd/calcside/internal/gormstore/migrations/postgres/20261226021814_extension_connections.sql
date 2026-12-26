CREATE TABLE extension_connections (
  id text NOT NULL,
  workspace_id text NOT NULL,
  user_id text NOT NULL,
  name text NOT NULL,
  extension_family text NOT NULL,
  source text NOT NULL,
  sum text NOT NULL,
  auth_type text NOT NULL DEFAULT 'static',
  config text NOT NULL DEFAULT '{}',
  encrypted_secrets bytea NULL,
  secret_fields text NOT NULL DEFAULT '[]',
  allowed_domains text NOT NULL DEFAULT '[]',
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  PRIMARY KEY (id)
);
CREATE UNIQUE INDEX idx_extension_connections_workspace_name ON extension_connections (workspace_id, name);
CREATE INDEX idx_extension_connections_workspace_family ON extension_connections (workspace_id, extension_family);
