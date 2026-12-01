# Notebooks Specification

## Purpose

Define instance notebooks: named sections of code, their dependency graph, run states, dependency-ordered execution, and restoration after a process is lost. The notebook is the durable source of an instance's state; the process is disposable.

## Requirements

### Requirement: Sections are named, described code units

The system SHALL store an ordered list of notebook sections per instance, each with a unique name matching `[a-z][a-z0-9_]{0,47}`, a required one-line description of at most 200 characters, code of at most 256 KiB, and a `rerun` mode of `safe` (default) or `once`. A notebook SHALL hold at most 200 sections. Server-derived `defines`, `uses`, `effects` and run state SHALL be computed from stored code and facts, never authored.

#### Scenario: A section needs a description

- **GIVEN** an exec with `section` metadata that omits the description
- **WHEN** the request is made
- **THEN** the request fails with `bad_request` and no section is stored

#### Scenario: The section limit is enforced

- **GIVEN** a notebook with 200 sections
- **WHEN** a new section is added
- **THEN** the request fails with a limit error

### Requirement: Sections are stored even when their run fails

The system SHALL create or replace a section before running it, so failed runs, including code that does not parse, are preserved with state `failed` and their error. Re-sending corrected code under the same name SHALL replace the section and rerun it.

#### Scenario: A failing section is kept

- **GIVEN** a new section whose code raises at runtime
- **WHEN** the exec completes
- **THEN** the section exists with state `failed` and the error is readable later

#### Scenario: Corrected code replaces the failed section

- **GIVEN** a failed section named `clean`
- **WHEN** the user sends corrected code for `clean`
- **THEN** the section's code is replaced, its derived facts are recomputed and the new run decides its state

### Requirement: Scratch execs do not become sections and count as drift

The system SHALL allow a plain exec without section metadata for probing and SDK use. A scratch exec that binds or rebinds a top-level name SHALL increment the instance's drift counter and SHALL report that drift. Scratch code SHALL NOT be stored in the notebook and SHALL NOT survive restoration.

#### Scenario: Scratch mutation is drift

- **GIVEN** a notebook instance
- **WHEN** a scratch exec assigns a new top-level name
- **THEN** the result reports increased drift and the notebook is unchanged

#### Scenario: Scratch code is not a section

- **GIVEN** an instance with no sections
- **WHEN** a scratch exec succeeds
- **THEN** the notebook still has no sections

### Requirement: The dependency graph is the execution model

The system SHALL build the notebook graph from each section's saved code on every read. An edge SHALL exist from each provider of a name to each consumer. Diagnostics SHALL be `duplicate_define`, `missing_provider`, `cycle` and `parse_error`; a duplicate name SHALL be ambiguous only when something reads it, and a cycle SHALL report one concrete path per strongly connected component. The topological order SHALL be deterministic.

#### Scenario: A provider positioned later still runs first

- **GIVEN** section `report` reads `rows` and section `clean` (positioned later) defines `rows`
- **WHEN** `report` is run
- **THEN** `clean` runs before `report`

#### Scenario: An unread duplicate is harmless

- **GIVEN** two sections that each bind a temporary name nobody reads
- **WHEN** the graph is built
- **THEN** no `duplicate_define` diagnostic is emitted

#### Scenario: A read duplicate blocks the run

- **GIVEN** two sections defining `rows` and a third reading `rows`
- **WHEN** a run includes the reader
- **THEN** the run is refused with `graph_blocked` and nothing executes

### Requirement: Run states propagate over dependency edges

The system SHALL derive section state as `not_run`, `failed`, `stale` or `fresh`. A `fresh` section SHALL become `stale` when any provider is not fresh or ran after it. Staleness SHALL be advisory and static; the system MUST NOT automatically re-execute stale sections.

#### Scenario: Editing a provider stales its consumer

- **GIVEN** a fresh consumer whose provider's code is edited without running
- **WHEN** the notebook is read
- **THEN** the consumer is reported `stale`

#### Scenario: Running a provider after a consumer stales the consumer

- **GIVEN** a consumer that ran, then a provider that ran later
- **WHEN** the notebook is read
- **THEN** the consumer is `stale` because its provider is newer

