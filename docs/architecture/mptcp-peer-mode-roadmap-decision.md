# Optional MPTCP peer/mesh mode — Architecture Decision (roadmap)

> **Status: Proposed / future roadmap (2026-12-25).** Not implemented in the
> current hub-and-spoke release. Recorded so future peer-to-peer work reuses this
> repository's generic seams and stays optional.

## Context

TollGate's current MPTCP bond is hop-by-hop hub-and-spoke: an edge router bonds
its uplinks to a de-aggregation peer (`tg-mptcp-server` or another compatible
server). A different topology is a peer-to-peer MPTCP mesh where several TollGate
nodes each act as both MPTCP client and listener, bonding multiple local links
between peers and forwarding across multiple hops.

MPTCP is a transport-layer (L4) point-to-point mechanism. It does not provide
L2/L3 mesh routing, discovery or multi-hop forwarding by itself; a mesh mode
would need those above it (or a separate mesh routing daemon). Some deployment
goals are better served by FIPS native multipath failover or a standard L3 mesh
(Babel/OSPF/WireGuard+ECMP); MPTCP peer mode is for cases where simultaneous
multi-link aggregation between two nodes is the actual requirement.

## Decision

### D1 — Peer mode is a future, optional mode

The baseline hub-and-spoke bond remains the default. Peer/mesh mode must be
opt-in through the same schema-backed `mptcp_bonding` configuration and must
never be required for a router to use a plain remote peer.

### D2 — Reuse the existing generic seams

`mptcp_bonding` already has the pieces a peer design can build on: peer lists,
health-based rehoming, discovery of kind-10021 `capability=bonding`
advertisements, per-session Cashu payment, optional per-uplink WireGuard tunnels,
and provider-agnostic peer endpoints. Future work should extend those rather
than introducing a separate mesh daemon or OMR-specific protocol.

### D3 — Separate routing/discovery from transport

Peer discovery (adverts/relays or explicit peer config), multi-hop forwarding
and peer health are distinct concerns from MPTCP subflow formation. New schema
fields must be optional, disabled by default and covered by unit/contract tests;
credentials and identities stay outside the repository.

### D4 — Optional layers remain independent

Peer mode must not require FIPS or a specific control-socket integration, and the
cost-aware shaping layer (`mptcp-cost-aware-shaping-roadmap-decision.md`) must
remain optional.

## Consequences

- A peer-mode implementation would be a new generic feature (schema + docs +
  tests), not a fork of the hub-and-spoke server path.
- Deployments that only need internet aggregation keep the simpler hub-and-spoke
  topology and unchanged failure modes.
- Multi-hop forwarding performance (TCP-over-TCP/head-of-line blocking) is an
  explicit design risk to measure before promising aggregation numbers.

## Related

- [`mptcp-omr-boundary-decision.md`](mptcp-omr-boundary-decision.md)
- [`../MPTCP-BONDING.md`](../MPTCP-BONDING.md)
- [`../MPTCP-BOND-REHOMING.md`](../MPTCP-BOND-REHOMING.md)
- [`../MPTCP-ROADMAP.md`](../MPTCP-ROADMAP.md)
