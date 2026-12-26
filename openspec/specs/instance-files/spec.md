# Instance Files and Artifacts Specification

## Purpose

Define the virtual filesystem an instance exposes to scripts, the bounded upload path into it, and how files become inspectable and downloadable artifacts. The VFS is an application-defined `/work` namespace, not POSIX, and all access is gated and bounded.

## Requirements

### Requirement: The virtual filesystem is a gated /work namespace

The system SHALL expose instance files under `/work` through the `fs` capability, with path normalization, logical byte and file-count quotas, and explicit filesystem errors. Reads, writes, listings and exports SHALL go through `Gate.Invoke`. The VFS MUST NOT expose host mounts, symlinks, file descriptors or arbitrary deployment storage.

#### Scenario: Path traversal is rejected

- **GIVEN** a script with `fs` granted
- **WHEN** it writes to `../outside`
- **THEN** the call fails with a filesystem error and no file is created

#### Scenario: Quota exhaustion is a typed error

- **GIVEN** an instance whose `fs` quota is nearly full
- **WHEN** a script writes a file that would exceed the quota
- **THEN** the write fails with a quota error and existing files are unchanged

### Requirement: Uploads are bounded typed writes

The system SHALL accept a single-file upload at `PUT /api/v1/instances/{id}/files?path=...&overwrite=...` with an `application/octet-stream` body capped at 1 MiB. Uploads SHALL default to create-only, SHALL reject conflicts unless overwrite is explicit, and SHALL return a receipt that distinguishes a committed write from a pre-commit failure. Uploads MUST follow the same authorization, gate, quota and audit path as script writes.

#### Scenario: Create-only upload refuses an existing path

- **GIVEN** `/work/report.csv` already exists
- **WHEN** the owner uploads a new body without `overwrite=true`
- **THEN** the upload fails with a conflict and the original file is unchanged

#### Scenario: Overwrite commits atomically

- **GIVEN** `/work/report.csv` already exists
- **WHEN** the owner uploads with `overwrite=true`
- **THEN** the file is replaced and the receipt reports the write as committed

#### Scenario: An oversized upload is refused

- **GIVEN** a body larger than 1 MiB
- **WHEN** the owner uploads it
- **THEN** the request fails with `too_large` before any bytes are committed

### Requirement: File browsing rejects binary preview

The system SHALL list instance files with path, size and modification metadata. Text browsing SHALL reject non-UTF-8 and NUL-containing content explicitly instead of returning replacement characters. Secret-bearing names and values SHALL be redacted before content leaves the instance.

#### Scenario: Binary content is not silently mangled

- **GIVEN** a file containing invalid UTF-8
- **WHEN** the console previews it as text
- **THEN** the API reports that the content is not text and returns no substituted characters

#### Scenario: Secret values are redacted

- **GIVEN** a file containing a known vault secret value
- **WHEN** the file is browsed
- **THEN** the returned content replaces the secret before the response is built

### Requirement: Artifacts support bounded preview and all-or-nothing export

The system SHALL provide artifact preview and ZIP export under `/api/v1/instances/{id}/artifacts/` with limits exposed by `/api/v1/artifacts/config`. CSV SHALL render as a table, text as source, and HTML only in an isolated preview. Export SHALL be all-or-nothing: a policy, quota or selection failure MUST NOT deliver a partial archive. Fixed ceilings SHALL apply per file (1 MiB), in total (4 MiB), to file count (100) and entry count (256).

#### Scenario: ZIP export is atomic

- **GIVEN** a selection of three files where one exceeds the per-file ceiling
- **WHEN** the caller exports the selection
- **THEN** the request fails and no partial ZIP is returned

#### Scenario: CSV preview is a table, not executed content

- **GIVEN** a CSV file whose cell begins with `=`
- **WHEN** the preview renders the table
- **THEN** the cell is shown literally and is not interpreted as a formula

### Requirement: HTML preview is isolated from the console origin

The system SHALL render HTML previews only on configured random-subdomain preview origins, never inline on the console origin. Static HTML SHALL support a restricted subset; interactive preview SHALL be opt-in for both operator and user, SHALL run in a sandbox without `allow-same-origin`, and MUST NOT receive console credentials. Bundling SHALL use the shared bounded artifact reader and MUST NOT fall back to the host filesystem or network.

#### Scenario: Interactive preview requires consent

- **GIVEN** an HTML artifact with scripts
- **WHEN** the user opens preview without enabling interactive mode
- **THEN** scripts do not run and the console labels the preview as static

#### Scenario: Preview cannot reach the console session

- **GIVEN** an interactive preview iframe
- **WHEN** its script attempts to read the console's cookies or API
- **THEN** the sandbox and preview origin deny the access

### Requirement: Expired instances cannot serve artifacts

The system SHALL refuse preview and export once an instance has expired, and SHALL explain that downloads must complete before the instance's data becomes unavailable. Previewing SHALL NOT silently extend the instance's TTL.

#### Scenario: Export after expiry is refused

- **GIVEN** an instance that expired
- **WHEN** the caller requests an artifact export
- **THEN** the request fails with `not_running` and no archive is produced

@acceptance
#### Scenario: A file can be uploaded and read back
- **GIVEN** a running instance with files access
- **WHEN** I upload "/work/data.txt" with content "hello"
- **THEN** the upload succeeds
- **WHEN** I list "/work"
- **THEN** the listing contains "data.txt"
- **WHEN** I read file "/work/data.txt"
- **THEN** the file content is "hello"

@acceptance
#### Scenario: Create-only upload refuses an existing file
- **GIVEN** a running instance with files access
- **WHEN** I upload "/work/data.txt" with content "first"
- **AND** I upload "/work/data.txt" with content "second"
- **THEN** the response status is 409
- **AND** the error code is "conflict"

@acceptance
#### Scenario: Explicit overwrite replaces the file
- **GIVEN** a running instance with files access
- **WHEN** I upload "/work/data.txt" with content "first"
- **AND** I overwrite "/work/data.txt" with content "second"
- **THEN** the upload replaced the file
- **WHEN** I read file "/work/data.txt"
- **THEN** the file content is "second"

### Requirement: Artifact preview snapshots use shared short-lived storage

HTML preview snapshots SHALL be stored in shared runtime object storage or an equivalent multi-replica store with a short TTL. A preview created through one API replica SHALL be retrievable through any other API replica until expiry.

#### Scenario: Preview works across API replicas

- **GIVEN** at least two API replicas sharing configured object storage
- **WHEN** a preview is created through one replica and opened through another
- **THEN** the preview response succeeds

#### Scenario: Expired snapshots are not served

- **GIVEN** a preview snapshot older than its TTL
- **WHEN** it is requested
- **THEN** the response reports that the preview is unavailable and no stale snapshot is served

### Requirement: File-count quotas count every VFS entry

The VFS SHALL enforce a configured maximum entry count consistently for files and directories, including directories created implicitly. The configured maximum SHALL be validated and clamped before an instance starts.

#### Scenario: Empty directories count toward quota

- **GIVEN** an instance near its file-entry quota
- **WHEN** a script creates nested empty directories that would exceed the quota
- **THEN** creation fails with a quota error before the entries are committed

#### Scenario: An invalid file-count ceiling is rejected

- **GIVEN** a spec whose `fs` file-count limit exceeds the server maximum
- **WHEN** the instance is created
- **THEN** the limit is clamped or rejected according to the API contract and never silently unlimited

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
