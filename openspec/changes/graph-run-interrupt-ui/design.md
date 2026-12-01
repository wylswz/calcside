# Design

Graph run targets the selected section's runnable entry, exactly like the code view's gutter run. It uses the same draft run state as the Test panel. One state machine:

`idle → running → waiting → running → succeeded | failed`

The graph has one stable Run section action when the selected node has a runnable entry; a node without an entry has no run action. There is no whole-graph run action. While running, the action is disabled and the current step is visible. A waiting run shows a fixed waiting card with handler, interrupt id and resume action; the waiting section is highlighted. Resume accepts a JSON object event and continues the same run, not a new one.

The trace is per run and per step: ordered section names, status ok/error, and the step that executed them. Trace nodes and edges accumulate across resume steps; a failed section is marked danger. A blocked graph disables Run with the blocker shown. A stale run is labelled against the current draft.

Layout: the Run control, progress and waiting card occupy reserved slots; selecting a node or changing run state never moves the toolbar or aside. The graph and Test panel never show different states for the same run.
