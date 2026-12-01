# Proposal

## Why

Every extension secret field was configured per instance by choosing a vault entry, which was repetitive and error-prone, while manifests only suggested a conventional name.

## What Changes

Bind vault secrets to extension secret fields through `spec.environment`, with a `default` binding used for execution and descriptor-only validation for other bindings. Generated names are deterministic and plaintext is never stored; the spec remains explicit and self-contained.

## Capabilities

### New Capabilities

- `extensions`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Spec normalization, extension manifest binding, secret descriptors, console editor and validation tests.
