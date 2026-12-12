# Execution Specification

## Purpose

Define how Calcside creates, runs, limits, inspects, records and audits capability-gated Starlark instances. An instance is an isolated worker process whose boundary is fixed at creation; every side effect flows through the capability gate so policies, secrets, limits and audit observe it.

## Requirements

### Requirement: Instance creation validates and normalizes the spec

The system SHALL create an instance from a normalized `InstanceSpec`. Creation SHALL validate capabilities, limits, modules, extension pins, secret references and policy names before any process starts, and MUST reject a spec that could not run. Secret values are never persisted: an instance spec may carry an inline value, but key specs accept vault references only.

#### Scenario: An invalid capability is refused before startup

- **GIVEN** a spec that names an unknown capability
- **WHEN** the caller creates the instance
- **THEN** creation fails with `bad_capability` and no process is started

#### Scenario: An inline secret is not persisted

- **GIVEN** an instance spec carrying an inline secret value
- **WHEN** the instance is created and its stored spec is read back
- **THEN** the response contains the secret descriptor but no plaintext value

### Requirement: The boundary is immutable and policy selection is explicit

The system MUST keep an instance's boundary immutable for its lifetime. Omitted or null `policies` SHALL select the default policy set, an explicit list SHALL replace it, and `[]` MUST survive serialization as an explicit empty selection.

#### Scenario: A valid spec creates a running instance

- **GIVEN** an authenticated caller with Run on the workspace
- **WHEN** the caller posts a spec with `capabilities`, `limits`, `policies` and secret references
- **THEN** the system stores the normalized spec and returns a `running` instance with an id, `created_at`, `last_active_at` and `expires_at`

#### Scenario: An explicit empty policy list is preserved

- **GIVEN** a spec with `"policies": []`
- **WHEN** the instance is created and later read back
- **THEN** the stored and returned spec still contains `[]`, not the default policy set

### Requirement: Instances expire, can be kept alive, and end terminally

The system SHALL enforce a TTL on every instance, defaulting to 15 minutes and capped by the configured maximum (24 hours by default). A keepalive SHALL extend the expiry within the cap, and an instance past its expiry SHALL end as `expired`. Delete SHALL end the instance as `deleted`. Instance status SHALL be one of `running`, `lost`, `expired` or `deleted`.

#### Scenario: Keepalive extends an instance within the cap

- **GIVEN** a running instance whose TTL has not passed
- **WHEN** the owner calls keepalive
- **THEN** `expires_at` moves forward without exceeding the configured maximum

#### Scenario: An expired instance cannot run

- **GIVEN** an instance whose TTL passed
- **WHEN** a caller posts code to exec
- **THEN** the system responds `410` with code `instance_expired` and executes nothing

### Requirement: Every capability operation passes through the gate

The system SHALL route every capability operation through `Gate.Invoke`, so before-hooks (Rego policies and built-ins), allowlists, secret injection and audit apply to each call. A denied call MUST fail with a `policy_denied` script error rather than performing the operation. Hook and audit metadata SHALL be JSON-able and MUST NOT contain file contents, response bodies, prompt text or secret values.

#### Scenario: A policy denial is a typed script error

- **GIVEN** an instance with a policy that denies `net.request` to an unlisted host
- **WHEN** the script calls `net.request` for that host
- **THEN** the exec result carries `error.type = "policy_denied"` and no request is sent

#### Scenario: Audit metadata omits payloads

- **GIVEN** an instance that performs an `fs.write` and a `net.post`
- **WHEN** the audit events are read
- **THEN** each event records the capability, operation, outcome and bounded metadata, and contains neither file contents nor the response body

### Requirement: Execution limits bound code, time, steps, output and memory

The system SHALL enforce a 256 KiB code ceiling per exec, a per-exec timeout, a step budget and an output byte budget, and MUST bound inspection work before rendering a value. Oversized, overly deep or opaque values SHALL be omitted from inspection rather than allocated and then truncated. Accepted output SHALL be secret-redacted and truncated to the output budget.

#### Scenario: Oversized code is refused

