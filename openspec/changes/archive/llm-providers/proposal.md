# Proposal

## Why

Every model vendor exposes the same chat-in, text-or-structured-out interface behind different wire formats, but scripts could only reach them with `net.post`, with no shared contract, usage accounting or schema validation.

## What Changes

Ship provider extensions that declare `interface: llm`, register per workspace through the provider API, and expose `respond` and `structured` through the `llm` capability extension. Provider and model are chosen per call; no vendor model ids are hardcoded. A native Go `llm` capability is deferred.

## Capabilities

### New Capabilities

- `llm-providers`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Provider API and store, provider extension manifests, `contrib/llm`, instance spec, audit metadata and console provider pages.
