# Optional FIPS over the MPTCP bond — Architecture Decision (roadmap)

> **Status: Proposed / future roadmap (2026-12-25).** Out of scope for the
> current GL-MT3000 hub-and-spoke dogfood. This record plans the optional layer
> and its boundaries.

## Context

The generic MPTCP bond currently steers **TCP** LAN traffic into the transparent
built-in Shadowsocks-over-MPTCP proxy; UDP (including FIPS UDP transport and QUIC) is not
aggregated by it. FIPS already has its own multi-transport multipath/failover
behaviour and does not need this bond to operate. There is also an experimental
FIPS TCP-MPTCP transport fork documented in `docs/MPTCP-BONDING.md`; it is not
required for this repository's bond.

A deployment may later want FIPS running over a bonded tunnel so FIPS peers
benefit from multi-WAN aggregation at the edge. That is a separate layer, not a
prerequisite for hub-and-spoke operation.

## Decision

### D1 — The base bond stays independent of FIPS

A router using `mptcp_bonding` with a remote peer must work with no FIPS daemon
or FIPS mesh configured. FIPS is an optional consumer, never a dependency.

### D2 — UDP-over-bond is a separate design

FIPS should use its UDP transport if carried over a bonded path. Carrying TCP
(FIPS TCP transport) inside an MPTCP/TCP proxy risks nested congestion
(TCP-over-TCP); it is not the recommended design. A future UDP-over-bond path
needs an explicit encapsulation/forwarding design and MTU/PMTU handling (double
encapsulation reduces usable MTU; measure and document a safe `fips0` MTU, do
not assume 1500). It must not be bolted onto the current TCP-only TPROXY steering
as an undocumented default.

### D3 — Keep a direct fallback path

When FIPS is configured to use a bonded path, keep an independent fallback
transport bound directly to a raw WAN where available, so a bond peer/service
outage cannot cut the FIPS mesh. FIPS native multipath failover remains usable
without the bond.

### D4 — Opt-in, schema-driven, measured

Any future UDP-over-bond integration must be opt-in through schema fields
(default off), disabled cleanly (no lingering tunnels/steering), documented with
measurements and rollback, and must not change the default hub-and-spoke bond
behaviour.

## Open questions for the future implementation

- Which encapsulation carries FIPS UDP over the bonded tunnel (TUN/UDP tunnel,
  or proxy-supported UDP path), and how is it metered/charged?
- PMTU discovery and safe default MTU for double encapsulation.
- Kernel UDP buffer tuning and CPU cost on small routers.
- Failure behaviour when the bond peer disappears while a FIPS session is live.

## Related

- [`mptcp-omr-boundary-decision.md`](mptcp-omr-boundary-decision.md)
- [`mptcp-fips-metrics-shortcut-roadmap-decision.md`](mptcp-fips-metrics-shortcut-roadmap-decision.md)
- [`../MPTCP-BONDING.md`](../MPTCP-BONDING.md)
- [`../MPTCP-ROADMAP.md`](../MPTCP-ROADMAP.md)
