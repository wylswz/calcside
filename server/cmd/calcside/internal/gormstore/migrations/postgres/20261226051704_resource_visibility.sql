-- Private-by-default resource ownership and visibility (private | workspace | public)
CREATE TABLE "resource_visibility" (
  "resource_type" text NOT NULL,
  "resource_id" text NOT NULL,
  "workspace_id" text NOT NULL,
  "owner_id" text NOT NULL DEFAULT '',
  "visibility" text NOT NULL DEFAULT 'private',
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("resource_type", "resource_id"),
  CONSTRAINT "fk_resource_visibility_ws" FOREIGN KEY ("workspace_id") REFERENCES "workspaces" ("id") ON DELETE CASCADE
);
CREATE INDEX "idx_resource_visibility_ws" ON "resource_visibility" ("workspace_id", "resource_type");
