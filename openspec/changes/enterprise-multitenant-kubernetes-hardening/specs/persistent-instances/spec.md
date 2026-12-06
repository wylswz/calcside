# Spec Delta

## ADDED Requirements

### Requirement: Persistent capacity scales with worker count

The scheduler SHALL bound how many replicas each application occupies independently of the total worker count. Cluster-wide persistent-application capacity SHALL increase when workers are added rather than replicating every application to every worker.

#### Scenario: Adding a worker adds usable application capacity

- **GIVEN** a cluster whose workers are near persistent-replica capacity
- **WHEN** a new worker joins
- **THEN** additional distinct applications can be prepared without evicting all existing applications

#### Scenario: Replica target is explicit

- **GIVEN** an application with a configured minimum and maximum replica count
- **WHEN** the scheduler runs
- **THEN** its ready replica count is bounded by that target rather than the number of live workers

### Requirement: Lease synchronization is batched and non-blocking

Worker heartbeat and replica lease synchronization SHALL use coalesced or batched writes and MUST NOT perform an unbounded per-replica transaction burst or force a full scheduling pass on every heartbeat. A slow synchronization SHALL not cause a live worker to appear ready for new work it cannot accept.

#### Scenario: Many replicas use bounded renewal work

- **GIVEN** a worker serving many replicas
- **WHEN** a heartbeat renews their leases
- **THEN** the renewals are coalesced into bounded database work rather than one independent transaction per replica

#### Scenario: A terminating worker is not renewed

- **GIVEN** a worker in draining state
- **WHEN** it reports stopped replicas
- **THEN** its membership is not refreshed as eligible and no new replica is assigned to it

## MODIFIED Requirements

### Requirement: Placement spreads invokes over ready replicas

The system SHALL keep a bounded, scheduler-selected set of prepared replicas for each application and route each invoke round-robin over that ready pool. Placement MUST NOT hash requests, move notebooks between workers, replicate every application to every worker by default, or transparently retry an invoke that may have performed side effects.

#### Scenario: Two workers share the load

- **GIVEN** an application with ready replicas on two registered workers
- **WHEN** several invokes arrive
- **THEN** requests are distributed across both ready replicas

#### Scenario: No transparent retry after dispatch

- **GIVEN** an invoke that may have performed side effects and then lost its transport
- **WHEN** the API cannot confirm completion
- **THEN** it reports the failure instead of retrying the invoke

#### Scenario: A new worker is not a full replica mesh member

- **GIVEN** many published applications and a newly joined worker
- **WHEN** the scheduler reconciles placement
- **THEN** only applications needing capacity or rebalance are assigned to that worker
