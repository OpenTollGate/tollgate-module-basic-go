# Stratum V1 proof-of-work tariff decision

**Status:** accepted (2026-12-25). **Scope:** `stratum_v1` mining backend.

## Decision

Implement a pure-Go, CGO-free Stratum V1 proxy that runs only when
`mining.enabled=true` and `mining.backend="stratum_v1"`.

- Listen on `:mining.listen_port` (default 3333) and open one upstream TCP
  connection to `mining.upstream_pool` per downstream client, forwarding every
  line unchanged in both directions.
- Track the session's subscribe response (`extranonce1`,
  `extranonce2_size`), `mining.set_difficulty`, and `mining.notify` jobs.
  `clean_jobs=true` invalidates prior jobs.
- On `mining.submit`, reject credit for duplicate tuples (replay), unknown jobs
  and shares below `stratum_v1.min_share_difficulty`. When
  `stratum_v1.validate_shares` is true (default), reconstruct the 80-byte block
  header from the tracked job/extranonce/submit fields and verify the
  double-SHA256 hash against the target for the current share difficulty
  (vardiff-aware). A share is credited only after BOTH local validation and an
  upstream `result: true` response; a pool-accepted but locally invalid share
  earns nothing.
- Convert accepted difficulty-weighted shares into local session credit:
  `credit_bytes_per_difficulty` and/or `credit_millis_per_difficulty`.
  Per-MAC cumulative caps (`max_session_credit_bytes`,
  `max_session_credit_millis`, 0 = no local cap) bound exposure. The merchant's
  configured metric selects which amount is applied; credit goes through the
  normal `grantSessionAccess` / NDS gate path.
- Client MAC comes from the sidecar-supplied MAC or the kernel neighbor table
  (`ip neigh show <client-ip>`); a share with no resolvable MAC is counted but
  not credited.
- `allow_preauth_stratum` adds/removes one exact NDS pre-auth allow-list entry
  for the proxy port via the existing operator-settings applier. It is
  idempotent, leaves all other entries untouched, and reloads nodogsplash only
  when the list changed.

## Why not transparent MITM

Most modern pools use TLS (`stratum+ssl`), which a transparent intercept cannot
inspect. An explicit proxy listener is also the only place where job state and
share accounting are trustworthy: the downstream miner speaks plain SV1 to the
router, and the router is the upstream pool's client.

## Rejected alternatives

- Crediting on submit without pool acceptance: a client could claim arbitrary
  work.
- Counting only pool acceptance: a pool accepting an old/duplicate/invalid share
  would still mint credit; local validation and replay tracking are kept.
- A separate pre-auth chain or blanket destination port open: the existing NDS
  renderer executes allow-list accepts inside the enforcement chain, so one
  exact `users_to_router` entry is both sufficient and narrow.
