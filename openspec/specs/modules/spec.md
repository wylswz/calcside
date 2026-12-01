# Modules Specification

## Purpose

Define workspace-scoped Starlark libraries: mutable drafts, immutable published versions, attachment through the instance or application spec, and `load()` resolution. A module is source, not a capability; it inherits the consumer's boundary and never widens it.

## Requirements

### Requirement: Modules are workspace-scoped Starlark libraries

The system SHALL store modules per workspace as trees of `.star` files plus an optional root `module.yaml`. A module SHALL have a mutable draft guarded by a draft version and zero or more immutable published versions. Deleting a module SHALL NOT affect instances or replicas that already hold snapshots, and later creation from a spec naming it SHALL fail closed.

#### Scenario: A deleted module fails the next create

- **GIVEN** a saved spec naming a module that was deleted
- **WHEN** someone creates an instance from the spec
- **THEN** creation fails with an unknown-module error and the existing instance is unaffected

#### Scenario: Draft edits do not change published versions

- **GIVEN** a module with published version 3
- **WHEN** the draft is edited
- **THEN** version 3 still resolves to its original content sum

### Requirement: Versions are immutable and content-pinned

The system SHALL assign monotonically increasing integer versions on publish and identify each version by its `h1:` tree sum. A published version MUST NOT change. The spec SHALL attach modules by alias with `name`, `version` and `sum`; version 0 SHALL resolve to the latest published version at create time, and the resolved reference SHALL be pinned in the stored spec.

#### Scenario: A published version is reproducible

- **GIVEN** a module version published with sum S
- **WHEN** an instance attaches that version
- **THEN** the stored spec records the same sum and later creates resolve the same content

#### Scenario: Version zero resolves to latest at create

- **GIVEN** a module with versions 1 and 2
- **WHEN** a spec attaches version 0
- **THEN** the instance is created with version 2 and its sum pinned

### Requirement: Module code is reached through load addresses

The system SHALL expose attached modules under `load("@alias/path.star", ...)` in instance exec and application programs. Loads SHALL resolve only against the consumer's module snapshots and release files; the system MUST NOT fall back to the host filesystem or the network.

#### Scenario: A load resolves through the alias

- **GIVEN** a spec mounting module `strkit` as alias `str`
- **WHEN** code calls `load("@str/text.star", "slug")`
- **THEN** the function is loaded from the pinned module snapshot

#### Scenario: An unknown alias fails the load

- **GIVEN** code loading `@missing/text.star`
- **WHEN** the program initializes
- **THEN** initialization fails and the program does not run

### Requirement: Module code inherits the consumer's boundary

The system SHALL compile and initialize module code inside the consumer's module graph with the consumer's predeclared environment. A module that calls `net.post` SHALL require the consumer's `net` grant, and every call SHALL use the consumer's gate, policies, secrets and audit. A module MUST NOT grant a capability or widen network hosts.

#### Scenario: A module cannot widen authority

- **GIVEN** an instance without `net`
- **WHEN** its module calls `net.post`
- **THEN** the call fails as out of scope

### Requirement: Extension dependencies cascade as pinned installs

A module manifest MAY declare extension dependencies pinned to `source` and `h1:` sum. Attaching the module SHALL merge those extensions into the consumer's spec as ordinary, gated extension installs, pinned to the exact revisions the module version was published against. The cascade SHALL install extension code only; configuration and credentials SHALL come from the consumer.

#### Scenario: Attaching a module installs its extensions

- **GIVEN** a module version declaring `contrib/tavily@0.1.0`
- **WHEN** an instance attaches it
- **THEN** the stored spec contains the pinned Tavily extension and the consumer's own config

#### Scenario: A cascade does not grant base capabilities

- **GIVEN** a module whose extension depends on `net`
- **WHEN** the consumer does not grant `net`
- **THEN** creation fails naming the missing grant

### Requirement: Module dependencies are exactly one level deep

The system SHALL NOT allow a module to depend on another module. The dependency graph SHALL be consumer to modules to extensions, and cycles or nested module dependencies SHALL be rejected.

#### Scenario: A module cannot attach another module

- **GIVEN** a module manifest that names another module
- **WHEN** the module is published or validated
- **THEN** validation fails with a module-dependency error
