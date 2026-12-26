# Execution Routing Specification

## Purpose

Define the split between the API tier and workers: the API never executes user code, workers self-register over a signed protocol, each instance runs in its own supervised child process, and readiness reflects real registration and heartbeats.

## Requirements

### Requirement: The API tier never executes code

The system SHALL forward every instance call from the API to a `calcside-worker` process over the signed remote protocol. The API MUST NOT evaluate Starlark, host instance globals or own the virtual filesystem. The API SHALL require a worker key and each worker SHALL require an API address, a shared key and an advertised address.

#### Scenario: An API without a worker key refuses to start

- **GIVEN** an API configuration with no `--worker-key`
- **WHEN** the API starts
- **THEN** startup fails with a configuration error

#### Scenario: Code runs only in a worker

- **GIVEN** a running API and worker pair
- **WHEN** an exec is requested
- **THEN** the API forwards it and the worker's instance process executes it

### Requirement: Workers self-register and membership is shared

The system SHALL let workers register a validated `host:port` through the signed `/internal/v1/nodes/register` callback on the internal control-plane listener. The shared `serving_nodes` table SHALL be the membership authority for every API replica, using boot and incarnation fences and a 45-second heartbeat TTL. Advertised addresses SHALL be restricted to configured worker pod, VPC or service DNS boundaries. There SHALL be no static worker list.

#### Scenario: A worker joins without configuration

- **GIVEN** a worker started with the shared key and API address
- **WHEN** it boots
- **THEN** it registers itself and becomes eligible for placement

#### Scenario: A silent worker leaves the pool

- **GIVEN** a registered worker that stops heartbeating
- **WHEN** the 45-second TTL passes
- **THEN** it is no longer eligible for new placement

#### Scenario: An out-of-boundary address is rejected

- **GIVEN** a registration request advertising an address outside the configured worker network boundary
- **WHEN** the internal registration callback validates it
- **THEN** registration fails and the worker does not join the serving pool

### Requirement: Health and readiness are distinct

The system SHALL expose `/healthz` as liveness and `/readyz` as registered-and-heartbeating. A process that is alive but not registered SHALL be live and not ready.

#### Scenario: An unregistered worker is live but not ready

- **GIVEN** a worker process that started but has not registered
- **WHEN** both probes are called
- **THEN** `/healthz` succeeds and `/readyz` fails

### Requirement: Each instance runs in its own child process

The system SHALL run each instance in its own OS process under a supervisor that re-executes the worker binary as `<bin> __instance`. Configuration SHALL be passed as JSON on stdin, never in argv or the environment, and the worker protocol SHALL be forwarded over a per-child unix socket. A child SHALL exit when its stdin closes.

#### Scenario: Instance state is isolated

- **GIVEN** two instances on one worker
- **WHEN** one binds a global and writes a file
- **THEN** the other instance sees neither

#### Scenario: Closing stdin ends the child

- **GIVEN** a running instance child
- **WHEN** its supervisor closes stdin
- **THEN** the child exits and its resources are released

### Requirement: Globals and filesystem live only in child memory

The system SHALL keep Starlark globals and the virtual filesystem in the child process's memory. Because Starlark values are not serializable, the system MUST NOT add globals snapshots or attempt to migrate them between processes.

#### Scenario: A restarted child starts empty

- **GIVEN** an instance child that was killed
- **WHEN** the instance is restored
- **THEN** the new child has no globals and an empty `/work`

### Requirement: Per-instance memory can be capped

The system SHALL place each child in its own cgroup v2 group when `--instance-memory-max` is configured and cgroup support is usable, enforcing memory, CPU and process-count ceilings where supported. Without usable cgroup v2 the system SHALL warn, still apply the runtime memory ceiling available to child processes, and MUST NOT claim kernel isolation that is absent.

#### Scenario: The cap is enforced where cgroups exist

- **GIVEN** a Linux host with cgroup v2 and a configured memory maximum
- **WHEN** an instance allocates past the cap
- **THEN** the child is killed and the execution reports a memory-limit failure

#### Scenario: No cgroup support is reported

- **GIVEN** a host without usable cgroup v2
- **WHEN** the worker starts with a memory maximum
- **THEN** it logs a warning and continues with non-cgroup runtime memory enforcement

#### Scenario: CPU and process count are bounded where supported

- **GIVEN** a worker with cgroup support and configured instance resource limits
- **WHEN** a child attempts to consume unbounded CPU or spawn excessive processes
- **THEN** the cgroup limits throttle or terminate only that child

### Requirement: Command and shared packages keep their roles

The system SHALL keep API-only implementations under the API command package, worker configuration and callbacks under the worker command package, and shared contracts and execution code under the shared module. Shared code MUST NOT import command packages, and an architecture test SHALL enforce the boundary.

#### Scenario: A shared package importing a command package fails

- **GIVEN** a shared package that imports the API command package
- **WHEN** the architecture test runs
- **THEN** it fails and names the import

### Requirement: Internal worker control traffic is never client-facing

The API SHALL serve worker registration, synchronization, preparation and extension callbacks only on an internal listener or interface unavailable to client-facing ingress. Enterprise users and external clients MUST NOT be able to authenticate to or scan those routes through the client-facing listener.

#### Scenario: Client-facing ingress cannot reach node registration

- **GIVEN** the client-facing API base URL
- **WHEN** a caller requests a worker registration or preparation route
- **THEN** the route is not present on that listener even with a guessed shared key

#### Scenario: Internal workers can still register

- **GIVEN** a worker inside the trusted cluster network
- **WHEN** it uses the configured internal API address
- **THEN** registration succeeds through the internal listener

### Requirement: Child process environments use an allowlist

Instance child processes SHALL receive only explicitly required environment variables. Operator cloud credentials, worker shared keys, Kubernetes service-account environment details and arbitrary worker environment variables MUST NOT propagate into tenant child processes.

#### Scenario: Worker secrets are absent from a child

- **GIVEN** a worker whose parent process has cloud or control-plane secrets in its environment
- **WHEN** an instance child process is created
- **THEN** those variables are absent from the child environment

### Requirement: Worker shutdown drains before releasing capacity

A worker receiving termination SHALL first stop accepting new work, finish or explicitly fail in-flight requests within the drain deadline, report terminal replica state without renewing eligibility, and only then stop child processes. Shutdown MUST NOT schedule new replicas onto the terminating worker.

#### Scenario: No new work during termination

- **GIVEN** a worker that has begun termination
- **WHEN** its final sync is processed
- **THEN** it is ineligible for new placement even before its heartbeat expires

#### Scenario: In-flight work is allowed to finish

- **GIVEN** an invoke running on a worker when termination starts
- **WHEN** the drain deadline has not elapsed
- **THEN** the worker does not kill the child solely because termination began

### Requirement: Dead worker routes are invalidated

The API SHALL treat missing heartbeats, connection refusal, dial timeouts and terminal worker reports as route loss. Cached instance routes to a dead worker SHALL be evicted so the next execution reports or restores a lost instance instead of wedging it as running.

#### Scenario: A cached route to a restarted worker is evicted

- **GIVEN** an API replica holding a route to an instance on a worker that has disappeared
- **WHEN** the route fails with a connection error and the instance is used again
- **THEN** the route is invalidated and the instance is treated as lost or restored according to notebook rules

#### Scenario: Internal network details are not exposed

- **GIVEN** a worker route failure containing an internal address
- **WHEN** the client-facing error response is returned
- **THEN** internal host addresses and dial details are omitted
