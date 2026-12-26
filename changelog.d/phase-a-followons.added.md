feat(followon): vendor-IE discovery wiring, blend-in SSID suggestions, transport modes, capability registry, and FIPS-metrics prototype

- guest-only vendor IE emitter wired into boot; foreign `vendor_elements` preserved; brand-SSID discovery boost removed; signed kind-10021 remains authority.
- `stealth_ssid_mode` / `guest_ssid` with offline suggestion-only UX, explicit apply validation, and optional capped/confirmed Routstr backend (`src/stealthssid`).
- `transport_mode` (failover default; mptcp, fips, experimental mptcp_fips opt-in) with feasibility/fallback planning (`src/transportmode`).
- canonical capability registry shared by ContextVM (`src/capability_registry`) and CLI, new read/write tools, configurable CVM read tier.
- read-only FIPS metrics/bottleneck/resource-gate prototype and roadmap amendments (`src/fipsmetrics`).
