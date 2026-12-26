-- Fine-grained resource-level access grants (ReBAC tuples mirrored to SpiceDB when enabled)
CREATE TABLE "resource_grants" (
  "id" text NOT NULL,
  "workspace_id" text NOT NULL,
  "resource_type" text NOT NULL,
  "resource_id" text NOT NULL,
  "relation" text NOT NULL,
  "subject_id" text NOT NULL,
  "granted_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "fk_resource_grants_ws" FOREIGN KEY ("workspace_id") REFERENCES "workspaces" ("id") ON DELETE CASCADE,
  CONSTRAINT "fk_resource_grants_subject" FOREIGN KEY ("subject_id") REFERENCES "users" ("id") ON DELETE CASCADE
);
CREATE UNIQUE INDEX "idx_resource_grants_unique" ON "resource_grants" ("resource_type", "resource_id", "relation", "subject_id");
CREATE INDEX "idx_resource_grants_ws" ON "resource_grants" ("workspace_id");
CREATE INDEX "idx_resource_grants_subject" ON "resource_grants" ("subject_id", "resource_type");
