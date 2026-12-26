# Extensions Specification

## Purpose

Define how Starlark extensions are authored, identified, versioned, admitted, configured and executed. An extension composes base capabilities into named operations; it never gains authority by itself, and every operation remains gated, policy-checked, secret-aware and audited.

## Requirements

### Requirement: Extensions are Starlark-only and gated

The system SHALL load extensions only as Starlark trees. An extension MUST NOT be a native binary, container or host process capability. Every extension operation SHALL route through `Gate.Invoke`, and nested base-capability calls SHALL inherit the consumer's allowlists, secrets, hooks and audit.

#### Scenario: An extension call is policy-checked

- **GIVEN** an instance granting an extension whose operation calls `net.request`
- **WHEN** the policy denies that host
- **THEN** the extension call fails with `policy_denied` and no request is sent

#### Scenario: Nested calls inherit the boundary

- **GIVEN** an extension granted to an instance without `fs`
- **WHEN** the extension attempts an `fs.read`
- **THEN** the call fails as out of scope and the file is not read

### Requirement: Manifests declare identity, dependencies and operations

The system SHALL require a `capability.yaml` manifest with a machine `name`, `version`, description and operation declarations, and SHALL support optional `display_name`, `category`, `tags`, `icon`, `license`, `maintainers`, `dependencies`, `config` and `interface`. Unknown manifest fields SHALL be rejected. Dependencies SHALL name base capabilities only; extensions MUST NOT depend on other extensions.

#### Scenario: An unknown manifest field is refused

- **GIVEN** a manifest containing an unrecognized top-level key
- **WHEN** the extension is loaded
- **THEN** loading fails with a manifest error naming the key

#### Scenario: An extension dependency on another extension is refused

- **GIVEN** a manifest whose `dependencies` lists an extension alias
- **WHEN** the extension is loaded
- **THEN** loading fails and the catalog reports the admission error

### Requirement: Extension identity is version-qualified

The system SHALL identify a local extension version as `{root-name}/{extension}@{version}` and SHALL require the layout `<root>/<extension>/<version>/`, where the directory name, identifier suffix and `manifest.version` agree. Remote sources SHALL require an explicit `@version` and an `h1:` content sum.

#### Scenario: A local version resolves canonically

- **GIVEN** a local root containing `tavily/0.1.0/capability.yaml`
- **WHEN** an instance spec names `contrib/tavily@0.1.0`
- **THEN** the extension resolves and the pinned reference records the matching `h1:` sum

#### Scenario: Version and directory disagreement is rejected

- **GIVEN** a directory `tavily/0.1.0` whose manifest declares version `0.2.0`
- **WHEN** the extension is admitted
- **THEN** admission fails with a diagnostic naming the mismatch

### Requirement: Version bindings are immutable

The server SHALL bind `(family, version) -> sum` immutably. Publishing different content under an existing version MUST fail with a conflict, and persisted references SHALL always carry both `source` and `sum`.

#### Scenario: A version cannot change content

- **GIVEN** an admitted `(tavily, 0.1.0)` binding
- **WHEN** a different tree is captured under the same version
- **THEN** the binding is refused with a conflict and the original sum stays authoritative

### Requirement: The catalog exposes admitted versions with diagnostics

The system SHALL build the extension catalog from archived, admitted bindings rather than live directories, SHALL list one record per captured version, and SHALL expose admission diagnostics. Catalog search and listing MUST NOT execute extension code. Icons SHALL be validated, re-encoded and served only through an authenticated endpoint.

#### Scenario: A broken extension is visible as a diagnostic

- **GIVEN** an extension tree that fails validation
- **WHEN** the catalog is read
- **THEN** the entry is excluded from selection and its diagnostic is reported

#### Scenario: Icons are served authenticated

- **GIVEN** an admitted extension with a PNG icon
- **WHEN** a caller requests the icon without credentials
- **THEN** the request is rejected rather than returning the image

### Requirement: Configuration resolves secrets by reference

The system SHALL resolve extension secret configuration from the consumer's spec, accepting vault references only. `spec.environment` SHALL bind vault secrets to an extension manifest's secret fields, using the `default` binding for execution and validating other bindings without reading plaintext. Generated secret names SHALL be deterministic so a normalized spec re-validates unchanged, and conflicting consumer-supplied content MUST be refused rather than overwritten.

#### Scenario: An environment binding supplies a credential

- **GIVEN** a spec whose `environment.default` maps a provider's `api_key` to vault secret `OPENAI_PROD`
- **WHEN** the instance is created
- **THEN** the extension receives a secret reference and the spec stores no plaintext

