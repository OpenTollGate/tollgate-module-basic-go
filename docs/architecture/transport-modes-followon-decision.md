# Transport modes, admin capability registry, and follow-on privacy boundaries

> **Status: implemented/optional (2026-12-25).** Baseline `failover` is
> unchanged. MPTCP, FIPS, and the experimental `mptcp_fips` composition are
> explicit opt-ins with capability checks and a safe fallback.

## Decision

### D1 — Default remains failover

`transport_mode` defaults to `failover`: L2 links → IP with health/metric
failover → TCP/UDP → TollGate. It needs no MPTCP, no FIPS, no mesh, and no
extra keys/MTU. Selecting failover works even when the optional components are
absent.

### D2 — Modes are compositions with feasibility checks

| Mode | Layers | Default | Requirements |
|---|---|---|---|
| `failover` | IP + health/metric failover | **yes** | none |
| `mptcp` | per-uplink policy/fwmarks → MPTCP TCP subflows → local TCP proxy → portal | no | kernel MPTCP + configured bond proxy |
| `fips` | IP/failover → `fips0` UDP overlay → FIPS peers/apps; portal stays local | no | FIPS daemon + `fips0` |
| `mptcp_fips` | uplinks/MPTCP → explicit UDP-over-bond carrier → `fips0` → FIPS apps | no — **experimental** | MPTCP + FIPS + TUN + validated carrier |

`fips_underlay=mptcp_udp_carrier` is valid only with `mptcp_fips`; it means a
single UDP transport surfaced to FIPS over the bond, **not** standard MPTCP
UDP. `mesh_underlay=80211s` is lab-only and valid only under FIPS/
`mptcp_fips`; the captive portal never runs on mesh L2. A missing capability
produces a plan with `feasible=false`, `mode=failover`, and the missing pieces
in `reason`; it never pretends a layer is active. FIPS control/peer traffic
is separate from NDS captive clients and keeps a direct fallback.

### D3 — Capability registry and read tiers

`src/capability_registry` is the canonical ContextVM/admin-safe list, exposed
to the portal through `tollgate capabilities`. Money/secret commands (drain,
fund, ssl, seed/reveal) are structurally excluded. Writes are maintainer-only.
`cvm_read_policy` is `public` (any signed caller) or `owner_only`; unknown
values fail closed to owner-only. The admin UI may become an optional
schema-driven napplet/PWA backed by a browser Nostr runtime, but the local
board and CLI remain the always-available fallback and the browser holds no
nsec.

### D4 — Privacy by role

- **Infrastructure providers** (relay/FIPS/TollGate/upstream operators)
  optimise efficiency/capacity/cost/energy and may publish coarse signed
  capability/metric aggregates. They must not publish tenant/user data, raw
  topology/traffic matrices, MAC/IP, payload, or exact locations.
- **Infrastructure users** optimise privacy/unlinkability. Per-user flows,
  exact locations, social/topology graphs and detailed time series stay local,
  opt-in, aggregated, owner-scoped, and minimized. Public dissemination uses
  coarse aggregates only; owner/peer data uses NIP-44/ContextVM.
- FIPS identity/topology is sensitive; labgrid experiments use synthetic
  traffic, not customer traces.

## Stealth blend-in SSID

`stealth_ssid_mode` (`branded|blend|custom`) plus `guest_ssid` records an
explicit operator choice. Suggestions are offline-generated, never auto-set,
never copy neighbours/ISPs/identity keys, and the private AP is untouched. The
optional Routstr backend (`src/stealthssid`) is called only on an explicit,
capped, balance-checked and confirmed action; it sends no neighbour/location
data, caches outcomes, and is never called at boot/apply. The signed
`:2121` advert and vendor IE remain the discovery authority.

## Experimental carrier prototype and metrics

`src/udpbond` is the lab-only carrier prototype: one TCP connection (which may
be a kernel MPTCP socket or MPTCP-capable proxy path) carries length-prefixed
UDP datagrams, with a local UDP listener and a server-side fixed UDP peer. It
is explicitly **not** standard MPTCP UDP and does not change routing/firewall
state; it stays gated behind labgrid evidence and direct fallback. The
transport plan keeps `mptcp_fips` infeasible until a validated carrier is
configured. `src/miningmetrics` exposes fixed-enum Prometheus counters/gauge
for the optional mining role without client/worker labels. `src/brag` and the
`publish` CLI/CVM surface implement the opt-in brag/wifistr publisher
(coarse geohash, aggregate-only, rate-limited, no credentials).

## Verification

- `src/transportmode`, `src/stealthssid`, `src/capability_registry` tests.
- ContextVM read-tier/write-authorization/dispatch tests.
- CLI stealth/transport tests with fake UCI; no router required.
- Router acceptance and labgrid harness live in PRTA; hardware validation is
  pending human sign-off.
