# Social listening

A module of the control plane ([control plane](../../../../docs/internals/controlplane.md)): `listeningmodule` makes its
parts from what the Host gives and holds its tool, skill and yt-dlp; `listeningapi` serves its operations; this package
is the service; `evals` are its cases of the Bot eval. Its web client is `web/src/features/listening`.

- **X, TikTok, Threads, LinkedIn and Instagram are read through the control plane's one treg client**
  (`tregsource.go`, `treggate.go`, issue #3058), first in each source's order, and only while the vault holds
  the key: `HYPOMNEMA_TREG_TOKEN` alone does not turn the backend on. Its ids are constants ending in `:free`, and the
  one function that calls refuses any other. Calls go one at a time over all sources and searches, 7 seconds apart, at
  most 10 a search, 50 an hour and 200 a UTC day. The counts are in memory: a restart starts them at zero, and agents'
  own `treg_call`s are not in them, so treg's 429 still decides. A failure of treg stays the source's state, with when
  it lifts, when the backends asked after it find nothing.
- **A signed-in listening source is on by its consent or by the owner's own switch** (`listening_sources.switched_on`).
  Switched on without consent, which needs a keyed backend's key, its account's backends are never asked; a key, an
  order, a reading or a deploy switches nothing on.
