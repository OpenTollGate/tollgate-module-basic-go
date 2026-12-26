# Optional FIPS-metrics / dynamic peer shortcut — Architecture Decision (roadmap)

> **Status: Proposed / future roadmap (2026-12-25).** Not implemented and not
> required for hub-and-spoke operation.

## Context

A future mesh/high-compute deployment could use FIPS link metrics (RTT, jitter,
loss, ECN, goodput) to detect congestion between parts of a mesh and trigger a
temporary bonded shortcut between two high-compute nodes. TollGate already has a
generic `multi_wan` sampler/objectives policy and peer health/rehoming code,
which are the natural seams for a cost/health driven decision. FIPS does not
exist on a plain hub-and-spoke router.

## Decision

### D1 — Optional and completely independent of FIPS

Hub-and-spoke bonding must continue to work with no FIPS daemon or control
socket. FIPS metric providers are an optional input; when absent, existing
`multi_wan`/peer-health decisions use their normal inputs and the router behaves
exactly as today.

### D2 — Metrics feed policy through a provider interface

Introduce a generic metrics-provider seam (not a hard-coded FIPS dependency in
the core bond loop). A future FIPS provider can read the control socket and
expose per-link/per-peer measurements; unit tests use fixtures, not a live FIPS
process. Cost/health/policy decisions stay in the generic policy layer.

### D3 — Shortcuts are opt-in and self-healing

Any dynamic peer shortcut must be schema/config opt-in, bounded (rate limits,
cooldowns, maximum concurrent shortcuts), torn down when metrics recover, and
must keep a baseline direct transport so a shortcut failure cannot sever the
node. Peer discovery/payment/credentials follow the existing generic peer model
and never embed site-specific addresses in this repository.

### D4 — No FIPS-specific code required for the baseline

No FIPS transport, mesh or control-socket code enters the default bond path.
If a future implementation ships here, it must be compiled/configured only when
the operator opts in and documented as an optional integration.

## Consequences

- `src/multi_wan` and `src/mptcp_bonding` remain usable standalone.
- Future FIPS integration needs an ADR amendment/measurement evidence before it
  can be enabled by default or marketed as a feature.

## Related

- [`mptcp-peer-mode-roadmap-decision.md`](mptcp-peer-mode-roadmap-decision.md)
- [`mptcp-fips-transport-roadmap-decision.md`](mptcp-fips-transport-roadmap-decision.md)
- [`../MPTCP-ROADMAP.md`](../MPTCP-ROADMAP.md)
