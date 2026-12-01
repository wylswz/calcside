# EP-0029: API key creation and MCP onboarding

- **Status:** Draft
- **Created:** 2026-12-01
- **Related:** [EP-0008](../archive/mcp-restricted-keys/design.md) (API keys and MCP), [EP-0012](../archive/instance-addons-and-workflow/design.md) (shared permission editor), [EP-0028](../archive/application-development-mcp/design.md) (application MCP)
- **Supersedes:** EP-0008's rule that `/mcp` accepts restricted keys only; EP-0028's console decision that application development lives only in the Application page.

## Summary

API key creation is one workspace with one explicit **access type** and one
**connection result**. The access type decides the scope and the request
fields. The scope decides the MCP endpoint. The key's authority decides which
MCP tools are exposed.

MCP is a transport, not a privilege tier. Every key created here gets an MCP
endpoint and a matching client guide:

- workspace-scoped keys use `/mcp`;
- application-scoped keys use `/mcp/applications/{id}`;
- instance-bound keys use `/mcp/instances/{id}`.

The current modal is not the right surface. A restricted key's permission
configuration is the main part of creation, not an optional advanced panel.
The post-creation MCP guide is the main result, not a conditional detail. The
flow moves to a dedicated page and reuses the instance permission editor.

## Problem

The current global **API keys → New key** modal is a single small form with
several unrelated kinds of authority:

- **Restricted** keys carry an instance spec (capabilities, network, files,
  extensions, policies, secrets references and limits) plus a live-instance
  cap.
- **Full access** keys have the owner's workspace-wide API authority.
- **View only** keys can read but cannot run code.
- **Application** keys are bound to one application and may be invoke-only or
  agent-development keys.

Putting all of them in a modal hides the part that matters most. A restricted
key needs the same permission editor as instance creation; in a modal that
editor is either below the fold or clipped by a fixed dialog body. The user
cannot review the boundary they are about to hand to an agent.

The MCP result is inconsistent:

- Restricted keys get `/mcp` and client snippets.
- Full access keys are rejected by `/mcp`, even though the same key already
  has broader REST authority. That is a special case in the UI, not a
  meaningful security boundary.
- View-only keys have no MCP path even though read-only notebook and file
  tools are safe.
- Application invoke keys have no MCP path even though invoking the published
  application is exactly what an agent needs.
- Application development keys use `/mcp/applications/{id}`, but that flow was
  only exposed from the Application page rather than from the global API key
  surface.

The result is a key that may be created without the user knowing what it can
reach or how to connect an agent.

## Goals

1. One global API key creation flow for every key type.
2. Access type is chosen explicitly before scope fields are shown.
3. Restricted keys use the full instance permission editor and a review of
   the resulting boundary.
4. Every key gets an MCP endpoint and a client guide after creation.
5. The endpoint is chosen by scope, never by access type:
   - workspace scope → `/mcp`;
   - application scope → `/mcp/applications/{id}`;
   - instance scope → `/mcp/instances/{id}`.
6. The MCP tool list follows the key's authority. No key is denied MCP merely
   because it is full access or view only.
7. Application development is a global key property, not an Application-page
   special case.
8. The flow has stable geometry and never hides required configuration below
   an unmarked scroll region.

## Non-goals

- OAuth or cookie-authenticated MCP access.
- Editing a key after creation. Revoke and recreate remains the model.
- Granting authority a key did not already have. MCP tools call the same
  services as REST, under the same authorization.
- Managing policies, secrets or extensions from the key flow.
- Publishing, rolling back or deleting an application from MCP.

## Key model

| Access type | Request fields | Authority | MCP endpoint | MCP tool surface |
|---|---|---|---|---|
| Restricted | `spec`, `max_instances` | Create and use only instances created by this key from the fixed spec | `/mcp` | Workspace tools; the service enforces the spec and instance ownership |
| Full access | none | Workspace-wide API authority, subject to session-only operations | `/mcp` | All workspace tools |
| View only | `view_only` | Read instances, runs and files; cannot run code | `/mcp` | Read-only tools: `notebook`, `read_section`, `list_files`, `read_file` |
| Application · invoke | `application_id` | View and invoke one application | `/mcp/applications/{id}` | `application` (read outline) and `invoke` (published release) |
| Application · development | `application_id`, `develop` | View, invoke, edit and test one application draft; cannot publish, roll back or delete | `/mcp/applications/{id}` | Application tools plus `invoke`; no publish, rollback or delete |
| Instance-bound | `instance_id` | One instance | `/mcp/instances/{id}` | Existing instance tools |

MCP rules:

- `/mcp` accepts every workspace-scoped API key: restricted, full access and
  view only. It rejects instance-bound and application-bound keys with a
  message naming their scoped URL.
- `/mcp/instances/{id}` accepts any key with `Run` on that instance. It
  rejects view-only keys.
