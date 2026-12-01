# Design

## Tokens

One colour-token format only. `--fill-muted` and every token are complete colour values; consumers use `var(--token)`, never `rgb(var(--token))` around an already complete value. Orphan tokens are removed. A static check rejects double `rgb()` and known dead variables.

## Semantic status

One five-tone model:

- `ok`: live, ready, succeeded, fresh — green
- `active`: running, waiting, preparing — blue
- `warn`: stale, expiring, degraded — orange
- `danger`: failed, denied, error — red
- `mute`: not run, ended, disabled — grey

`StatusIndicator` is the only status badge/dot. Pages pass a status, not a colour.

## Primitives

Radix UI is the only interaction layer: Select, Checkbox, Disclosure, RadioGroup, Dialog/Modal, Tabs, Menu, Tooltip and Popover. Native `<select>`, `<details>`, `<dialog>`, `type=checkbox` and `type=radio` are forbidden. Static guards reject regressions.

## Icons

`lucide-react` only, 16px or 20px, `strokeWidth={1.5}`, optically centred in controls. No hand-written inline SVG icons.

## Navigation and actions

Desktop navigation is a 200px labelled sidebar that collapses to a 48px icon rail with Radix Tooltip, persisted per browser. The page header owns the primary action; destructive actions live in a More menu or a row overflow menu, never as a bare red row button.

## Code surfaces

`JsonEditor` is the only JSON editor (CodeMirror JSON, live parse error, Format). `CodeDiffView` is the only code diff. `FindingList` is the only readiness/diagnostic list. `GrantDiffCard` is the only grant-diff card. Raw JSON snapshots may appear only as a secondary Disclosure.

## Geometry

Icons align to the text optical centre within 1.5px. A rounded rectangle MUST NOT sit between two parallel divider lines. Nested rounded corners are concentric and circular: inner radius = outer radius − uniform gap. Paint-only states never change geometry.

## Theme

Light, Dark and System are explicit user choices, applied before first paint and persisted.
