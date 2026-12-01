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

The system SHALL keep one prepared replica per live registered worker and route each invoke round-robin over the ready pool. Placement MUST NOT hash requests, move notebooks between workers, or transparently retry an invoke that may have performed side effects.

#### Scenario: Two workers share the load

- **GIVEN** an application with ready replicas on two registered workers
- **WHEN** several invokes arrive
- **THEN** requests are distributed across both ready replicas

#### Scenario: No transparent retry after dispatch

- **GIVEN** an invoke that may have performed side effects and then lost its transport
- **WHEN** the API cannot confirm completion
- **THEN** it reports the failure instead of retrying the invoke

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
