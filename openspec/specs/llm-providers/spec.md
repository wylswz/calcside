# LLM Providers Specification

## Purpose

Define workspace-level LLM provider registration and the provider extension protocol consumed by instances. Providers are configured once per workspace, addressed through a capability extension, and audited without exposing prompts or completions.

## Requirements

### Requirement: Providers are registered per workspace

The system SHALL expose workspace-scoped provider management under `/api/v1/llm-providers`. A provider SHALL have a name, a source naming a provider extension, model metadata and configuration. Configuration SHALL reference vault secrets rather than embed credentials. Providers SHALL be visible only within their workspace.

#### Scenario: A provider is workspace-scoped

- **GIVEN** a provider registered in workspace A
- **WHEN** a caller in workspace B lists providers
- **THEN** the provider is absent

#### Scenario: Credentials are references

- **GIVEN** a provider configuration naming vault secret `OPENAI_PROD`
- **WHEN** the provider is read back
- **THEN** the configuration contains the reference and never the secret value

### Requirement: Provider adapters declare the llm interface

The system SHALL require provider extensions to declare `interface: llm`, publish their model catalogue, and implement the `respond` and `structured` operations. The `respond` operation SHALL return text, finish reason and token usage; `structured` SHALL validate the result against the caller's JSON Schema in Go and MUST NOT return unvalidated text as structured data.

#### Scenario: Structured output is validated

- **GIVEN** a schema requiring an integer `score`
- **WHEN** a provider returns text that does not satisfy the schema
- **THEN** the operation fails instead of returning the unvalidated text

#### Scenario: A provider without the interface is not selectable

- **GIVEN** an extension that does not declare `interface: llm`
- **WHEN** a provider is registered from that source
- **THEN** registration fails with a manifest error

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

### Requirement: LLM audit records metadata, never content

The system SHALL record provider, model, input and output token counts, finish reason, tool call count, tool call names and latency in audit metadata. Audit and hook metadata MUST NOT contain prompts, completions, tool call arguments or API keys.

#### Scenario: Audit has no prompt text

- **GIVEN** a completed llm call
- **WHEN** its audit event is read
- **THEN** it contains model and token metadata and no message content

### Requirement: Providers support normalized tool calling for agent loops

The system SHALL allow `ext.llm.respond` to accept `tools` and `tool_choice` in `options`, and multi-turn `assistant` (`tool_calls`) and `tool` (`tool_call_id`, `name`, `content`) messages across built-in providers. Responses SHALL return normalized `tool_calls` (`[{id, name, arguments}]`) and set `finish_reason` to `"tool_calls"` whenever tool calls are returned. `ext.llm.extension_tools` SHALL derive normalized tool definitions from granted extension manifests.

#### Scenario: A multi-turn agent loop dispatches tool calls

- **GIVEN** an instance granting `ext.llm` and another extension
- **WHEN** the script passes `ext.llm.extension_tools()` to `ext.llm.respond`, executes returned `tool_calls`, and sends back `ext.llm.tool_result`
- **THEN** the loop completes with the model's final answer and audit records only tool names and counts without arguments

### Requirement: Provider streaming is optional

The system SHALL allow a provider extension to implement an optional `stream` operation. A provider without it SHALL fail with `unsupported_stream` before any network call, and there SHALL be no buffered fallback that pretends to stream.

#### Scenario: Non-streaming providers fail explicitly

- **GIVEN** a provider adapter without `stream`
- **WHEN** a script calls `ext.llm.stream`
- **THEN** the call fails with `unsupported_stream` and sends no request
