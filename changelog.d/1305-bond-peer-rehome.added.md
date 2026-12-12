- **The MPTCP bond can list peers and rehome on health, price, or a failed
  session.** `mptcp_bonding.peers[]` supersedes the single `server` (a legacy
  config is synthesised into one peer), and a new client controller probes the
  active peer, switches on repeated failure or a failed credential, and restores
  the previous peer when the new one does not come up. Selection is pure and
  injected: operator priority, sats/GiB, health, hysteresis, cooldown, and an
  hourly cap. The transport stays external through an applier seam; the
  credential is passed on stdin, never in the environment or the state file.
  ([#1305](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1305)).
