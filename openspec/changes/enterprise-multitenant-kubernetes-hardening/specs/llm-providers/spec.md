# Spec Delta

## MODIFIED Requirements

### Requirement: Instances consume providers through the llm extension

The system SHALL let an instance grant the `llm` capability extension, which SHALL consume the workspace's registered providers. The instance SHALL choose the provider and model per call in code; the server and console MUST NOT hardcode vendor model ids. Only the provider selected for a call SHALL have its configuration and referenced secrets resolved for that call. Provider adapter extensions SHALL be hidden from instance creation.

#### Scenario: The instance calls a workspace provider

- **GIVEN** an instance granting `ext.llm` and a workspace provider `openai`
- **WHEN** the script calls `ext.llm.respond` with provider `openai` and a model from its catalogue
- **THEN** the call uses that provider configuration and returns text and usage

#### Scenario: An unregistered provider is refused

- **GIVEN** a script naming a provider that the workspace never registered
- **WHEN** it calls the llm extension
- **THEN** the call fails before any network request

#### Scenario: Unused provider secrets are not injected

- **GIVEN** a workspace with providers `openai` and `internal-search` whose configurations reference different secrets
- **WHEN** an instance calls only `openai`
- **THEN** only `openai`'s referenced secret material is resolved for that call and `internal-search`'s secret is absent from the execution boundary
