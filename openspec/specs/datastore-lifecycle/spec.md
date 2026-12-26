# Datastore Lifecycle Specification

## Purpose

Defines database reliability and lifecycle behavior required for multi-replica enterprise operation: bounded connections, bounded queries, batched writes, safe schema evolution, and retention of high-churn operational data.

## Requirements

### Requirement: SQL connection pools are explicitly bounded

PostgreSQL deployments SHALL configure maximum open connections, idle connections, connection lifetime and idle lifetime for every API and worker process. Pool settings SHALL be validated at startup and SHALL be compatible with transaction-mode connection pooling.

#### Scenario: Startup validates impossible pool settings

- **GIVEN** a negative or zero maximum open-connection setting in strict production mode
- **WHEN** the service starts
- **THEN** startup fails with a configuration error

#### Scenario: Pooled PostgreSQL remains usable

- **GIVEN** PostgreSQL behind transaction-mode pooling
- **WHEN** the API serves concurrent requests
- **THEN** queries complete without prepared-statement or statement-cache protocol errors

### Requirement: Migration and runtime database connections are separable

Operators SHALL be able to configure a direct or session-mode database connection for migrations independently from the runtime pooled connection. Application startup MUST NOT require migration privileges when migrations are disabled for that process.

#### Scenario: Runtime uses the pooled DSN

- **GIVEN** distinct migration and runtime database URLs
- **WHEN** the API starts with migrations disabled
- **THEN** it connects with the runtime URL and does not open the migration URL

### Requirement: Hot-path reads are bounded in the database

Instance lists, execution activity, audit reads and other polling endpoints SHALL use bounded SQL queries or pagination rather than loading unbounded history into application memory. Aggregates SHALL be computed in the database or over bounded windows.

#### Scenario: Execution activity does not scan all history

- **GIVEN** an instance list with extensive execution history
- **WHEN** the console polls instance activity
- **THEN** the query returns a bounded aggregate per instance rather than every historical execution row

#### Scenario: Large history does not exhaust API memory

- **GIVEN** a workspace with more execution rows than the configured page or aggregate bound
- **WHEN** instances are listed repeatedly
- **THEN** response latency and memory use remain bounded by the configured limit

### Requirement: Hot-path writes are batched and dialect-aware

High-frequency audit inserts, lease renewals and bookkeeping updates SHALL use batched or coalesced writes where possible. PostgreSQL MUST NOT execute SQLite-only dummy updates or compatibility statements on hot locking paths.

#### Scenario: Audit bursts are inserted in batches

- **GIVEN** a flush containing multiple audit events
- **WHEN** the events are written to PostgreSQL
- **THEN** they are committed as a batched insert or small set of batches rather than one transaction per row

#### Scenario: PostgreSQL avoids SQLite dummy writes

- **GIVEN** a PostgreSQL backend
- **WHEN** a row lock is taken for serving or run state
- **THEN** no no-op self-update is emitted solely for SQLite compatibility

### Requirement: Schema evolution preserves replication and rolling updates

Relational schemas SHALL define stable primary keys or replica identity for mutable tables and indexes for production hot paths. Migration changes SHALL follow expand-and-contract rules so adjacent application versions can run during rolling deployment.

#### Scenario: Mutable release rows have stable identity

- **GIVEN** the application release table
- **WHEN** the schema is inspected
- **THEN** it has a primary key or equivalent stable replica identity

#### Scenario: A destructive migration is rejected before release

- **GIVEN** a migration that breaks the previous application version during rollout
- **WHEN** migration lint or release validation runs
- **THEN** the release check fails and names the unsafe change

### Requirement: High-churn tables have enforced retention

Operators SHALL configure retention for executions, audit events, expired instances, sessions, serving history, interrupts, runs and workspace changes. Expired sessions and terminal operational rows SHALL be pruned automatically rather than relying on manual SQL.

#### Scenario: Expired sessions are removed

- **GIVEN** expired login sessions older than the retention grace period
- **WHEN** the retention worker runs
- **THEN** those sessions are deleted and can no longer authenticate

#### Scenario: Execution history is pruned after retention

- **GIVEN** executions older than the configured retention period
- **WHEN** retention runs
- **THEN** they are deleted or archived according to configuration and no longer grow the primary table