- `/mcp/applications/{id}` accepts any application-bound key. Invoke-only
  keys get the invoke tool surface; develop keys get the draft tool surface.
- The MCP tool list is generated from the actor's authority, not from the
  presence of an instance spec.
- Every tool call still goes through the service layer, so REST, MCP, audit
  and hooks agree.

## Creation flow

**Route:** `/keys/new`

`New key` on the API keys page navigates here. The Application page's
**Create API key** action deep-links here with the application preselected:
`/keys/new?access=application&application=<id>&mode=develop`.

The route is a workspace, not a modal. It follows the instance creation shape:
a form on the left and a persistent boundary/result summary on the right.

### 1. Basics

- Key name.
- Expiry in days (`0` = never).
- Access type cards:
  - **Restricted instance access** — create and use instances from one fixed
    boundary.
  - **Full workspace access** — the key can reach the whole workspace API.
  - **View only** — read-only workspace access.
  - **Application access** — one application; invoke-only or agent
    development.

The cards are the primary choice. Selecting one changes only the scope
section below and the summary; the page does not resize.

### 2. Scope

**Restricted**

- `Max instances`.
- The shared instance permission editor (`SpecForm` in key mode): compute,
  files, network, extensions, environment/secret references, policies and
  limits.
- The editor is fully visible as the page's main content, not folded into an
  advanced section.
- Advanced JSON remains an alternate mode of the same editor. Switching modes
  must not silently drop fields.
- The right summary lists granted capabilities, network hosts, file access,
  extensions, secret references by name, policies, limits and the instance
  cap. It never shows secret values.

**Full access**

- A warning that the key can create any instance and use every instance and
  vault secret reference.
- No permission editor: the authority is the workspace API.

**View only**

- A statement of what the key can read and that it cannot run code.

**Application**

- Application selector. Empty state links to **New application**.
- Scope choice:
  - **Invoke only** — call the published application.
  - **Agent development** — edit and test the real draft over MCP; publishing
    stays human.
- If the selected application is not editable, development is disabled with
  the reason.

### 3. Review and create

The right summary is the review. It states:

- access type and scope;
- for restricted keys, the boundary and instance cap;
- for application keys, the application and invoke/development mode;
- the exact MCP endpoint and tool surface the key will receive.

`Create key` submits the existing `POST /api/v1/keys` request.

### 4. Result

The result replaces the form in the same page frame:

- the one-time secret with a copy action and a warning that it will never be
  shown again;
- the MCP endpoint and client guide for the key's scope;
- `Done` returns to the API keys list.

Refreshing or leaving after creation must not pretend the secret can be
recovered. The result state is not re-enterable from the key list.

## Connection guide

The guide is chosen by the created key's scope. Every result has an MCP
endpoint.

### Workspace scope

Applies to restricted, full access and view-only keys.

- Endpoint: `{console-origin}/mcp`.
- Client tabs: Claude Code, Cursor / VS Code, Devin, OpenCode, any client.
- One-line authority reminder:
  - restricted: the agent can create and use only this key's instances, with
    the listed capabilities and instance cap;
  - full access: the agent inherits the workspace-wide authority of this key;
  - view only: the agent gets read-only notebook and file tools and cannot
    run code.

### Application scope

Applies to invoke-only and development keys.

- Endpoint: `{console-origin}/mcp/applications/{id}`.
- Client tabs: Claude Code, Cursor / VS Code, Devin, OpenCode, any client.
- One-line authority reminder:
  - invoke: the agent can invoke the published application;
  - development: the agent can edit and test the draft; publishing, rollback
    and deletion stay in the console.

### Instance scope

Applies to instance-bound keys created from an instance's **Connect agent**
action.

- Endpoint: `{console-origin}/mcp/instances/{id}`.
- Same client tabs and snippets.
- The guide names the instance and the key's authority on it.

## API keys list

Each row shows the access type and scope in words, not only an id:

- `restricted · 2 instances · files, network`
- `full access`
- `view only`
- `application · <name> · invoke`
- `application · <name> · development`
- `instance · <name>`

The row links to the application or instance when scoped to one. The key name
remains the primary label.

## Interaction stability

- The creation page has a fixed left form and right summary; switching access
  type does not move the primary action or resize the page shell.
- The permission editor is a normal page region with its own scroll, not a
  fixed-height modal body.
- The one-time secret and connection guide occupy the same result region as
  the form; no other page content moves.
- Returning from the result to the list is explicit. Browser Back after
  creation must not reveal a stale secret or silently drop the warning.
- Focus returns to **New key** after leaving the flow.

## Security

- MCP is another transport. It does not add authority beyond the key's REST
  authority; every tool routes through the same service checks and audit.
- Full access keys already have workspace-wide REST authority. Denying them
  MCP only forced custom code; it did not reduce their power.
- View-only keys get only read-only MCP tools. No run, create, delete or
  notebook mutation tool is listed or accepted.
- Application invoke keys can invoke only the published release. Draft tools
  are not exposed.