### Requirement: Runs select targets and execute in dependency order

The system SHALL accept one section name, a list, `"all"` or `"stale"` as run targets. A run SHALL resolve the targets plus all transitive providers, execute them serially in topological order, and stop at the first failure. Bulk selections SHALL skip a `once` section that already succeeded, unless it re-enters as an upstream; explicitly named targets SHALL always run. A `dry_run` SHALL return the plan without executing, claiming a lease or restoring an instance.

#### Scenario: A stale run reuses fresh upstream

- **GIVEN** a stale consumer whose provider is fresh
- **WHEN** `run(sections="stale")` is called
- **THEN** the report reuses the fresh provider and runs only the consumer

#### Scenario: A once section is skipped in bulk

- **GIVEN** a `once` section that succeeded earlier
- **WHEN** `run(sections="all")` is called
- **THEN** that section is skipped and the report says why

#### Scenario: Dry run executes nothing

- **GIVEN** a notebook with stale sections
- **WHEN** a run is requested with `dry_run=true`
- **THEN** the response describes planned and reused sections and no execution record is created

### Requirement: Exec with a section runs non-fresh upstream first

The system SHALL save a section and plan its execution under one lease. Non-fresh upstream sections SHALL run first as their own executions and be reported in `upstream`; fresh upstream SHALL be reused without a new record. A blocking diagnostic SHALL still save the section, and the request SHALL return `graph_blocked` prefixed with `section saved; `. A failing upstream SHALL return `upstream_failed` and the target SHALL NOT run.

#### Scenario: Upstream failure prevents the target

- **GIVEN** a target section whose upstream fails
- **WHEN** the target is executed with section metadata
- **THEN** the response is `upstream_failed`, the target does not run, and the target section's saved code remains

### Requirement: A lost instance is restored empty on first use

The system SHALL treat an instance whose process is gone as `lost`. Read-only calls SHALL work on a lost instance without restoring it. The first exec or run SHALL replace the process with a fresh empty one under the same id, stored spec, epoch and incremented incarnation, SHALL execute no code, and SHALL return `instance_restored`. Restoration MUST NOT rebuild globals or `/work`. A reference that no longer resolves SHALL fail restoration and leave the instance `lost`.

#### Scenario: Restoration does not run code

- **GIVEN** a lost instance with five sections
- **WHEN** the caller execs code
- **THEN** the response is `instance_restored`, all sections are `not_run`, and nothing executed

#### Scenario: Reading does not restore

- **GIVEN** a lost instance
- **WHEN** the caller reads the notebook outline
- **THEN** the outline is returned and the instance stays `lost`

#### Scenario: An unresolved secret blocks restoration

- **GIVEN** a lost instance whose stored spec references a deleted secret
- **WHEN** the caller attempts to run
- **THEN** restoration fails naming the reference and the instance stays `lost`

### Requirement: Notebook writes use optimistic concurrency

The system SHALL version notebook writes with a revision. A write carrying a stale revision SHALL fail with a conflict and SHALL return the current outline, so an agent and a human cannot silently overwrite each other.

#### Scenario: A stale section write conflicts

- **GIVEN** a client that read revision 4
- **WHEN** it saves a section after the revision advanced to 5
- **THEN** the write fails with a conflict and returns the current outline

@acceptance
#### Scenario: A section is stored and reported fresh
- **GIVEN** a running instance with no capabilities
- **WHEN** I execute section "config" described "shared inputs" with code "x = 40"
- **THEN** the exec succeeds
- **AND** the section state is "fresh"
- **WHEN** I read the notebook
- **THEN** the notebook has 1 section
- **AND** section "config" has state "fresh"

@acceptance
#### Scenario: A consumer becomes stale when its provider changes
- **GIVEN** a running instance with no capabilities
- **WHEN** I execute section "config" described "shared inputs" with code "x = 40"
- **AND** I execute section "answer" described "uses config" with code "y = x + 2"
- **THEN** the exec succeeds
- **WHEN** I change section "config" to code "x = 1"
- **AND** I read the notebook
- **THEN** section "answer" has state "stale"
- **WHEN** I run the "stale" sections
- **THEN** the run report has "answer" with status "ok"
