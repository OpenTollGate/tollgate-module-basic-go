# Wireless Gateway Manager

Manages upstream Wi-Fi connectivity for tollgate routers running OpenWrt.

## Architecture

```
main.go
  ├── Connector (UCI/STA management)
  ├── Scanner (iw scan operations)
  ├── UpstreamManager (daemon loop)
  ├── VendorElementProcessor (TollGate vendor IEs)
  └── CLIServer (Unix socket CLI)
```

All components share a single `Connector` and `Scanner` instance created at startup.

### Components

- **Connector** (`connector.go`) — Manages OpenWrt UCI configuration for STA interfaces, DHCP, radio setup, upstream switching, and stale STA cleanup.
- **Scanner** (`scanner.go`) — Scans Wi-Fi radios via `iw`, parses results, detects encryption, finds best radio for a given SSID.
- **UpstreamManager** (`upstream_manager.go`) — Background daemon that monitors connectivity, scans for better upstreams, switches automatically on signal degradation or connectivity loss.
- **VendorElementProcessor** (`vendor_element_manager.go`) — Encodes/decodes TollGate vendor-specific IEs (802.11 IE type 221, OUI `21:21:21`). Carries gateway metadata: version, flags (reseller, internet, open), mint URL, pubkey. Gated behind `vendor_ie_discovery` config flag.
- **CLIServer** (`cli/server.go`) — Unix domain socket server exposing `tollgate upstream *` CLI commands.

## Configuration

All upstream Wi-Fi settings are surfaced in `/etc/tollgate/config.json` under the `upstream_wifi` key:

```json
{
  "upstream_wifi": {
    "scan_interval_seconds": 300,
    "fast_check_seconds": 30,
    "lost_threshold": 2,
    "hysteresis_db": 12,
    "signal_floor": -85,
    "blacklist_ttl_minutes": 60,
    "emergency_penalty": 20,
    "max_consecutive_failures": 3,
    "switch_cooldown_minutes": 10,
    "startup_grace_seconds": 90,
    "post_switch_wait_seconds": 5,
    "dhcp_timeout_seconds": 180,
    "manual_pause_seconds": 120
  }
}
```

| Field | Default | Description |
|---|---|---|
| `scan_interval_seconds` | 300 | Full scan cycle interval |
| `fast_check_seconds` | 30 | Connectivity check interval |
| `lost_threshold` | 2 | Consecutive failures before emergency scan |
| `hysteresis_db` | 12 | Minimum signal improvement (dBm) to trigger switch |
| `signal_floor` | -85 | Switch if active signal drops below this |
| `blacklist_ttl_minutes` | 60 | How long to blacklist a non-functional SSID |
| `emergency_penalty` | 20 | Penalty applied to TollGate SSIDs during emergency scans |
| `max_consecutive_failures` | 3 | Switch failures before circuit breaker cooldown |
| `switch_cooldown_minutes` | 10 | Circuit breaker cooldown duration |
| `startup_grace_seconds` | 90 | Defer automatic scans and switches at startup; active login windows keep checking |
| `post_switch_wait_seconds` | 5 | Wait after switch before verifying connectivity |
| `dhcp_timeout_seconds` | 180 | Timeout for DHCP after switching upstream |
| `manual_pause_seconds` | 120 | Pause duration after manual CLI connect |

## CLI Commands

```
tollgate upstream scan              # Scan for upstream networks (includes peer metadata)
tollgate upstream connect <SSID> [PASS]  # Connect to upstream / peer
tollgate upstream list              # List configured STA sections
tollgate upstream remove <SSID>     # Remove a disabled STA
tollgate upstream known             # Known TollGate peers from scan history
tollgate upstream status            # Live peer session, spend and allotment
tollgate upstream disconnect        # Stop peering; fall back to a known good non-TollGate upstream
tollgate status                     # Service status (includes NetworkOK)
```

## Firmware-risk advisory

Some routers ship MediaTek's closed `mt_wifi` access-point driver instead of the
open `mt76` one, and published driver issues are not fixed in every firmware
image that ships it. When a scan record or a completed upstream join names an
AP whose vendor prefix is in the shipped advisory table, TollGate adds one
advisory line:

