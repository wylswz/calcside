# Streams Specification

## Purpose

Define pull-based streams: one-shot, single-cursor iterables produced on demand by the owning execution, plus the `stream` module, `net.stream` and provider streaming. Streams are read cursors inside one exec, not new authority, and they never cross the worker or API boundary as live handles.

## Requirements

### Requirement: A stream is a one-shot single-cursor iterable

The system SHALL expose `Stream` as a native Starlark value implementing iteration with exactly one active iterator. Pulling SHALL be ordered and destructive; a stream MUST NOT be replayed or pre-buffered wholesale. Aliases SHALL share the cursor and close state, and nested or concurrent consumption SHALL fail with a scope fault.

#### Scenario: A second iterator is refused

- **GIVEN** a stream being consumed by a `for` loop
- **WHEN** the same stream is iterated again before the first finishes
- **THEN** the second iteration fails with a scope fault

#### Scenario: Items are not replayed

- **GIVEN** a stream that delivered two items
- **WHEN** the script calls `.next()` again
- **THEN** it receives the next item, not a replay of the earlier ones

### Requirement: next and close expose explicit cursor control

The system SHALL make `.next()` return `(has_value, value)`, where `(False, None)` is EOF and `(True, None)` is a legitimate `None` payload. `.close()` SHALL be idempotent and SHALL be the caller's early-stop control. An iterator's `Done` (break, return or unwind) SHALL release only the cursor, leaving the stream open for later `.next()` or iteration.

#### Scenario: Early break releases the cursor without closing

- **GIVEN** a stream with remaining items
- **WHEN** a `for` loop breaks
- **THEN** the stream stays open and a later `.next()` can continue

#### Scenario: Close is idempotent

- **GIVEN** an open stream
- **WHEN** the script calls `.close()` twice
- **THEN** both calls succeed and the stream reports exhausted

### Requirement: Every stream is owned by one execution scope

The system SHALL register every stream in its owner execution scope at creation and SHALL capture the owner thread. Operations from another scope or thread SHALL be rejected. EOF, timeout, cancellation, step or memory limits and exec teardown SHALL close registered streams, including never-consumed and never-closed handles.

#### Scenario: A never-consumed stream is cleaned up

- **GIVEN** a script that opens a stream and never reads it
- **WHEN** the exec ends
- **THEN** the underlying resource is closed before the gate is disarmed

#### Scenario: Cross-exec access is rejected

- **GIVEN** a stream handle stored in a global from an earlier exec
- **WHEN** a later exec tries to read it
- **THEN** the operation fails with a scope error

### Requirement: Streams are opaque and never inspected

The system SHALL make a stream opaque: no length, indexing, hashing or JSON encoding. Truthiness, `String`, REPL inspection and `Freeze` SHALL NOT pull or render body bytes. Streams SHALL be rejected recursively in application output, interrupt context and JSON values.

#### Scenario: Inspection does not consume

- **GIVEN** an open stream
- **WHEN** the REPL inspects the value
- **THEN** no item is pulled and the repr stays opaque

#### Scenario: A stream cannot be JSON output

- **GIVEN** an application that tries to return `{"events": stream}`
- **WHEN** the output is converted
- **THEN** conversion fails instead of serializing the handle

### Requirement: The stream module is engine-level, not a grant

The system SHALL provide `stream.new(next_fn)` and `stream.sse(source)` in engine globals and the extension predeclared environment. `stream.new` SHALL invoke `next_fn` synchronously on the owner thread per pull and SHALL require a `(bool, value)` return. The module SHALL work only inside an active execution scope and MUST NOT grant I/O; capability calls made by a callback SHALL still go through that capability's gate.

#### Scenario: A malformed next_fn fails

- **GIVEN** `stream.new` whose callback returns a single value
- **WHEN** the stream is pulled
- **THEN** the pull fails with an argument error

#### Scenario: SSE framing is incremental

- **GIVEN** a byte stream split across chunk boundaries with comments and multiline data
- **WHEN** `stream.sse` consumes it
- **THEN** events are emitted with `event`, `data` and `id`, comments are ignored and an incomplete final event is discarded

### Requirement: net.stream keeps the request boundary and streams the body

The system SHALL provide `net.stream(method, url, body, headers)` returning status, headers and a byte stream body. It SHALL apply exactly the same method, host, DNS pinning, private-network policy, redirect, header and secret rules as `net.request`. Non-2xx responses SHALL still return their status and a readable body.

#### Scenario: Streaming does not bypass host rules

- **GIVEN** an instance whose `allow_hosts` excludes `example.com`
- **WHEN** the script calls `net.stream` for `example.com`
- **THEN** the call is denied and no connection is opened

#### Scenario: Redaction spans chunk boundaries

- **GIVEN** a known secret split across two response chunks
- **WHEN** the body is consumed
- **THEN** no chunk exposes any part of the secret and the stream flushes safely at EOF

### Requirement: Streaming respects cumulative bounds and gated phases

The system SHALL charge all raw response bytes, including discarded framing and redacted bytes, against the request's cumulative response cap. Every open, pull and close SHALL run gate before/after hooks under the originating capability and operation with a stream id. An after-hook denial SHALL close the stream and deliver no further chunk, and final metadata SHALL record status and counts without bodies.

#### Scenario: The byte cap is cumulative

- **GIVEN** a response whose chunks individually fit but together exceed the cap
- **WHEN** the stream is consumed
- **THEN** consumption fails with a limit error and no further bytes are delivered

#### Scenario: A denial closes the stream

- **GIVEN** a policy that denies a later pull
- **WHEN** the consumer pulls again
- **THEN** the stream closes, that pull yields no chunk and one final audit record is written

### Requirement: Provider streaming is optional and terminal-event driven

The system SHALL support an optional provider `stream` operation exposed as `ext.llm.stream`. A provider without streaming SHALL fail with `unsupported_stream` before any network call. Events SHALL be `text_delta` followed by exactly one terminal `done` with the provider's actual usage; abrupt EOF, malformed frames or provider errors SHALL fail the stream and MUST NOT synthesize `done`.

#### Scenario: An unsupported provider fails early

- **GIVEN** a provider extension without a stream operation
- **WHEN** the script calls `ext.llm.stream`
- **THEN** the call fails with `unsupported_stream` and no request is sent

#### Scenario: A truncated stream is an error

- **GIVEN** a provider stream that ends after text deltas without `done`
- **WHEN** the consumer reaches EOF
- **THEN** the stream fails and no final usage is claimed
