# calcside

A lightweight code-execution sandbox for AI agents, built on Starlark.

Inspired by [citron](https://github.com/mishudark/citron) and [marimo](https://marimo.io/)

Powered by [starlark-go](https://github.com/google/starlark-go)


## Get started

**Use a new database for this release.** It does not support in-place upgrades
from v0.0.7 or earlier. The application migration removes the legacy script
column without converting it to notebook sections. Keep the old deployment or
a backup if you need to recover existing applications; do not point the new
deployment at the old database.

```bash
./docker/init-env.sh && cd docker && docker compose up --build
```

Then open http://localhost:8080.

## Specs and acceptance tests

Behavior is specified with [OpenSpec](https://github.com/Fission-AI/OpenSpec) in
`openspec/specs/` — one capability per directory, requirements with Gherkin
scenarios. Planned work is in `openspec/changes/`, and finished proposals
(including the original EP designs) are in `openspec/changes/archive/`.

```bash
openspec list                       # active changes
openspec validate --all --strict    # specs and changes
pnpm -C web test:e2e                # Cucumber acceptance tests
```

Cucumber features are generated from `@acceptance` OpenSpec scenarios; step
definitions live in `web/e2e/cucumber/`. The suite builds the API and worker,
applies migrations, and runs against a disposable dev stack.