```
likely mt_wifi firmware on this GL.iNet AP (low), basis oui: mt_wifi 7.6.x on
stock GL.iNet firmware — advisory https://…, OpenWrt https://…
```

Read it as a **likelihood, never a verdict**. The only input is the vendor
prefix of the BSSID, and a prefix identifies the vendor, not the model, the
firmware, or the driver version. A GL.iNet router that already runs OpenWrt has
the same prefix and is not affected; that is why the hint is suppressed for
TollGate peers, which run the OpenWrt stack the advisory names as the fix. It is
also why the line says "likely" and reports its basis.

The advisory is local and passive:

- It is derived from data the scan already collected. No frames are sent, no
  handshake is attempted, and nothing is probed over the network.
- Nothing is published to a relay, a map, or any third party, and no inventory
  of neighbouring APs is produced. The hint exists so an operator can judge the
  upstream they are about to depend on or have just joined.
- It never affects candidate selection, pricing, trust, or access. The field
  rides along with the scan record and the join message.

`tollgate upstream scan` carries the hint in its JSON as `firmware_risk` for any
AP the table matches; `tollgate upstream connect` appends the line for the AP
the join actually landed on.

The table is [`src/wireless_gateway_manager/advisories.json`](../src/wireless_gateway_manager/advisories.json),
embedded at build time so it works without internet access. Adding a row is a
reviewed data change: it needs a vendor prefix in canonical `AA:BB:CC` form, the
advisory and OpenWrt URLs, a confidence, and a `source` for the prefix→vendor
mapping. Duplicate prefixes are refused at load time, and a contract test
(`firmware_risk_test.go`) fails the build if a row is unusable.

## Reseller Mode

When `reseller_mode` is enabled in config, the daemon automatically discovers and connects to open `TollGate-*` SSIDs alongside known fallback networks (the shipped captive SSID carries a leading `!` sort decoration, `!TollGate-*`, which the recognizer treats as optional — the bare form still matches). Non-TollGate SSIDs are only considered if a disabled STA section already exists for them.

The scan also carries the peer metadata from the TollGate vendor IE: reseller capability, internet advertised, open network, mint URL and pubkey. `upstream status` exposes the live session's allotment, usage, spend, price, mint and bootstrap phase to the admin Peering page.

`upstream disconnect` is the explicit "stop peering" verb. It selects the best known, non-blacklisted, non-TollGate upstream, switches to it, verifies connectivity, and only reports success when that check passes. If every fallback fails, it restores the peer and returns an error instead of leaving the router offline.

## Recovery after internet loss

Emergency scans can try a known saved upstream even when its signal is weaker than the active connection. Signal hysteresis still applies to routine optimization. Candidate filtering, BSSID blacklists, reseller policy and the circuit breaker remain in force; an unknown private network is never enrolled automatically.

After a handover, the existing layered connectivity probe retries failures over a 30-second convergence window, using `post_switch_wait_seconds` between attempts. An in-flight probe keeps its own timeout and can finish after that window. A later handover or manual join supersedes the old verification, so it cannot blacklist the new connection or publish stale connectivity metadata.

Manual plain/streaming joins acquire an explicit writer lease before enabling radios and hold it through scanning, STA creation and the full DHCP wait, even when that operation exceeds `manual_pause_seconds`. Remove and stop-peering fallback use the same lease. Concurrent manual writers serialize. Automatic switch decisions recheck pause and generation while holding that lease through the connector call; startup nudges, candidate creation, radio enabling and cleanup also decline without queueing when it is busy. A completed manual operation invalidates scans and connectivity observations from before it. Declined work does not count as a failed connection or trigger cooldown. The existing timed pause is retained after a join. A successful manual join clears the failure entry for the selected SSID/BSSID only.

`BeginManualOperation`/`EndManualOperation` remain nested pause-only scopes; they do not grant writer ownership. Radio-mutating callers use `BeginManualWriter` and defer its `End`. The lease coordinates this manager and its CLI handlers, not external root/UCI writers. `LoopTicks` reports loop progress without using a radio mutation as a heartbeat. These source-level concurrency tests do not qualify RF, DHCP handover or deployed-router recovery; those remain PRTA/physical acceptance gates.

