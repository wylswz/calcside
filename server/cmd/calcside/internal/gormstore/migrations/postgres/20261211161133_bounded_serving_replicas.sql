-- Bounded per-application replica targets, worker draining state,
-- replica retirement flag, and raised node capacity ceiling (4096).
ALTER TABLE persistent_instances ADD COLUMN min_replicas integer NOT NULL DEFAULT 1;
ALTER TABLE persistent_instances ADD COLUMN max_replicas integer NOT NULL DEFAULT 2;
ALTER TABLE persistent_instances ADD COLUMN scheduling_state text NOT NULL DEFAULT 'idle';
ALTER TABLE persistent_instances ADD COLUMN last_scheduled_at timestamptz NULL;

ALTER TABLE serving_nodes DROP CONSTRAINT IF EXISTS serving_nodes_capacity_check;
ALTER TABLE serving_nodes ADD CONSTRAINT serving_nodes_capacity_check CHECK (capacity >= 0 AND capacity <= 4096);
ALTER TABLE serving_nodes ADD COLUMN draining boolean NOT NULL DEFAULT false;
CREATE INDEX idx_serving_nodes_draining_heartbeat ON serving_nodes (draining, heartbeat_until);

ALTER TABLE serving_replicas ADD COLUMN retiring boolean NOT NULL DEFAULT false;
CREATE INDEX idx_serving_replicas_node_live ON serving_replicas (node_id, state, lease_until);
