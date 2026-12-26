-- Environments, workspace compute quotas, and application deployments
CREATE TABLE "environments" (
  "id" text NOT NULL,
  "workspace_id" text NOT NULL,
  "name" text NOT NULL,
  "kind" text NOT NULL DEFAULT 'deploy',
  "description" text NOT NULL DEFAULT '',
  "env_vars" text NOT NULL DEFAULT '{}',
  "connection_bindings" text NOT NULL DEFAULT '{}',
  "policies" text NOT NULL DEFAULT '[]',
  "allowed_engine_sizes" text NOT NULL DEFAULT '["xs","s","m"]',
  "default_engine_size" text NOT NULL DEFAULT 's',
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "fk_environments_workspace" FOREIGN KEY ("workspace_id") REFERENCES "workspaces" ("id") ON DELETE CASCADE
);
CREATE UNIQUE INDEX "idx_environments_ws_name" ON "environments" ("workspace_id", "name");
CREATE INDEX "idx_environments_workspace" ON "environments" ("workspace_id");

CREATE TABLE "workspace_quotas" (
  "workspace_id" text NOT NULL,
  "max_engine_units" integer NOT NULL DEFAULT 16,
  "max_deployments" integer NOT NULL DEFAULT 20,
  "max_instances" integer NOT NULL DEFAULT 20,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("workspace_id"),
  CONSTRAINT "fk_workspace_quotas_workspace" FOREIGN KEY ("workspace_id") REFERENCES "workspaces" ("id") ON DELETE CASCADE
);

CREATE TABLE "application_deployments" (
  "id" text NOT NULL,
  "workspace_id" text NOT NULL,
  "application_id" text NOT NULL,
  "environment_id" text NOT NULL,
  "release_id" text NOT NULL DEFAULT '',
  "engine_size" text NOT NULL DEFAULT 's',
  "engine_units" integer NOT NULL DEFAULT 2,
  "status" text NOT NULL DEFAULT 'active',
  "deployed_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "fk_app_deployments_ws" FOREIGN KEY ("workspace_id") REFERENCES "workspaces" ("id") ON DELETE CASCADE,
  CONSTRAINT "fk_app_deployments_app" FOREIGN KEY ("application_id") REFERENCES "applications" ("id") ON DELETE CASCADE,
  CONSTRAINT "fk_app_deployments_env" FOREIGN KEY ("environment_id") REFERENCES "environments" ("id") ON DELETE CASCADE
);
CREATE UNIQUE INDEX "idx_app_deployments_app_env" ON "application_deployments" ("application_id", "environment_id");
CREATE INDEX "idx_app_deployments_ws" ON "application_deployments" ("workspace_id");
CREATE INDEX "idx_app_deployments_env" ON "application_deployments" ("environment_id");
