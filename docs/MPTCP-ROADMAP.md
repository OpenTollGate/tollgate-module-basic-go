# MPTCP bonding roadmap (optional future layers)

This page folds the optional future extensions into one place. The **baseline**
is the generic, schema-configured hub-and-spoke bond in `src/mptcp_bonding`:
edge router → remote MPTCP/Shadowsocks peer (for example `tg-mptcp-server` or
another compatible de-aggregation server). The baseline must keep working with
no FIPS mesh, no peer-to-peer daemon, no cost shaper and no site-specific config.

Status: **roadmap only** — none of the items below is implemented by the
current hub-and-spoke release unless separately landed with tests/docs.

| Future item | ADR | Optional? | Depends on baseline? |
|---|---|---|---|
| Repository boundary / no OMR firmware adoption | [mptcp-omr-boundary-decision.md](architecture/mptcp-omr-boundary-decision.md) | boundary rule | no |
| Peer-to-peer / multi-hop MPTCP mesh mode | [mptcp-peer-mode-roadmap-decision.md](architecture/mptcp-peer-mode-roadmap-decision.md) | yes, opt-in | yes; reuses peer/rehome/discovery seams |
| FIPS over the bond (UDP-over-bond design) | [mptcp-fips-transport-roadmap-decision.md](architecture/mptcp-fips-transport-roadmap-decision.md) | yes, opt-in | no FIPS requirement for baseline |
| FIPS-metric-driven dynamic peer shortcut | [mptcp-fips-metrics-shortcut-roadmap-decision.md](architecture/mptcp-fips-metrics-shortcut-roadmap-decision.md) | yes, opt-in | no FIPS requirement for baseline |
| Cost/profitability-aware `tc` / `backup` shaping | [mptcp-cost-aware-shaping-roadmap-decision.md](architecture/mptcp-cost-aware-shaping-roadmap-decision.md) | yes, opt-in | no; generic revenue/cost inputs only |

## Non-goals for the baseline

- No OpenMPTCProuter firmware or source is vendored; an OMR-compatible server is
  an external peer service.
- No UDP aggregation in the TCP TPROXY/MPTCP datapath yet (FIPS/QUIC UDP is not
  aggregated by the current proxy).
- No site-specific SSIDs, credentials, IPs, OpenBao paths or fleet policy in
  this repository.
- No promise of bandwidth multiplication: independent paths yield resilience and
  at best modest gains (~1.2–1.3×); shared upstreams share the bottleneck.

See [`MPTCP-BONDING.md`](MPTCP-BONDING.md) for the current design, and the
ADRs above for each future layer's boundary and open questions.