- Application development keys cannot publish, roll back or delete.
- The secret appears only in the creation result. It is never logged, stored
  in the query string, or returned by the key list.
- Restricted key specs are normalized and validated by the same boundary as
  instance creation, including policy and secret-reference checks.
- The connection guide never prints the secret outside the explicit copy
  block.

## Implementation notes

- Extract the current `New API key` modal into a page under `/keys/new`.
- Reuse `SpecForm` in `keyMode` for restricted keys, including the advanced
  JSON alternate mode and the existing validation errors.
- Reuse the MCP snippet builders and add an application URL helper.
- Keep the Application page shortcut, but make it a deep link into the same
  flow rather than a second implementation.
- The key list's access cell should render the new labels.

Backend changes required by the unified MCP rule:

- `mcp.Handler` (`/mcp`): accept any workspace-scoped API key. Reject
  instance-bound and application-bound keys with their scoped URL. Remove the
  `Restricted()` requirement.
- `newServer` / `newServerMode`: build the tool list from the actor's
  authority. Full access gets all workspace tools. View-only gets only
  `notebook`, `read_section`, `list_files` and `read_file`. Restricted keeps
  the current tool list and service-enforced scope.
- Register `list_files` / `read_file` for full and view-only workspace keys,
  not only when `KeySpec` contains `fs`.
- `ApplicationHandler` (`/mcp/applications/{id}`): accept an application-bound
  key with `Run` (invoke) or `Configure` (development). Expose `invoke` and
  the read-only `application` outline to invoke keys; expose the existing
  draft tools plus `invoke` to development keys.
- Add the `invoke` application MCP tool: `input` is the JSON object sent to
  the published release; the result is the same output, stdout and error shape
  as the REST invoke path.
- Update EP-0008's authentication section to point here.

## Tests

- Route: `New key` opens `/keys/new`; Application deep link preselects the
  application and development mode.
- Access switching: each type shows only its scope fields; the page shell and
  primary action keep their box.
- Restricted: permission editor round-trips capabilities, network, files,
  extensions, policies, secret references and limits; invalid specs block
  submission with the item named.
- Workspace MCP:
  - restricted key can create and run only its own instances;
  - full access key can create, run and read through `/mcp`;
  - view-only key lists only read-only tools and cannot run code;
  - instance-bound and application-bound keys are rejected with their scoped
    URL.
- Application MCP:
  - invoke key sees `application` and `invoke`, but no draft tools;
  - invoke key can call the published release and cannot edit the draft;
  - development key sees the draft tools and `invoke`, but no publish,
    rollback or delete.
- Result guides: every access type shows the correct endpoint and snippets.
- Secret: shown once; refresh/back does not recover it.
- Key rows: labels match access and scope.

## Workspace keys and resource keys

Keys split by scope:

- **Workspace key.** Not bound to one resource. It carries an ACL and may
  create and access instances and applications in its workspace. `/keys/new`
  creates workspace keys only.
- **Resource key.** Bound to one instance or application. It carries no
  workspace ACL and only reaches that resource. Instance and application
  detail pages create resource keys.

### Workspace ACL

Workspace keys use presets plus advanced overrides:

| Preset | Instances | Applications |
|---|---|---|
| Restricted instance | view, run, create (from spec) | — |
| Full workspace | view, run, create, delete | view, invoke, create, edit |
| View only | view | view |
| App development | — | view, invoke, create, edit |

Advanced mode exposes the same actions as independent checkboxes. Instance
create still requires an instance spec and `max_instances`; application
create/edit never allows publish, rollback or delete. Secrets, policies, keys
and other workspace configuration remain session-only.

ACL is stored on `api_keys.acl`. Empty ACL keeps legacy key behavior. A
workspace key with an ACL has no `bound_id`.

### Workspace MCP application and extension tools

A workspace App development key uses `/mcp`. Its tool surface includes
`list_applications` and `create_application` in addition to the instance tools
its ACL grants. `create_application` returns the new application id, draft
version and its `/mcp/applications/{id}` path so the agent can continue on the
application endpoint.

Every MCP server with an extension catalog exposes `extensions`: the available
extension sources, versions, descriptions, dependencies, operations, operation
parameters and config fields. The tool is read-only and never resolves secret
values. This lets an agent discover what it can install before writing a spec.

## Decisions

1. **All keys can use MCP.** MCP is a transport, not a privilege tier. Scope
   chooses the endpoint; authority chooses the tools.
2. **Dedicated page.** Key creation is `/keys/new`, not a modal, because the
   workspace ACL and restricted permission editor are the main content.
3. **Workspace keys have ACLs.** Presets are shortcuts over a detailed ACL;
   resource keys are bound and carry no ACL.
4. **App development is workspace-level.** It does not select an application
   and can create applications directly.
5. **MCP exposes extension discovery.** An agent can find and configure
   extensions without out-of-band documentation.
