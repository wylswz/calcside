-- Bounded per-application replica targets, worker draining state,
-- replica retirement flag, and raised node capacity ceiling (4096).
ALTER TABLE persistent_instances ADD COLUMN min_replicas integer NOT NULL DEFAULT 1;
ALTER TABLE persistent_instances ADD COLUMN max_replicas integer NOT NULL DEFAULT 2;
ALTER TABLE persistent_instances ADD COLUMN scheduling_state text NOT NULL DEFAULT 'idle';
ALTER TABLE persistent_instances ADD COLUMN last_scheduled_at datetime NULL;

CREATE TABLE serving_nodes_new (
  node_id text NOT NULL,
  boot_id text NOT NULL,
  addr text NOT NULL,
  incarnation bigint NOT NULL DEFAULT 0 CHECK (incarnation >= 0),
  capacity integer NOT NULL DEFAULT 0 CHECK (capacity >= 0 AND capacity <= 4096),
  draining boolean NOT NULL DEFAULT false,
  heartbeat_until datetime NOT NULL,
  updated_at datetime NOT NULL,
  PRIMARY KEY (node_id)
);
INSERT INTO serving_nodes_new (node_id, boot_id, addr, incarnation, capacity, draining, heartbeat_until, updated_at)
  SELECT node_id, boot_id, addr, incarnation, capacity, false, heartbeat_until, updated_at FROM serving_nodes;
DROP TABLE serving_nodes;
ALTER TABLE serving_nodes_new RENAME TO serving_nodes;
CREATE INDEX idx_serving_nodes_heartbeat ON serving_nodes (heartbeat_until);
CREATE INDEX idx_serving_nodes_draining_heartbeat ON serving_nodes (draining, heartbeat_until);

ALTER TABLE serving_replicas ADD COLUMN retiring boolean NOT NULL DEFAULT false;
CREATE INDEX idx_serving_replicas_node_live ON serving_replicas (node_id, state, lease_until);
