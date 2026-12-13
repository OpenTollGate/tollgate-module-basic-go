- **The router remembers how each upstream behaved.** A local, durable history
  of upstream sessions and purchases now records whether an upstream was
  reached, its connect time, drops, usage, spend and whether a paid package was
  served. `tollgate upstream reputation` shows the resulting state — `worked`,
  `avoid` or `nothing` — and the peering view carries the same state. The
  verdict follows the fips-exit phase-1 rules (newest three sessions not
  reached on at least two days, or packages not served weighing more in sats
  than those served); published reports never make an upstream avoid. The
  history is written at session end and hourly, never on every usage poll, and
  stores no customer identifier.
