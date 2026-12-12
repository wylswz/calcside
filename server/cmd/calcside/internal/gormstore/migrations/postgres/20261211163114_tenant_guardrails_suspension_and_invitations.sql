-- Expand-only tenant guardrails schema: user/workspace suspension, blind
-- workspace/share invitations, and global per-user application quota index.
ALTER TABLE users ADD COLUMN suspended_at timestamptz NULL;
ALTER TABLE users ADD COLUMN suspended_reason text NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN suspended_at timestamptz NULL;
ALTER TABLE workspaces ADD COLUMN suspended_reason text NOT NULL DEFAULT '';

CREATE TABLE workspace_invitations (
  id text NOT NULL,
  workspace_id text NOT NULL,
  kind text NOT NULL DEFAULT 'workspace',
  instance_id text NOT NULL DEFAULT '',
  email text NOT NULL,
  role text NOT NULL,
  invited_by text NOT NULL,
  status text NOT NULL DEFAULT 'pending',
  created_at timestamptz NOT NULL,
  expires_at timestamptz NOT NULL,
  responded_at timestamptz NULL,
  PRIMARY KEY (id)
);
CREATE INDEX idx_invitations_ws_status ON workspace_invitations (workspace_id, status);
CREATE INDEX idx_invitations_email_status ON workspace_invitations (email, status);
CREATE INDEX idx_invitations_ws_email_kind ON workspace_invitations (workspace_id, email, kind, instance_id, status);
CREATE INDEX idx_applications_user_active ON applications (user_id, deleted_at);