- **GIVEN** a code body larger than 256 KiB
- **WHEN** the caller posts it to exec
- **THEN** the request fails with `too_large` and no code runs

#### Scenario: A step-limit overrun is classified

- **GIVEN** a script that exceeds `max_steps`
- **WHEN** the exec completes
- **THEN** the result reports `error.type = "step_limit"` and the execution is recorded as an error

### Requirement: Exec returns script errors in a successful response

The system SHALL return HTTP 200 for an exec whose code ran but failed, carrying a typed `error` object with `type`, `message` and `backtrace`. Error types SHALL be `syntax`, `runtime`, `policy_denied`, `out_of_scope`, `timeout`, `step_limit` or `memory_limit`. Transport and lifecycle failures (not running, expired, deleted, too large) SHALL use the corresponding HTTP error response instead.

#### Scenario: A syntax error is a 200 response

- **GIVEN** a running instance
- **WHEN** the caller execs code with a syntax error
- **THEN** the response is 200 and its `error.type` is `syntax`

#### Scenario: A deleted instance is a transport error

- **GIVEN** an instance that was deleted
- **WHEN** the caller execs code
- **THEN** the response is `409` with code `not_running`

### Requirement: Executions and audit are durable records

The system SHALL store an execution record for every exec with its code, status, timing, bounded output and the actor, and SHALL record audit events for capability calls. The record SHALL distinguish a console run from an API-key run. Records SHALL outlive the instance as history, and listing SHALL remain scoped to instances the caller may view.

#### Scenario: An API-key run is attributed to the key

- **GIVEN** a caller authenticated with an API key
- **WHEN** it execs code in an instance
- **THEN** the execution and audit records identify the run as key-initiated, not as a console run

#### Scenario: History survives instance expiry

- **GIVEN** an instance that expired after a successful exec
- **WHEN** the caller reads the execution history
- **THEN** the execution record is still available and the instance status reads `expired`

### Requirement: Secrets are references resolved at the boundary

The system SHALL store vault secrets encrypted and MUST never return their values through the API. Instance specs SHALL carry secret descriptors that are either vault references or inline values, and inline values MUST NOT be persisted. Injection SHALL be limited to the secret's allowed hosts and domains. Rotating a secret SHALL affect later instances only; deleting a referenced secret SHALL make later creation fail.

#### Scenario: A secret value is never readable

- **GIVEN** a stored vault secret
- **WHEN** any caller reads the secrets API
- **THEN** only metadata and names are returned, never the plaintext

#### Scenario: A deleted secret blocks creation

- **GIVEN** a saved spec that references a secret that was deleted
- **WHEN** someone creates an instance from that spec
- **THEN** creation fails with `bad_secret` and names the missing reference

@acceptance
#### Scenario: A pure computation returns its output
- **GIVEN** a running instance with no capabilities
- **WHEN** I execute "print(1 + 1)"
- **THEN** the exec succeeds
- **AND** the output contains "2"

@acceptance
#### Scenario: A syntax error is a successful HTTP response with a typed error
- **GIVEN** a running instance with no capabilities
- **WHEN** I execute "def broken("
- **THEN** the exec response status is 200
- **AND** the exec error type is "syntax"

@acceptance
#### Scenario: A deleted instance cannot execute
- **GIVEN** a running instance with no capabilities
- **WHEN** I delete the instance
- **AND** I execute "print(1)"
- **THEN** the response status is 409
- **AND** the error code is "not_running"

@acceptance
#### Scenario: Default private-network policy blocks cloud metadata endpoints
- **GIVEN** a running instance with network access to "169.254.169.254"
- **WHEN** I execute "net.get('http://169.254.169.254/latest/meta-data/')"
- **THEN** the exec response status is 200
- **AND** the exec error type is "policy_denied"
- **AND** the instance policies include "builtin.block_private_network"

@acceptance
#### Scenario: Client listener exposes readiness without internal metrics
- **WHEN** I request GET "/readyz"
- **THEN** the response status is 200
- **WHEN** I request GET "/metrics"
- **THEN** the response status is 404
