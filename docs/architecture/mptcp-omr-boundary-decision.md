# MPTCP bond repository boundary: TollGate owns the mechanism, not OMR — Architecture Decision

> **Status: Proposed (2026-12-25).** Roadmap/boundary record for the generic
> `tollgate-module-basic-go` repository. Nothing here makes an optional future
> feature part of the current hub-and-spoke release.

## Context

The fleet previously carried an OpenMPTCProuter (OMR) firmware/server stack
alongside a separate per-host MPTCP role. TollGate is a generic tool for many
operators, so the reusable bonding mechanism must live in this repository while
site-specific uplinks, credentials and deployment choices stay in the operator's
own configuration/automation (the schema-backed config + admin UI/CLI is the
contract).

Two different things are often conflated:

1. **The mechanism** — kernel MPTCP endpoints/limits, per-uplink policy routing,
   TPROXY steering, a generic proxy transport, tunnels, peer health/rehoming,
   schema/UI/CLI and documentation.
2. **A deployment and its peer service** — which SSIDs/links this router uses,
   the credentials, the remote de-aggregation server operator and how it is
   paid/deployed.

## Decision

### D1 — `tollgate-module-basic-go` owns the generic mechanism

All reusable behaviour lives here: `src/mptcp_bonding` (config, validation,
endpoints, policy routing, steering, proxy transport, tunnels, peer selection/
rehoming), schema-backed settings (`mptcp_bonding.*`), the admin/CLI surfaces
and generic docs/tests. No site names, SSIDs, PSKs, server IPs, OpenBao paths or
fleet heuristics belong in this repository.

### D2 — No OMR firmware or OMR source is vendored or adopted

TollGate does not ship or depend on OpenMPTCProuter firmware or patches. The
router-side MPTCP data path is built from upstream OpenWrt packages (`ip-full`,
`kmod-nft-tproxy`) and this repository's Go/script renderers (including the
built-in Shadowsocks-over-MPTCP proxy). The
optional external-applier seam (`mptcp_bonding.apply_command`) lets an operator
use another MPTCP proxy binary without forking TollGate.

### D3 — An OMR-compatible server is an external peer service

A server such as the separate `tg-mptcp-server` deployment is a **peer endpoint**
(Shadowsocks/MPTCP de-aggregation server), not part of `tollgate-module-basic-go`.
Its address, cipher and credential are supplied to this router through the
schema config at deploy time; the credential is never in git or rendered into a
shell script. The server remains replaceable by any compatible peer.

### D4 — Hub-and-spoke is the baseline and must not require optional layers

The default deployment is edge router → remote bond peer. Every future layer
(peer/mesh mode, FIPS transport, FIPS-metric shortcuts, cost-aware shaping) is
**optional and additive**: a router with `mptcp_bonding` enabled and a plain
peer must work with no FIPS mesh, no TC shaper and no peer-to-peer daemon.

## Consequences

- Site/IaC repos pin a TollGate artifact and drive only the schema/CLI contract;
  they own credentials and rollout.
- OMR-compatible server tooling can change independently of the router package.
- Reviewers can reject site-specific logic in this repository by citing D1; new
  generic mechanisms need schema, tests and docs here.

## Related

- [`mptcp-peer-mode-roadmap-decision.md`](mptcp-peer-mode-roadmap-decision.md)
- [`mptcp-fips-transport-roadmap-decision.md`](mptcp-fips-transport-roadmap-decision.md)
- [`mptcp-fips-metrics-shortcut-roadmap-decision.md`](mptcp-fips-metrics-shortcut-roadmap-decision.md)
- [`mptcp-cost-aware-shaping-roadmap-decision.md`](mptcp-cost-aware-shaping-roadmap-decision.md)
- [`../MPTCP-ROADMAP.md`](../MPTCP-ROADMAP.md)
