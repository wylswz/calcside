# Design

## Source of truth

`openspec/specs/**/spec.md` is the only place scenarios are written. Acceptance
scenarios carry an `@acceptance` tag line immediately before `#### Scenario:`.

## Generation

`web/e2e/cucumber/generate.mjs` reads every spec, extracts tagged scenarios,
converts `- **GIVEN**`, `- **WHEN**`, `- **THEN**`, `- **AND**` and
`- **BUT**` bullets to Gherkin keywords, and writes one feature file per
capability under `web/.cucumber/features/`. The directory is generated and
gitignored.

`pnpm -C web test:e2e` runs the generator before `cucumber-js`.

## Migration

The 14 scenarios currently in `web/features/` move into the owning specs with
the same steps and `@acceptance` tags. Notebook docstring steps become inline
code strings so the spec scenarios stay plain Gherkin bullets.
