# Design

The MCP package takes the run service as an `Interrupts` interface. Workspace
and application servers register three read/write tools:

- `list_interrupts` with status/resumable/cursor filters;
- `get_interrupt` with decrypted context/event and resume eligibility;
- `resume_interrupt` with a raw JSON object event.

The run service remains the authorization authority; MCP adds no bypass.
