# Design

## Instruction content

Instructions cover:

- instance = ephemeral TTL sandbox; application = durable draft/release;
- notebook sections are modules; names flow through the dependency graph;
- draft/test/invoke/publish and version CAS;
- capabilities, extensions, modules, policies, secrets and limits;
- extension discovery through `extensions`;
- application spec shape and the `input_schema` / `output_schema` distinction.

## Application creation

`create_application` accepts `name`, optional `spec`, `input_schema` and
`output_schema`. Free-form JSON is read from the original request so numeric
precision and explicit nulls survive. The tool returns the id, version and
application MCP path.

Workspace `/mcp` also exposes `application`, `read_application_section`,
`read_application_section`, `write_section`, `delete_section`,
`update_settings`, `test`, application test-case tools, `check_release` and
`invoke`, all keyed by `application_id`. This lets an App development key complete the draft loop on
one MCP connection. `/mcp/applications/{id}` remains for resource keys.
