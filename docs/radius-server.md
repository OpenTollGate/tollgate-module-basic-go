# Opt-in RADIUS server

> **Implementation proposal, not a released WPA2-Enterprise feature.** The
> RADIUS implementation is under review in PRs [#1400](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1400),
> [#1402](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1402),
> [#1403](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1403),
> [#1405](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1405),
> and [#1407](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1407).
> Config keys and the venue renderer are proposed in
> [#1401](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1401) and
> [#1408](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1408).
> Instructions below describe those branches; they do not imply availability
> on the default branch. Human review and router acceptance remain pending.

## Protocol boundary: PAP is not WPA2-Enterprise

The proposed responder accepts **RADIUS PAP**, with a Cashu credential in
`User-Password` (and, for split credentials, `User-Name`). It does **not**
implement EAP, an EAP state machine, TLS tunnel termination, or WPA key export.

A hostapd WPA2-Enterprise authenticator forwards EAP in RADIUS `EAP-Message`
attributes. It does not turn a supplicant's password into a top-level RADIUS
PAP `User-Password`. Even EAP-TTLS/PAP has an outer EAP/TLS exchange that must
terminate somewhere before inner PAP is available. The current handler
rejects a request without `User-Password`; changing an address or shared
secret cannot bridge this protocol gap. See
[RFC 3579 §3](https://www.rfc-editor.org/rfc/rfc3579#section-3) and
[hostapd's IEEE 802.1X documentation](https://w1.fi/hostapd/).

**Do not switch an existing guest or management SSID to WPA-EAP using this
server.** The C3 hostapd integration and D3 association test are blocked until
an explicitly reviewed EAP architecture is agreed. A PAP test client receiving
Access-Accept is not evidence that a phone can associate using WPA2-Enterprise.
This document supplies no hostapd fragment or automatic wireless conversion.

## Deployment modes

| Mode | Intended leg | Current boundary |
|---|---|---|
| A: co-located NAS | Loopback UDP, default `127.0.0.1:1812` | In-process PAP tests in B5; hostapd EAP integration blocked |
| B: same-LAN headend | Explicit LAN UDP address | B5 permits explicit binding and source-network secrets; E1 concurrency/accounting hardening and E2 profile remain pending |
| C: remote venues | RadSec over a protected transport, reachable through an ingress lease | Not implemented; experimental Phase 5 is gated on Phases 0–4 |

Never send bare UDP RADIUS over a WAN or mesh. FIPS is an egress transport,
not an authentication security boundary. A future remote headend needs RadSec
and stable ingress reachability; neither is supplied by the PAP UDP listener.

## Configuration

The proposed `config_manager` section is independent of the portal path:

```json
{
  "radius": {
    "enabled": false,
    "listen": "127.0.0.1:1812",
    "secrets_file": "",
    "mode": "pap",
    "session_unit": "time"
  }
}
```

| Key | Default | Meaning |
|---|---|---|
| `radius.enabled` | `false` | No listener while disabled; omission must not enable it |
| `radius.listen` | `127.0.0.1:1812` | UDP bind; any off-loopback binding is an explicit operator decision |
| `radius.secrets_file` | empty | Per-NAS secrets file; empty path prevents enabled startup |
| `radius.mode` | `pap` | Only supported mode; this does not select an EAP method |
| `radius.session_unit` | `time` | Only accepted config value; byte-metered grants do not advertise Session-Timeout |

An enabled startup error is reported without terminating the primary module.
The proposed wiring reads config at boot; changing JSON does not itself
reconfigure the live listener. Apply through the existing configuration
workflow and perform a controlled service restart, preserving an independent
management path. Disable by setting `radius.enabled=false` and restarting;
verify the UDP socket is gone. No packaging hook currently creates secrets,
rewrites wireless configuration, or opens a firewall port automatically.

### Shared secrets

The proposed file format maps **datagram source networks**, not untrusted
`NAS-Identifier` attributes, to secrets:

```text
# Replace this placeholder with a locally generated, unique NAS secret.
127.0.0.1/32 REPLACE_WITH_LOCALLY_GENERATED_SECRET
```

Provision the file as root with mode **0600**, and configure the NAS with the
same secret using its protected credential workflow. Never paste actual
secrets or Cashu tokens into logs, PRs, command history, or test evidence.
The placeholder above is not a usable deployment credential.

The loader refuses non-regular files and group/other access. Longest-prefix
source matching selects a secret; duplicate networks are errors. An unknown
source receives no response. A loopback NAS must use a source covered by the
file; a NAS-Identifier string cannot override that selection.

## Authentication, settlement, and accounting

The PAP handler decodes the Cashu v4 credential, applies the test-mint policy,
redeems through the existing wallet, and grants through
`Merchant.GrantRadiusCredit`, which reuses the portal/mining session-grant
pipeline. No RADIUS code opens the access valve directly. Token compaction
and the optional split representation are implemented in `src/radiusserver`;
this is not a promise that an arbitrary full token fits one PAP attribute.

The production default mint policy accepts only the public testnut test mint
URLs declared by `DefaultTestMintPattern`. It is not a production-mint
configuration recipe. Private/local address literals and local hostnames are
refused; do not widen the policy to `.*` to make a local fixture pass.

For time-metered grants, Session-Timeout is the remaining paid-through
watermark minus the current time, not simply the number of sats. The wallet's
spent-token rejection is authoritative: the server does not cache-accept a
replayed token. A failed grant after redemption records an owed grant through
the merchant seam and rejects access. This does not claim end-to-end
exactly-once recovery: B5's receive path has an in-flight guard but does not
add the receive-intent journal used by other payment paths. An ambiguous
payment must be reconciled, not blindly resubmitted or paid again.

Accounting Start, Stop, and Interim requests are authenticated and mapped to
`accounting_start`, `accounting_stop`, and `accounting_update` JSONL entries.
The proposed sink is `/var/lib/tollgate/radius-ledger.jsonl`, mode 0600.
Malformed, unauthenticated, unsupported, or failed-to-persist accounting is
not acknowledged, allowing NAS retransmission. B5 dispatches accounting on
the same configured UDP socket; it does not open a separate default 1813
listener. Configure and verify a PAP NAS accordingly.

## Composed profiles

The C2 `ApplyVenueProfile`/`RenderProfile` API renders configuration only. It
combines a loopback RADIUS configuration with an MPTCP bond constrained to
`guest_only`, so management traffic is not steered into a broken bond. It
requires a secrets-file path and validated bond inputs. It does not create
the file, apply wireless settings, or prove an association works. There is
no new profile CLI implied by this API.

`venue+roaming` and `headend` are named but explicitly refused by the current
renderer until their respective implementation phases. FIPS and
`tollgate-ingress` remain separate components, not module dependencies.

## Verification and release gates

Source-level tests and coverage are attached to the implementation PRs.
They cover codec/credential handling, mock redemption and session grants,
accounting, listener gating, and source-based secret selection. Offline and
in-process tests are not router-visible acceptance evidence.

QEMU, SHC, physical GL-MT3000 association, management-preservation checks,
and human manual validation are **NOT VERIFIED** for this feature. PRTA owns
router acceptance and artifact-bound evidence. Its
[RADIUS test strategy](https://github.com/OpenTollGate/physical-router-test-automation/blob/main/docs/RADIUS-TEST-STRATEGY.md)
records the fixture conventions. Do not mark the feature ready to merge or
release based only on PAP unit tests.

## Attribution

The design and derived handlers credit Amperstrand's MIT-licensed
[tollgate-auth](https://github.com/Amperstrand/tollgate-auth). Attribution is
proposed in [A0 / #1398](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1398),
which must merge before derived implementation code. That PR adds
`docs/radius-attribution.md` and the NOTICE reference; derived source files
retain their MIT headers. This documentation does not replace those notices.
