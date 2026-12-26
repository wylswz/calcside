# Persistent Instances Specification

## Purpose

Define the durable serving model behind applications: immutable content-addressed releases, a persistent instance that points at the live release, ephemeral replicas on workers, and the placement and recovery rules that make invokes reproducible without serializing runtime state.

## Requirements

### Requirement: Releases are immutable and content-addressed

The system SHALL snapshot a release from sources, bounded assets, the normalized spec, both canonical schemas, policy snapshots, extension and module pins, and secret references. The release id SHALL be derived from that content and the release MUST NOT be mutated after creation. Secret values SHALL be forbidden in a release; only references are stored.

#### Scenario: The same content yields the same release id

- **GIVEN** two publishes of identical sources, spec, schemas and policy snapshots
- **WHEN** both candidates are built
- **THEN** they produce the same content-addressed release id

#### Scenario: A secret value cannot enter a release

- **GIVEN** a publish request whose spec carries plaintext secret material
- **WHEN** the release is built
- **THEN** the publish fails and no release is written

### Requirement: A persistent instance points at its live release

The system SHALL keep a durable persistent-instance record with a stable identity, a desired state and a pointer to the active release. Publishing SHALL create the release and move the pointer atomically. Editing a draft or publishing a candidate SHALL NOT change live behavior until the pointer moves.

#### Scenario: Draft edits do not move the pointer

- **GIVEN** a live persistent instance
- **WHEN** the application draft is edited without publishing
- **THEN** the live pointer still names the previous release

### Requirement: Every invoke uses a fresh session

The system SHALL initialize a fresh gated session for every invoke, with fresh globals and a `/work` seeded only from release assets. A worker MAY reuse a compiled program and process, but mutable session, globals and filesystem state MUST NOT be reused between invokes.

#### Scenario: State does not leak between invokes

- **GIVEN** an invoke that binds a global and writes `/work/a.txt`
- **WHEN** the next invoke runs the same release
- **THEN** the global is unbound and `/work` contains only seeded assets

#### Scenario: A failed invoke still leaves a clean next session

- **GIVEN** an invoke that fails after writing a file
- **WHEN** the next invoke runs
- **THEN** it starts with a fresh `/work` and no leaked globals

### Requirement: Replicas are ephemeral and fenced by leases and epochs

The system SHALL serve invokes through ephemeral replicas holding no durable truth. Replica claims SHALL be guarded by per-node lease blocks and epoch-chained compare-and-swap, and each invoke SHALL be fenced by owner, epoch, release and generation. A new boot MUST NOT shorten an existing lease or revive an old epoch.

#### Scenario: A stale replica cannot serve

- **GIVEN** a replica whose lease expired and whose node boot was replaced
- **WHEN** it attempts an invoke
- **THEN** the request is fenced and another ready replica serves it

#### Scenario: In-flight calls keep their lease snapshot

- **GIVEN** an invoke already dispatched
- **WHEN** the lease is renewed
- **THEN** the in-flight call keeps its original deadline and the renewal applies to future calls

### Requirement: Invokes are serialized with a bounded queue

The system SHALL serialize invokes per instance with one active call and at most 32 queued calls, and SHALL enforce a per-invoke timeout. Excess work SHALL be rejected rather than queued without bound.

#### Scenario: The queue is bounded

- **GIVEN** an instance with one active invoke and a full queue
- **WHEN** another invoke arrives
- **THEN** it is rejected with a limit error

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

### Requirement: Restarts rebuild replicas from durable state

The system SHALL rebuild serving replicas from releases and desired state after an API or worker restart. Stale dispatch state SHALL be recovered without replaying completed steps, and a waiting run SHALL survive restarts because its state is durable.

#### Scenario: A worker restart is repaired

- **GIVEN** an application whose worker process restarted
- **WHEN** a new invoke arrives
- **THEN** a replica is prepared from the release and the invoke succeeds with a fresh session

#### Scenario: A waiting run survives a restart

- **GIVEN** a run waiting on an interrupt
- **WHEN** the API restarts and the interrupt is resumed
- **THEN** the handler step runs on the pinned release and the run continues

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
