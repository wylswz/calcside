# Standard Library Specification

## Purpose

Define the pure, deterministic utility modules available to Starlark scripts and extensions, their bounds, and the `help` discovery surface. These utilities grant no authority: they cannot read files, make requests, read secrets or consult the host clock.

## Requirements

### Requirement: Utility modules are pure and deterministic

The system SHALL expose `json` and `math` plus the utility modules `url`, `csv`, `base64`, `hashlib`, `regex`, `datetime`, `stats`, `dist`, `series`, `decimal` and `linalg` to instance scripts and extension module initialization. Every utility MUST be a pure function over supplied values, MUST produce identical results for identical inputs on a pinned runtime version, and MUST NOT read files, perform network I/O, inspect the host, expand secret references or obtain the current time.

#### Scenario: The utility modules are present

- **GIVEN** a running instance
- **WHEN** a script calls `help()`
- **THEN** the output lists the utility modules with a one-line description each

### Requirement: Test and assertion modules support isolated testing

The system SHALL expose `test.monkey_patch` and the `assert` module (`true`, `false`, `eq`, `ne`, `contains`, `len`, `raises`, `fail`) to Starlark scripts. Assertions SHALL fail with a bounded assertion error when their condition is not met.

#### Scenario: Assertions fail with a bounded assertion error

- **GIVEN** a script calling `assert.eq(1, 2)` or `assert.raises(fn)`
- **WHEN** the assertion condition is not met
- **THEN** the call fails with an assertion error naming the mismatch or missing error

#### Scenario: The utility modules are present

- **GIVEN** a running instance
- **WHEN** a script calls `help()`
- **THEN** the output lists the utility modules with a one-line description each

#### Scenario: Utilities cannot reach the network or clock

- **GIVEN** a script with no network capability
- **WHEN** it uses `url.parse` and `datetime.parse_rfc3339` on supplied strings
- **THEN** both calls succeed without any network access or system-time lookup

### Requirement: CSV and URL handling are standards-based

The system SHALL parse CSV with quoted fields, escaped quotes, embedded newlines, CRLF and LF, and SHALL reject invalid UTF-8 rather than guessing an encoding. `csv.parse_dicts` SHALL reject duplicate or empty header names and inconsistent row widths by default. URL utilities SHALL separate query escaping from path-segment escaping, SHALL preserve repeated query values, and SHALL NOT act as an allowlist or DNS resolver.

#### Scenario: Quoted CSV fields parse correctly

- **GIVEN** CSV text with a quoted field containing a comma and an embedded newline
- **WHEN** the script calls `csv.parse`
- **THEN** the quoted content stays in one cell and surrounding cells keep their positions

#### Scenario: Duplicate headers are refused

- **GIVEN** CSV text whose header repeats a column name
- **WHEN** the script calls `csv.parse_dicts`
- **THEN** the call fails with an error that identifies the header position

### Requirement: Numeric modules bound their work

The system SHALL bound numeric work: `stats` SHALL accept at most 100,000 values, every `linalg` matrix axis SHALL be at most 256, regression SHALL allow at most 64 predictors and 1,000,000 design cells, and `decimal` operands SHALL be limited to 128 characters with at most 1,000 result digits. Results MUST be finite: NaN, infinity and negative zero SHALL NOT escape to scripts. Panics from the numeric backend SHALL be recovered as errors.

#### Scenario: An oversized stats input fails

- **GIVEN** a list longer than 100,000 values
- **WHEN** the script passes it to `stats.mean`
- **THEN** the call fails with an input-limit error and no partial result is returned

#### Scenario: Non-finite results are rejected

- **GIVEN** numeric inputs that would produce an infinite or NaN result
- **WHEN** the script calls the numeric function
- **THEN** the call returns an error instead of a non-finite value

### Requirement: Help exposes bounded, consistent documentation

The system SHALL provide `help(name)` in every integration. `help()` SHALL list modules and granted capabilities, `help("module")` SHALL list that module's functions with signatures, `help("capability")` and `help("ext.alias")` SHALL list operations, and `help("module.function")` SHALL return the full signature and description. Output SHALL be bounded by static metadata, and an unknown name SHALL fail with an error that lists close matches.

#### Scenario: Module help lists signatures

- **GIVEN** a running instance
- **WHEN** the script calls `help("stats")`
- **THEN** each function of `stats` appears once with its signature line

#### Scenario: Unknown help names suggest matches

- **GIVEN** a running instance
- **WHEN** the script calls `help("stat")`
- **THEN** the call fails with an error naming close matches such as `stats`

#### Scenario: Help reveals only granted capabilities

- **GIVEN** an instance whose spec grants no `net` capability
- **WHEN** the script calls `help("net")`
- **THEN** the call reports that the capability is not available and lists no operations
