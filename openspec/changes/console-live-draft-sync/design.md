# Design

The application query already polls. An effect compares `app.version` with
the editor's base version. If the local fingerprint equals the base
fingerprint, the editor adopts the new draft, persists it and resets the
spec editor. If local changes exist, it opens the existing Saved elsewhere
confirm instead of overwriting them.
