# Proposal

## Why

An instance is a playground whose results depend on leftover state. There is no way to take code that works and serve it on demand for someone else under a separate access rule.

## What Changes

Add a Studio mode where every run starts from scratch, projects of `.star` files, named environments, immutable releases and endpoints served in an environment. The contract is: if it runs in dev, it runs in production.

## Capabilities

### New Capabilities

- `environments`

### Modified Capabilities

None.

## Impact

Engine, runtime, API, store, console and access; builds on the persistent-instance release and serving work.
