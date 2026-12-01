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

The system SHALL let workers register a validated `host:port` through the signed `/internal/v1/nodes/register` callback. The shared `serving_nodes` table SHALL be the membership authority for every API replica, using boot and incarnation fences and a 45-second heartbeat TTL. There SHALL be no static worker list.

#### Scenario: A worker joins without configuration

- **GIVEN** a worker started with the shared key and API address
- **WHEN** it boots
- **THEN** it registers itself and becomes eligible for placement

#### Scenario: A silent worker leaves the pool

- **GIVEN** a registered worker that stops heartbeating
- **WHEN** the 45-second TTL passes
- **THEN** it is no longer eligible for new placement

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

The system SHALL place each child in its own cgroup v2 group when `--instance-memory-max` is configured. Without usable cgroup v2 the system SHALL warn and run uncapped rather than silently pretending the cap applies.

#### Scenario: The cap is enforced where cgroups exist

- **GIVEN** a Linux host with cgroup v2 and a configured memory maximum
- **WHEN** an instance allocates past the cap
- **THEN** the child is killed and the execution reports a memory-limit failure

#### Scenario: No cgroup support is reported

- **GIVEN** a host without usable cgroup v2
- **WHEN** the worker starts with a memory maximum
- **THEN** it logs a warning and continues uncapped

### Requirement: Command and shared packages keep their roles

The system SHALL keep API-only implementations under the API command package, worker configuration and callbacks under the worker command package, and shared contracts and execution code under the shared module. Shared code MUST NOT import command packages, and an architecture test SHALL enforce the boundary.

#### Scenario: A shared package importing a command package fails

- **GIVEN** a shared package that imports the API command package
- **WHEN** the architecture test runs
- **THEN** it fails and names the import