#### Scenario: Conflicting binding content is refused

- **GIVEN** a normalized spec whose generated binding fields were edited to different content
- **WHEN** the spec is submitted again
- **THEN** creation fails with a conflict instead of replacing the binding

### Requirement: Operation parameters may carry documentation

The system SHALL accept `capability.yaml` operation parameters as either plain names or mappings with `name`, `type`, `doc`, `optional`, `default` and `fields`. `Params` SHALL remain names-only for call arguments and audit, while documentation SHALL surface in `help()`, completion and the console.

#### Scenario: Parameter docs appear in help

- **GIVEN** an extension operation whose `query` parameter carries a doc and default
- **WHEN** a script calls `help("ext.tavily")`
- **THEN** the operation line shows the documented parameter and its default

### Requirement: Provider extensions are workspace-configured, not instance-installed

The system SHALL hide LLM provider extensions from instance creation. Providers SHALL be registered per workspace through the provider API with a source, model metadata and configuration, and instances SHALL consume them through the `llm` capability extension.

#### Scenario: Provider adapters are not offered as instance add-ons

- **GIVEN** a workspace with a registered provider
- **WHEN** the instance extension picker is opened
- **THEN** the provider adapter is not listed as a selectable extension

### Requirement: Extensions support workspace-scoped named connections

The system SHALL provide workspace-scoped extension connections under `/api/v1/connections`. Each connection SHALL bind to one extension family, store non-secret configuration alongside cipher-encrypted secret fields, derive default `allowed_domains` from `base_url` when omitted, and never return secret values over REST. Instances and applications SHALL be able to reference a connection by name via `capabilities.ext.<alias>.connection`.

#### Scenario: An extension binds by connection name without global secret refs

- **GIVEN** a workspace connection `github-prod` configured for `contrib/github@0.2.0` with a sealed `token`
- **WHEN** an instance spec configures `capabilities.ext.github` with `connection: "github-prod"`
- **THEN** the runtime receives the decrypted token scoped to the connection's `allowed_domains` and the persisted spec contains no plaintext

### Requirement: Extension connections support OAuth 2.0 authorization and refresh

The system SHALL allow extension manifests to declare optional `oauth` metadata and SHALL support `auth_type: oauth2` connections using Authorization Code + PKCE. Exchanged access and refresh tokens SHALL be stored encrypted in the connection and automatically refreshed with concurrency protection before expiry during runtime credential resolution.

#### Scenario: An OAuth connection refreshes an expiring token once under concurrency

- **GIVEN** an authorized OAuth 2.0 connection whose access token is within the refresh window
- **WHEN** concurrent runtime requests resolve that connection
- **THEN** the refresh token is exchanged once and all callers receive the fresh access token

### Requirement: The catalog is an immutable snapshot

The system SHALL build an immutable catalog snapshot at startup and refresh it with bounded concurrency and an explicit interval. Search and listing SHALL read the snapshot, never the filesystem or git, and SHALL NOT execute extension code. A failed refresh SHALL keep the last good snapshot and expose its staleness.

#### Scenario: Search does not touch live directories

- **GIVEN** a catalog snapshot built earlier
- **WHEN** a caller searches the catalog
- **THEN** results come from the snapshot and no extension tree is compiled

#### Scenario: A failed refresh keeps the old snapshot

- **GIVEN** a working snapshot and a refresh that fails
- **WHEN** the refresh completes
- **THEN** the old snapshot still serves and the catalog reports staleness

### Requirement: Contribution metadata is validated in CI

The system SHALL require nonempty description, category, license and maintainer metadata for `contrib` entries, SHALL bound every string and list, and SHALL run deterministic, credential-free checks in CI.

#### Scenario: Missing contrib metadata fails the check

- **GIVEN** a contrib extension without a license
- **WHEN** the contribution check runs
- **THEN** it fails and names the missing field

#### Scenario: Metadata bounds are enforced

- **GIVEN** a display name longer than the allowed limit
- **WHEN** the catalog admits the entry
- **THEN** admission fails with a diagnostic

### Requirement: Catalog identity and integrity come from verified bytes

The system SHALL compute metadata and integrity from the same bounded, immutable tree bytes that are validated and exported. Hashing a live directory and reading different bytes afterwards SHALL NOT be accepted as a revision guarantee.

#### Scenario: A changing directory cannot produce a mismatched revision

- **GIVEN** an extension tree being edited while it is admitted
- **WHEN** the catalog records the revision
- **THEN** the recorded sum matches the bytes that were validated
