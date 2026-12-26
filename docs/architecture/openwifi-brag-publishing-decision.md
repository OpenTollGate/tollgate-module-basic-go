# OpenWiFi/wifistr discovery and opt-in brag publishing — boundary

> **Status: roadmap boundary (2026-12-25).** W1–W4 OpenWiFi consent/publish
> work is tracked in the open upstream PRs/portal UI; this ADR records the
> generic rules the follow-on publisher must obey.

## Decisions

- **Consent first.** Publishing the operator's own guest network uses
  `security: None`, `captive: true`, no credential, and is a separate explicit
  opt-in. Publishing an upstream venue's credentials requires a validating
  consent record with `publish: allow`; absence denies. Unknown venues are
  never auto-joined/published.
- **Location is operator-supplied and coarse.** No IP geolocation. Require an
  explicit coarse geohash (e.g. 4–5 chars) and publish only the coarse tags;
  never publish exact GPS, MAC/IP, client counts, SSIDs of private networks or
  secrets. Refuse the management/private SSID by resolved UCI name and by
  `Private-` prefix.
- **wifistr discovery (kind 38787).** Signed suggestions only; entries carry no
  credential field. Relay subscriptions filter by geohash; unknown/deleted
  entries are dropped. Relays dedupe retries by event id; publication is not
  retractable, so the UI must say so.
- **Brag publisher (generic, opt-in).** A router may publish kind-0 profile
  metadata, kind-1 aggregate milestone notes, and optionally a replaceable
  kind-30078 status. It is rate-limited and coarse: aggregated counters only,
  never per-user flows, MAC/IP, exact locations, payloads, topology graphs, or
  secrets. It is disabled by default and exposed only as an owner-tier
  capability; public dissemination must follow the provider/user privacy roles
  in the transport-modes ADR.
- **BTC Map is separate.** BTC Map is OSM-based; listing/export is an operator
  workflow, not an automatic Nostr spam publisher and not coupled to brag.
- **Live metrics never ride these channels.** Nostr/Blossom/nsite are low-rate
  discovery/evidence/static-UI; live operational metrics stay local
  Prometheus/VictoriaMetrics as in the FIPS-metrics ADR amendment.

## Follow-on acceptance

- Config/schema opt-in with default off; coarse-geohash required; refusal tests
  for private SSID, credential fields, missing geohash, exact coordinates and
  rate-limit excess.
- Portal admin approval/publish UI is owned by the portal PR; router/PRTA tests
  assert the event has no credentials and no private name.
