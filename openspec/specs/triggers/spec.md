# Triggers Specification

## Purpose

Define the platform-neutral application trigger abstraction supporting webhook (push) and subscription/polling (pull) modes, signed webhook ingress with delivery deduplication, and concrete provider adapters starting with GitHub.

## Requirements

### Requirement: Triggers are platform-neutral and bind to an application

The system SHALL allow workspace editors to register named triggers on an application under `/api/v1/applications/{id}/triggers`. Each trigger SHALL name a registered provider adapter, a mode (`webhook` or `subscription`), and provider-validated configuration, and SHALL always invoke the application's published live release.

#### Scenario: Creating a GitHub webhook trigger returns a callback URL and one-time secret

- **GIVEN** an application in a workspace with `--secret-key` configured
- **WHEN** an editor creates a `github` trigger in `webhook` mode
- **THEN** the response returns the trigger, its callback URL `/api/v1/triggers/webhooks/{id}`, and the signing secret once while storing only the sealed ciphertext

### Requirement: Webhook ingress verifies signatures and deduplicates deliveries

`POST /api/v1/triggers/webhooks/{id}` SHALL verify the provider's HMAC signature in constant time before processing, acknowledge provider ping events without invoking the application, filter events according to trigger configuration, and deduplicate repeated delivery IDs via persisted `trigger_deliveries` records.

#### Scenario: A forged GitHub signature is rejected

- **GIVEN** an enabled GitHub webhook trigger
- **WHEN** a caller posts a payload with an invalid `X-Hub-Signature-256`
- **THEN** the request fails with `unauthorized` and the application is not invoked

#### Scenario: A duplicate GitHub delivery is deduplicated

- **GIVEN** a valid GitHub `issues` webhook already dispatched with `X-GitHub-Delivery: del-1`
- **WHEN** the same delivery is posted again
- **THEN** the response reports `deduplicated` and the application is not invoked a second time
