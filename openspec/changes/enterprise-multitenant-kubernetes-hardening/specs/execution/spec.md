# Spec Delta

## ADDED Requirements

### Requirement: Private-network and metadata protection is mandatory

The system SHALL enforce private-network, loopback, link-local, cloud-metadata and special-use destination blocking for tenant network access regardless of instance policy selection. Instance policies and capabilities MUST NOT re-enable those destinations.

#### Scenario: An empty policy list cannot enable metadata access

- **GIVEN** an instance whose spec explicitly selects no optional policies and grants `net`
- **WHEN** the script requests the cloud metadata service
- **THEN** the request is denied before dialing and no metadata response is returned

#### Scenario: DNS rebinding does not bypass the block

- **GIVEN** a public hostname that resolves to a private or metadata address
- **WHEN** the script requests that hostname
- **THEN** every resolved address is checked and the request is denied if any address is blocked

### Requirement: Unrestricted network grants remain port- and header-bounded

A `net` capability grant without an explicit host allowlist SHALL still restrict tenant traffic to approved outbound ports, defaulting to 80 and 443. Cloud metadata request headers SHALL always be forbidden in tenant-controlled requests and redirects.

#### Scenario: An unrestricted grant cannot reach a database port

- **GIVEN** an instance with `net` granted and no host allowlist
- **WHEN** the script connects to a public host on port 5432
- **THEN** the connection is denied before dialing

#### Scenario: A redirect cannot add metadata headers

- **GIVEN** an HTTP redirect chain controlled by a tenant-reachable endpoint
- **WHEN** a redirect targets a metadata or private address
- **THEN** the redirect is blocked and metadata headers are never sent

### Requirement: Tenant memory and process resource use is enforced

Every instance SHALL receive an effective memory ceiling even when kernel cgroups are unavailable. Where process isolation supports them, CPU and process-count ceilings SHALL also apply, and resource exhaustion SHALL affect only the offending instance.

#### Scenario: Memory exhaustion is isolated

- **GIVEN** two tenant instances on one worker
- **WHEN** one instance exceeds its memory ceiling
- **THEN** that instance fails with a memory-limit or process-lost outcome and the other instance remains usable

#### Scenario: A worker without cgroups still applies a soft memory ceiling

- **GIVEN** a worker running without writable cgroup support
- **WHEN** an instance allocates beyond its configured soft memory limit
- **THEN** the runtime terminates or fails that instance instead of allowing unbounded growth

### Requirement: Secrets require explicit injection boundaries

A vault secret SHALL declare the hosts or domains into which it may be injected before it can be used in outbound network operations. A secret without an explicit boundary SHALL NOT be injectable into arbitrary hosts.

#### Scenario: A secret without allowed domains is not broadly injectable

- **GIVEN** a vault secret created without an explicit allowed host or domain list
- **WHEN** code attempts to use it in an outbound request to an arbitrary host
- **THEN** injection is denied and the plaintext is never placed into that request

#### Scenario: An explicitly allowed host receives the secret

- **GIVEN** a vault secret whose allowlist contains `api.example.com`
- **WHEN** code uses it in a request to that host
- **THEN** injection is permitted only for that request boundary
