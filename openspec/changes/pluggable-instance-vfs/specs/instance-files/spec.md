# Spec Delta

## ADDED Requirements

### Requirement: The VFS is defined by a backend-neutral contract

The system SHALL separate virtual filesystem semantics from storage, exposing one contract for path normalization, reads, writes, listings, stat, quotas, concurrency and lifecycle. Scripts, upload APIs, policy metadata and instance ownership SHALL remain unchanged when a backend changes.

#### Scenario: The memory backend satisfies the contract

- **GIVEN** the backend conformance suite
- **WHEN** it runs against the memory backend
- **THEN** every behavioral case passes without storage-specific assumptions

#### Scenario: Quota accounting is backend-neutral

- **GIVEN** an overwrite that changes file size
- **WHEN** the write commits
- **THEN** the quota delta is charged by the contract, not by the HTTP handler

### Requirement: Atomicity and concurrency are explicit

The system SHALL define atomic write visibility, concurrent access behaviour and cleanup semantics in the contract. A failed or denied write MUST NOT leave a partially visible file.

#### Scenario: A denied write leaves no partial file

- **GIVEN** a write denied by an after-hook
- **WHEN** the operation returns
- **THEN** the previous content is intact and no partial file is listed

### Requirement: Pluggable backends do not expand the boundary

The system SHALL NOT introduce host mounts, POSIX permissions, symlinks, file descriptors or deployment-storage credentials through a backend. Disk and object-storage backends SHALL remain out of scope for this change.

#### Scenario: A backend cannot expose the host

- **GIVEN** any supported backend
- **WHEN** a script requests a host path
- **THEN** the request is rejected by path rules before reaching storage