## Consent manifest for open upstreams

Automatic selection treats two kinds of upstream differently:

- a **TollGate peer** (`!<brand>-<suffix>`) is the payment network and stays
  auto-connectable;
- a **venue/hotel/airport AP** is someone else's network. Joining it is an
  operator decision for that specific AP, not a side effect of a stronger
  signal.

`upstream_wifi.consent_manifest` is that decision list. An open SSID with no
matching `pre-accepted` entry is **observed, never joined**; no portal request
is made and no credentials are read.

```json
{
  "upstream_wifi": {
    "allow_any_open": false,
    "consent_manifest": [
      {
        "match": "Manchester Airport*",
        "tos_url": "https://www.manchesterairport.co.uk/terms",
        "consent": "pre-accepted",
        "recipe": "man-purple-free"
      },
      {
        "match": "CafeGuest",
        "tos_url": "https://cafe.example/terms",
        "consent": "per-session"
      }
    ]
  }
}
```

- `match` is an exact SSID or a prefix ending in `*`. SSIDs are
  case-sensitive.
- `pre-accepted` allows automatic joins.
- `per-session` requires a human for each visit and is never joined
  automatically.
- `tos_url` records the terms the operator reviewed; it is advisory and is
  never fetched automatically.
- `recipe` names the portal recipe for the network (advisory until the recipe
  engine lands).

Exemptions, deliberately:

- TollGate peers (the payment network);
- the `Private-` management SSID;
- saved **encrypted** networks — the operator already supplied the key, which
  is the consent;
- legacy callers with an empty encryption value, which older scanner paths
  did not populate. Current parsed records never use that legacy exemption.

Current scan records with unknown or truncated security are explicitly marked
`unknown` and refused for automatic joining, even with `allow_any_open`. The iw
parser distinguishes open capabilities from Privacy, WPA and RSN records.

`allow_any_open` is the explicit override for an unseen open AP. It is off by
default, and setting it is the operator's acknowledgement that an unseen
network cannot carry informed consent.

This policy is only about **joining**. It does not rotate a MAC address, a
node key or an identity, and it does not retry a portal to obtain another free
session.

## Venue portal login window

An associated venue Wi-Fi uplink that returns an unexpected HTTP probe response
gets one two-minute opportunity for manual portal login. Startup, periodic checks
and post-switch verification share the same deadline. Repeated captive responses,
newly learned BSSIDs and transient route/DNS/HTTP errors do not extend it. During
that window the manager keeps probing, including during startup grace, and declines
automatic radio nudges, cleanup, scanning, switching and failure blacklisting.
The uplink is still reported unhealthy until the Internet probe actually succeeds.

Verified Internet access clears the window and the loop's loss count. Losing the
association resumes ordinary recovery immediately. Manual joins, disconnect and
stop-peering retain priority; a new connection generation invalidates old callbacks.
The existing TollGate gateway-recognition exemption remains in place.

At expiry the manager requests a saved-network-only fallback, even in reseller
mode and even if the alternative has a weaker signal. It does not enroll unknown
TollGates from this timeout or force a disconnect when no saved alternative exists.
Startup grace, manual pauses, cooldown, the next control tick and candidate
availability may defer the actual handover beyond two minutes. Structured logs
report window start, successful Internet verification, expiry and deferred fallback.

An unexpected HTTP response is only suspected captivity: a false positive can cause
one bounded delay. This adds no portal credential storage, automatic login,
frontend or public configuration field. The internal `PortalLoginWindow` constructor
override uses two minutes for zero or negative values. Router/venue behavior still
requires artifact-bound PRTA acceptance; source tests alone do not qualify it.

## Circuit Breaker

After `max_consecutive_failures` consecutive switch failures, the circuit breaker enters a cooldown period (`switch_cooldown_minutes`). During cooldown, scan cycles are skipped to avoid rapid reconnection attempts.

## StaSTA Cleanup

On startup and before each scan cycle, `CleanupStaleSTAs()` removes STA network interfaces whose underlying wireless section no longer exists, preventing UCI pollution from previous connections.
