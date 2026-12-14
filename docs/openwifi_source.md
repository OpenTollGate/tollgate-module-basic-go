# Open-WiFi upstream sourcing

`src/openwifi_source` answers one question: **may this WiFi network be used as a
TollGate upstream?**

A tollgate that relays a venue's WiFi is reselling access to someone else's
network, so the answer cannot come from a credential a stranger published or
from votes on a map entry. It has to come from the operator of that network.
Three cases are admissible:

1. **The network is genuinely open** (no credential at all).
2. **The operator declared the venue** and its consent URL, and the venue's own
   HTTPS origin says relaying is permitted. This path needs no protocol change:
   no map entry, no nostr event, just a file the venue publishes. See
   `AdmitDeclared`.
3. **The venue advertised consent on the map** as a signed owner claim, and
   that claim verifies. See `Admit`.

Everything else is refused. An entry with a password and no consent is not
admissible, however it was obtained.

## Resale is deny-by-exception

Both consent forms are permissive about resale: only an explicit `deny` refuses.
A record or claim that does not mention resale is read as permission, because
publishing consent at all is an affirmative step. The parsed `ResaleSource`
records whether that permission was **stated** (`explicit`) or **presumed**
(`presumed`), so an operator can log and show which one they relied on.

This is a deliberate choice with a known downside: a venue can publish consent
without realising it licensed relaying of a consumer line whose terms forbid it.
Operators should say so plainly, and venues that do not want to be relayed
should set `resale=deny`.

The default lives in exactly one place — `resalePermitted`, which refuses only
an explicit deny — so the two admission paths cannot drift apart. A test named
for the policy (`TestResaleDefaultsToPermitted`) fails if it is flipped back, and
it asserts the unset-policy case specifically, because that is the only case
that distinguishes the rule from an `== allow` comparison.

## Route 1: operator-declared consent

The operator names the venue and its consent URL. The caller fetches:

```
GET https://<venue-domain>/.well-known/wifistr-claim.json
{ "ssid": "Cafe-Guest", "pubkey": "<hex, optional>",
  "expires": 1800086400, "resale": "allow" | "deny" }
```

`AdmitDeclared` then requires a matching SSID, an unexpired record, and a
non-denied resale policy. TLS and the origin are the proof of control; there is
no signature to check and no coordinate to match, because the operator named
this venue rather than discovering it.

An absent `expires` leaves the record expired, so a file that forgets its
deadline grants nothing.

## Route 2: an owner claim on the map

A claim is an addressable nostr event, proposed as kind `38788`, signed by a key
the venue controls. It names the network entry it blesses by NIP-01 coordinate:

| Tag | Meaning |
| --- | --- |
| `a` | `38787:<pubkey>:<d>` — the network entry this claim blesses |
| `ssid` | the SSID, copied for robustness |
| `g` | coarse geohash; a claim must not be more precise than the network |
| `scope` | `single-ap` or `venue` |
| `resale` | `allow` or `deny` — absent means allow |
| `proof` | `http`, `dns-txt`, or `portal-token` |
| `expires` | unix seconds — absent means already expired |

`ParseClaimTags` refuses values it does not understand rather than guessing.

### The map admission rule

`Admit(candidate, claimState, now)` checks, in this fixed order:

1. open network → admit
2. no claim → refuse
3. signature not verified → refuse
4. proof of control not verified → refuse
5. claim names a different network → refuse
6. scope not `single-ap` → refuse
7. expired (or no expiry) → refuse
8. explicit resale deny → refuse
9. otherwise → admit

`ClaimState.SignatureValid` and `ClaimState.ProofValid` are supplied by the
caller, because only the caller has a nostr client and an HTTP client. The
package performs no I/O of its own, which is what makes the rule testable and
keeps the daemon from growing a second network stack.

### Why `venue` scope is refused

`scope=venue` would bless every AP of a venue with one claim, and without a
containment rule it degrades into a licence to relay any SSID near the claimed
location. The value is parsed and reserved, but `Admit` refuses it until a
containment rule is agreed and tested.

## What is not implemented here

This package is the rule only. It is not wired into `upstream_detector` or
`wireless_gateway_manager` yet, so no released router consumes a map entry or a
consent URL as an upstream. Wiring remains gated on:

- a config block for declared venues (URL, SSID, refresh interval), default
  **off**, with its schema migration,
- an HTTP fetch with a cache and an expiry-aware refresh, in the caller,
- for the map route, the claim event being accepted upstream and a geohash
  subscription joined on the `a` tag,
- a containment rule for `scope=venue`,
- router-visible verification on hardware: unit tests passing says nothing
  about whether a relayed upstream actually carries traffic.

## Non-goals

- Adopting a password-protected network on the strength of an unverified map
  entry. Consent is checked; credentials are not treated as consent.
- Publishing, relaying or displaying inventories of third-party neighbouring
  access points.
- Any interaction with the driver vulnerabilities the firmware-risk advisory
  describes. That advisory is read-only text; it never selects, joins, or
  authenticates anything.
