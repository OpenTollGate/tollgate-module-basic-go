- **Operators can now declare a service to publish, and `tollgate ingress plan`
  emits it as one JSON object a sibling renderer can consume.** A new
  default-disabled `ingress` section in `config.json` records the choice
  (`hostname`, `provider` — the five ddns-scripts providers conwrt maps plus
  `custom` — `wan_interface`, `ip_version`, `protocol`, `external_port`,
  `internal_address`, `internal_port`, `tls`); `enabled` is a confirmation field
  and an upgrade or reinstall cannot turn it on. `tollgate ingress plan --json`
  is read-only — no uci write, no nft rule, no listener, no ACME — and refuses a
  disabled declaration, an unresolvable target, a reserved port (`:2121`,
  `:8090`/`:8443`, `:8080`/`:443`), a live admin listener conflict or
  `admin_access=loopback-only`, naming the refusal. The emitted intent carries
  an apply-time re-check notice because the rails are checked against the
  resolved target and the bound socket at emit time. `tollgate ingress status`
  now renders the intent beside the reachability verdict without ever upgrading
  a declaration into a reachable claim. This module diagnoses, declares and
  shows; conwrt stays the writer of `ddns-scripts` uci and the forward, and
  OpenTollGate/tollgate-ingress owns the provider/DNS/certificate path and the
  external probe. See
  [docs/architecture/public-ingress-decision.md](docs/architecture/public-ingress-decision.md).
