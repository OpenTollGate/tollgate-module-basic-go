# Open-WiFi upstream sourcing

`src/openwifi_source` answers one question: **may this WiFi network be used as a
TollGate upstream?**

## The position: never trust the network

Confidentiality belongs to the customer. Anyone using a TollGate on a stranger's
WiFi should run their own VPN with a provider they trust; a TollGate cannot
promise that, and must not imply it. The portal says so plainly rather than
suggesting the network is safe.

What a TollGate *can* control is whether it becomes the party that hands
plaintext to a hostile gateway. So a relay upstream is usable only inside an
authenticated tunnel to an exit the operator controls, and only after that tunnel
has been verified. This is not customer protection; it is the minimum standard
for not being the exposure. A customer who ignores the advice owns that choice —
but the gateway should not have made it for them.

Within that precondition there are two admissible cases:

1. **The network is genuinely open** (no credential at all).
2. **The operator declared the venue** and its consent URL, and the venue's own
   HTTPS origin says relaying is permitted.

Everything else is refused. The map is a discovery aid, not an authority: an
entry's password is not permission, and this package never treats a credential
as consent.

## Transport is a precondition, checked first

`Transport` is supplied by the caller. The zero value is untrusted, so "not
known yet" can never equal "tunneled".

| Field | Source |
| --- | --- |
| `Tunneled` | configuration; never anything learned over the link |
| `Verified` | set only after the liveness probe (route + DNS + HTTP 204) passes |
| `BondMember` | the multi-WAN layer, after the member is added |

`AdmitDeclared` checks in this fixed order:

1. transport → refuse if not tunneled (`upstream-not-tunneled`) or not verified
   (`upstream-tunnel-unverified`)
2. open network → admit
3. consent record names this SSID → else refuse
4. expiry → refuse when absent or past
5. explicit resale `deny` → refuse

Two invariants follow:

- **Consent alone is insufficient; tunnel alone is insufficient.**
- **Nothing is admitted without a verified tunnel, including open networks** —
  an open AP is still a stranger's gateway.

Transport is checked before consent on purpose: the link is unusable before
consent is interesting, and an operator should be told the transport is the
problem rather than being sent to fix a consent record that was already fine.

`BondMember` is deliberately **not** a gate. Bonding is a rollout constraint —
add the link as a member rather than replacing the active uplink — not a
security property, and a single-link router with no bond may legitimately use a
tunneled upstream.

## Consent is about resources

Tunneling removes the man-in-the-middle concern; it does not give permission to
consume someone's paid uplink. A DSL line is somebody's connection, whose terms
often forbid relaying, and bonding can saturate it in a way a single session
rarely would. That is what the consent record answers.

### The record

```
GET https://<venue-domain>/.well-known/wifistr-claim.json
{ "ssid": "Cafe-Guest", "pubkey": "<hex, optional>",
  "expires": 1800086400, "resale": "allow" | "deny" }
```

Resale is deny-by-exception: an absent policy is permission, recorded as
`ResaleSource: presumed` so a caller can log whether it relied on a statement or
on its absence. An unrecognised policy value is refused rather than interpreted
charitably. An absent `expires` leaves the record expired, so a file that
forgets its deadline grants nothing — permissiveness about resale does not leak
into permissiveness about deadlines.

## What is not implemented here

This package is the rule only. It performs no I/O and is not wired into
`upstream_detector` or `wireless_gateway_manager`, so no released router changes
behaviour. Wiring remains gated on:

- a config block for declared venues (URL, SSID, refresh interval), default
  **off**, with its schema migration,
- an HTTP fetch with a cache and an expiry-aware refresh, in the caller,
- tunnel establishment and the liveness probe that sets `Verified`,
- router-visible verification on hardware: unit tests prove the rule, not that a
  tunneled relay carries traffic.

## Not implemented anywhere, deliberately

There is no claim event and no protocol change in any map project. An earlier
draft of this package parsed a proposed owner-claim kind; it was removed when the
mandatory tunnel removed the security motive, and because shipping a parser for
a format nobody publishes is dead code.

## Non-goals

- Adopting a password-protected network on the strength of an unverified map
  entry.
- Implying that a venue's WiFi is safe because it is on the map.
- Publishing, relaying or displaying inventories of third-party neighbouring
  access points.
- Any interaction with the driver vulnerabilities the firmware-risk advisory
  describes. That advisory is read-only text; it never selects, joins, or
  authenticates anything.
