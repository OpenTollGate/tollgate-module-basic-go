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

### D5 — FIPS owns identity connectivity; the transport manager owns the physical underlay

FIPS handles identity-based overlay connectivity (peers, encryption, overlay
routing/forwarding/failover). A transport manager underneath it owns physical
path/uplink selection, price/cost/cap/energy policy, shaping/scheduling, MPTCP
subflows, and any explicit UDP-over-bond carrier. FIPS sees a stable UDP
transport; the operator's business policy shapes what lies underneath. MPTCP is
never a general mesh-routing workaround: FIPS mesh routing chooses alternate
paths for all traffic; MPTCP is endpoint TCP aggregation/failover or the
explicit UDP carrier when evidence justifies it.

### D6 — Metrics/prototype seam (exact first)

`src/fipsmetrics` is the read-only prototype: per-link RTT/jitter/loss/ECN/
goodput/capacity/MTU/cost metrics, host/chip/kernel resource probes, exact
demand-over-path bottleneck localization, and a spanning tree for telemetry
aggregation/localization only (never the sole forwarding tree). Bloom/counting
summaries are optional at larger scale and must prove memory/bandwidth/false-
positive/detection-latency tradeoffs first.

### D7 — UDP-over-bond selection gates (all required)

Enable the carrier only when: (1) at least two genuinely disjoint paths have
spare capacity; (2) FIPS flow/peer demand justifies encapsulation/CPU/MTU
overhead; (3) safe MTU/PMTU and a direct fallback exist; (4) operator cost/cap/
energy policy allows it; (5) no shared bottleneck exists and resource/thermal/
battery gates pass. Otherwise prefer FIPS-native reroute/multipath or failover.
The shared-bottleneck control case is expected to show no gain and is always
recorded.

### D8 — Low-rate discovery/dissemination vs live metrics; privacy by role

Live metrics stay local (lightweight collector → Prometheus/VictoriaMetrics on
Hermes/labgrid; eBPF/flow exporters only on capable nodes). Nostr signed events
are for low-rate capability/collector discovery or coarse bottleneck reports;
Blossom for immutable signed aggregate reports/evidence; nsite for static
dashboards; napplets for read-only operator UI/owner ContextVM actions. Signed
observations need allowlists/trust, epochs/TTL, replay protection, and aggregate
or coarse bins; they are never a live telemetry or automatic-routing input.
Infrastructure providers optimise efficiency and may publish coarse signed
aggregates without tenant/user data; infrastructure users optimise privacy and
keep per-user flows, exact locations, MAC/IP, payload, and detailed topology
graphs local/owner-scoped. No client/user leakage in public metrics.

### D9 — Staged enablement

1. Collector + resource/chip/kernel probe + topology/bottleneck detector.
2. Cost/cap/energy-aware policy, bounded shortcut/pinning, auto-disable.
3. Explicit UDP-over-bond carrier experiment (TUN/tunnel over MPTCP proxy; FIPS
   above; MTU/PMTU, direct fallback, trust/paid policy, metrics).
4. Labgrid matrix (GL-MT3000/aarch64/mt76 vs x86/VM; Wi-Fi vs Ethernet disjoint
   airtime; gain, overhead, thermal/CPU, shared-bottleneck result).
5. Only then schema/admin exposure; baseline stays failover/MPTCP/FIPS
   independently and works without FIPS.

## Consequences

- `src/multi_wan` and `src/mptcp_bonding` remain usable standalone.
- Future FIPS integration needs an ADR amendment/measurement evidence before it
  can be enabled by default or marketed as a feature.

## Related

- [`mptcp-peer-mode-roadmap-decision.md`](mptcp-peer-mode-roadmap-decision.md)
- [`mptcp-fips-transport-roadmap-decision.md`](mptcp-fips-transport-roadmap-decision.md)
- [`../MPTCP-ROADMAP.md`](../MPTCP-ROADMAP.md)
