- **`tollgate ingress status` reports whether this router can be reached
  directly, and refuses to claim it can when nothing has proved it.** A new
  read-only package (`src/ingresscheck/`) classifies the line from the WAN
  addresses, an external address-echo result and an operator-supplied inbound
  probe into an explicit state — `direct_v4`, `direct_v6`, `cgnat`,
  `no_global_address`, `inbound_unverified`, `inbound_blocked` or `unknown` —
  never a boolean, so "we could not tell" and "no" stay distinguishable. A
  reachable verdict requires a **completed external probe**: an address alone,
  a successful bind, or a configured forward never produce one, and an
  RFC 6598 (`100.64.0.0/10`) or contradicted private WAN address is reported as
  `cgnat` and stops. The package's imports are fenced so it structurally cannot
  write, run a process or open a listener. `--json` prints one object on stdout
  **and** exits non-zero on a non-reachable verdict, mirroring `ssl covers`, so
  a shell can branch on it. See
  [docs/ingress-reachability.md](docs/ingress-reachability.md) — nothing has
  been probed on real hardware yet, and the doc says so
  ([#1396](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1396)).
