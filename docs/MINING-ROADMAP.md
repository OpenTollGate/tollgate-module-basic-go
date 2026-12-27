# Mining / ehash Roadmap

This is a **separate, opt-in track** from the MPTCP bond and stealth work. It is
orthogonal to transport: mining is a settlement / onboarding / rate-limiting
layer that converts proof-of-work into local session credit or ehash tokens.
With `mining.enabled=false` (the default) the router behaves exactly like a
plain TollGate, and the base hub-and-spoke MPTCP path does not depend on any of
this.

## Decision records

| Decision | Record |
|---|---|
| Boundary and settlement model | [`docs/architecture/mining-ehash-boundary-and-settlement-decision.md`](architecture/mining-ehash-boundary-and-settlement-decision.md) |
| Stratum V1 proof-of-work tariff (pure Go, local accounting) | [`docs/architecture/mining-stratum-v1-pow-tariff-decision.md`](architecture/mining-stratum-v1-pow-tariff-decision.md) |
| Stratum V2 ehash / CDK sidecar boundary | [`docs/architecture/mining-stratum-v2-ehash-cdk-decision.md`](architecture/mining-stratum-v2-ehash-cdk-decision.md) |

## Two mechanisms, one config switch

- `mining.backend = "stratum_v1"` — pure-Go Stratum V1 proxy. It listens on
  `mining.listen_port`, forwards to `mining.upstream_pool`, tracks
  `mining.notify` jobs and `mining.set_difficulty`, validates submitted headers
  against the job (`stratum_v1.validate_shares`, default true), and credits
  **local session bytes/milliseconds** for pool-accepted shares at
  `credit_bytes_per_difficulty` / `credit_millis_per_difficulty`. No mint, no
  bearer token, no custom unit; works with the default wallet backend.
- `mining.backend = "stratum_v2"` — bridge to an external Stratum V2 / ehash
  translator plus `cdk-walletd` over AF_UNIX (`stratum_v2.sidecar_socket`).
  The sidecar owns the Noise-encrypted SV2 session and ehash minting; the Go
  process only exchanges newline-delimited JSON config/share events. No Rust,
  Noise or CDK is linked into the Go binary.

Mining accepts the same schema path as every other operator setting:
`tollgate config schema|get|set|save|apply`, the admin board, and the Hermes
Ansible role. `mining.pool_password` is marked `secret` and is redacted on the
`config get` payload and preserved across a blanked `config save`.

## Guardrails

- `mining.enabled` defaults to `false`; a disabled or invalid config never
  blocks boot and never opens a listener.
- `stratum_v1.allow_preauth_stratum` adds **only** `allow tcp port <listen_port>`
  to NDS's `users_to_router` allow list; all other pre-auth traffic stays gated.
  It is converged by the operator-settings applier at daemon start and on
  `tollgate config apply`, and removed when the flag or mining is disabled.
- Per-MAC caps (`max_session_credit_bytes`, `max_session_credit_millis`),
  minimum share difficulty, duplicate-submit replay rejection and header-hash
  validation stop fake/low-difficulty shares from minting unbounded credit.
- Router CPU mining is economically negligible versus electricity and is not
  enabled by this work. Real hashrate normally comes from attached ASICs /
  Bitaxes or LAN miners submitting to the router proxy.
- The Mint stays external. Mint operator keys, pool credentials and site
  values live in the trust root / OpenBao, never in config dumps, logs or this
  repo.
- ehash is a claim on an external mint, not a stable real-world asset; operators
  choose accepted mints, keyset ids/units, price exposure and cap amounts.

## Status

Implemented in the opt-in `mining` package and schema in this repository:

- `src/mining`: `Backend` interface, config normalization/validation,
  `StratumV1Backend`, `StratumV2Backend`, credit `Ledger`, MAC resolver,
  sidecar protocol v1.
- `src/config_manager`: schema/defaults/migration-safe `mining` section.
- `src/merchant`: `GrantMiningCredit` reuses the normal session/top-up/NDS gate
  path.
- `src/cli`: NDS pre-auth applier, secret redaction/preserve-on-save.
- `src/main.go`: opt-in startup and graceful shutdown.

Future work (separate PRs, not required for the baseline): PRTA hardware
acceptance for the mining listener, a shipped sidecar service recipe for
SV2/ehash on capable routers, and Rust-native SV2/CDK minting in
`OpenTollGate/tollgate-module-basic-rust` sharing this schema contract.
