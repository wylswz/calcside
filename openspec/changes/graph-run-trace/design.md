# Design

`initNotebook` records every section it initializes, in plan order, with
`ok` or `error`. `ProgramResult.Sections` carries that trace through the
runtime contract and application `RunView`.

The application graph renders a `Run draft` action. After the run it maps
the trace onto section nodes, outlines executed nodes, marks the failing
node, and highlights edges whose endpoints both executed. No new endpoint
is required.
