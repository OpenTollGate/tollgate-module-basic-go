# Cost/profitability-aware MPTCP uplink shaping — Architecture Decision (roadmap)

> **Status: Proposed / future roadmap (2026-12-25).** Not implemented in the
> current bond datapath. A generic future feature; no operator-specific policy
> belongs in this repository.

## Context

TollGate already has generic `multi_wan` policy objectives, per-uplink cost
fields (sats/GiB, sats/MiB, sats/min, flat_month), paid upstream peers,
`mptcp_bonding` peer pricing/rehoming and `ShouldSteer`. It does **not** yet
dynamically cap how much traffic spills onto an expensive link based on live
customer revenue vs. uplink cost, nor apply `tc`/`cake` rate limits or MPTCP
`backup` subflow flags from a profitability decision.

For a paid/aggregated router this matters: blindly bonding an expensive metered
or cellular uplink can lose money, especially on time-billed links where low
utilization raises effective cost per MiB.

## Decision

### D1 — Generic profitability input, optional and opt-in

A future feature computes per-uplink net margin from generic, provider-supplied
inputs: downstream revenue rate (from the merchant/session accounting) and
upstream cost rate (from `multi_wan`/peer pricing plus operator-declared cost).
Default is off; without profitability inputs existing bonding/weights are
unchanged. No fleet-specific provider names, prices or policies live here.

### D2 — Enforcement uses standard kernel mechanisms

The shaper would enforce a derived policy via generic Linux mechanisms:
- MPTCP `backup` subflow flag / priority for overflow links;
- `mwan3` weights for flow-based policies where applicable;
- optional `tc` (cake/HTB) rate caps on egress/ingress, including a background
  control-plane trickle for links that must stay alive;
- strict block of customer/mesh transit on loss-making links unless the operator
  explicitly sets a subsidy/loss-leader budget.

### D3 — Time-billed links need a throughput threshold

For time-billed uplinks, only bind/buy when aggregate demand exceeds the minimum
profitable throughput threshold; do not treat a low-utilization time session as
cheap per byte. All cost arithmetic includes a configurable overhead allowance
(encryption/proxy/MPTCP/retransmission headroom).

### D4 — Hysteresis, observability and safe rollback

Policy changes must be rate-limited (cooldown/hysteresis) so a flapping shaper
does not oscillate; every decision must be observable (status/log metrics) and
disable cleanly by removing `tc`/marking state to the default bond behaviour.

### D5 — Never bill on per-path counters

Accounting stays on TollGate's application/tunnel-boundary counters; never sum
per-subflow byte counters to bill a customer (retransmissions double-count).

## Consequences

- `multi_wan` remains the policy/derivation seam; a new small actuator package
  would apply derived policy and be unit-tested with rendered command fixtures.
- Requires real hardware/network measurement before default-on and separate
  schema/contract/ADR acceptance.
- Explicitly not a promise of bandwidth multiplication: bond aggregation remains
  at best modest (~1.2–1.3×) when paths are independent; shaping is about cost
  control and resilience.

## Related

- [`multi-wan-objectives-decision.md`](multi-wan-objectives-decision.md)
- [`multi-wan-bonding-decision.md`](multi-wan-bonding-decision.md)
- [`mptcp-omr-boundary-decision.md`](mptcp-omr-boundary-decision.md)
- [`../MPTCP-ROADMAP.md`](../MPTCP-ROADMAP.md)
