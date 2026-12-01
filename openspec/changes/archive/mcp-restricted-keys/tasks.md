# Tasks

## 1. Restricted keys

- [x] 1.1 Store the key spec, max instances and creating key on instances.
- [x] 1.2 Validate key specs with the instance-spec path and reject inline secrets.
- [x] 1.3 Enforce restricted create, access, listing, audit and instance limits.

## 2. MCP endpoint

- [x] 2.1 Serve stateless streamable HTTP at `POST /mcp` with API-key-only auth.
- [x] 2.2 Expose create, exec, list/read files and delete tools through the sandbox service.
- [x] 2.3 List file tools only when the spec grants `fs`.

## 3. Documentation and console

- [x] 3.1 Add module summaries and the `help` builtin.
- [x] 3.2 Trim the prompt to summaries and update goldens.
- [x] 3.3 Show access type on the keys page and MCP client snippets after creation.
