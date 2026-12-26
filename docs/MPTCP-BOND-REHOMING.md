# MPTCP bond peer rehoming — client Phase 1

Status: **implemented (client).** Static peers, health-based rehoming, discovery
of kind-10021 `capability=bonding` advertisements, and per-session Cashu payment
against the session endpoint are in place. The server side lives in the
companion `tg-mptcp-server` repo; its redeem/credential/budget adapters are
deployment-specific.

## What this adds

The bond config used to name one de-aggregation server and one static
Shadowsocks password. It now accepts a **peer list** and keeps the active peer
on a working candidate:

- probe the current peer;
- keep it while it is healthy and no candidate is materially better;
- switch on repeated failure, a failed credential, or a materially cheaper /
  healthier peer;
- **new session on every switch** (MPTCP cannot migrate a live connection to a
  different server, and the operator accepted new sessions);
- if the new peer does not come up, restart the previous peer and keep it active.

A legacy `server`/`method`/`password` config is synthesised into one peer, so
nothing about an existing device changes. The whole section remains opt-in and
disabled by default.

## Config

```jsonc
{
  "mptcp_bonding": {
    "enabled": true,
    "policy": "guest_only",
    "uplinks": [{ "interface": "lan1" }, { "interface": "phy1-sta0" }],
    "steering_cidr": "10.115.249.0/24",
    "subflows": 8,

    "peers": [
      {
        "id": "ams-1",
        "endpoint": "203.0.113.10:65101",
        "method": "chacha20-ietf-poly1305",
        "credential": "seed-only-fallback",   // SECRET; runtime may override
        "mint": "https://mint.example",
        "metric": "bytes",
        "price_per_step": 1,
        "step_size": 1048576,
        "min_steps": 1,
        "payment_endpoint": "http://203.0.113.10:2121/",
        "priority": 0,
        "transport": "proxy-terminated"
      },
      {
        "id": "fra-1",
        "endpoint": "203.0.113.11:65101",
        "method": "chacha20-ietf-poly1305",
        "metric": "bytes",
        "price_per_step": 2,
        "step_size": 1048576
      }
    ],

    "probe_interval": 30,
    "probe_command": "curl -fsS -m 5 --socks5-hostname 127.0.0.1:1081 https://api.ipify.org >/dev/null",
    "switch_cooldown": 600,
    "max_switches_per_hour": 4,
    "hysteresis_pct": 15,
    "failure_threshold": 3,
    "max_loss_pct": 20,
    "max_rtt_ms": 0,
    "state_path": "/var/run/tollgate/bond-active.json",
    "apply_command": "/usr/local/sbin/tollgate-bond-apply",

    "discover_relays": ["wss://relay.example"],
    "advert_urls": ["http://203.0.113.10:2121/"],
    "advert_refresh": 300,
    "max_peer_age": 900
  }
}
```

`credential` is a **static seed fallback**, not the long-lived design. A peer
with a `mint` and a price is **paid**: the client buys a Cashu token for
`price_per_step × steps`, POSTs it to `payment_endpoint` (default
`http://<host>:2121/`), and receives an ephemeral per-session Shadowsocks
password in the response. That password is passed to the transport at switch
time and never written to the config or the state file. `min_steps` (default 1)
is the purchase floor.

## Discovery

The static `peers[]` list is the seed. Two discovery sources add more:

- **Nostr relays** (`discover_relays`): subscribe to kind-10021 events with the
  `capability=bonding` tag.
- **Direct advert URLs** (`advert_urls`): `GET` a peer's `:2121/` advert on a
  refresh interval.

An advertisement is accepted only when the signature verifies and it carries
the **exact** bonding extension:

```json
["capability", "bonding"]
["bonding", "mptcp"]
["endpoint", "203.0.113.10:65101"]
["accounting", "tunnel-bytes"]   // optional, but an unknown value is refused
```

A missing capability is **not** "bonding with defaults". A discovered peer
carries its advertised price/mint into the same selector as a static peer, so
price and health ranking apply uniformly. Discovered entries expire after
`max_peer_age`; static entries never expire. A discovered entry for a static
peer keeps the static seed credential if the advert does not carry one.

## Selection rules

- Eligibility: probe up, consecutive failures below `failure_threshold`, loss
  and RTT within the configured bounds. A peer that has never been probed is
  eligible for the initial selection.
- Ranking: operator `priority` first, then known price (sats/GiB), then health,
  then a stable ID tie-break. A millisecond-metered peer has no GiB price and is
  ranked by priority/health.
- Hysteresis: a healthy current peer stays unless a candidate is cheaper by
  `hysteresis_pct`, has higher priority, or is materially healthier.
- Cooldown and `max_switches_per_hour` apply to **discretionary** switches only.
  A current peer that crosses `failure_threshold` is replaced even during a
  cooldown: staying on a dead peer is not safe anti-flap behaviour.
- A failed candidate is recorded and skipped on the next tick. If the previous
  peer can be restarted, it is restored and stays active.

## Applier contract

The Go module deliberately does **not** own the Shadowsocks lifecycle. It emits
the decision through an applier. The default `FileApplier`:

1. runs `apply_command`, if set;
2. writes `/var/run/tollgate/bond-active.json` (mode 0600) **after** the command
   succeeds.

The command receives:

| Name | Where |
|---|---|
| `BOND_ACTION` | environment: `start` or `stop` |
| `BOND_PEER_ID` | environment |
| `BOND_ENDPOINT` | environment |
| `BOND_METHOD` | environment |
| `BOND_TRANSPORT` | environment |
| `BOND_STATE_PATH` | environment |
| credential | **stdin** (start only) |

The credential is on stdin, not in the environment and not in the state file:
environment variables are visible to other processes, and a runtime secret must
not be left at a predictable path.

The state file contains only `peer_id`, `endpoint`, `method`, `transport` and
`updated_at`.

## Probe contract

`probe_command` runs with `BOND_PEER_ID` and `BOND_PEER_ENDPOINT`. Exit 0 means
healthy. It may print a JSON object to override the result:

```json
{"up": true, "rtt_ms": 23.4, "loss_pct": 0}
```

A plain TCP dial is the default, but it does **not** prove authentication or
egress. The OMR incident is the reason: a Shadowsocks server resets a wrong-key
stream after the TCP handshake, so a port probe says healthy while every flow
fails. Use a probe that checks traffic through the active tunnel.

## Paid session contract

The client POSTs the token as `text/plain` to the peer's payment endpoint:

```http
POST /   Content-Type: text/plain   body: <cashu token>

200 {"allotment": 1048576, "metric": "bytes",
     "credential": "<ephemeral-ss-password>",
     "endpoint": "203.0.113.9:20001",
     "method": "chacha20-ietf-poly1305",
     "expires_at": "2026-12-12T12:00:00Z",
     "transport": "shadowsocks"}
```

`endpoint`/`method` are optional. When present, the rehomer adopts them for this
session before starting the transport (the server can allocate a per-session
`ss-manager` port). When absent, the peer's configured endpoint/method is used.

The session is cached until 60 seconds before `expires_at`; a switch after that
buys a new one. `credential` is required. A **2xx without a credential or
without parseable JSON is treated as ambiguous and is not auto-redeemed**,
because the server may already have spent the token. A transport error or a
non-2xx response is a definitive failure and the token is returned to the wallet
(or journaled for manual recovery) through the injected recoverer.

`SessionCredentialSource.Sessions()` exposes the accounting state (`allotment`,
`spent`, `paid_at`, `expires_at`) for the admin surface.

## What is not built yet

- The server role itself: advertising, token redemption, per-session credential
  issuance, and tunnel-boundary metering live in `tg-mptcp-server`. The client
  here speaks the contract; the live settlement/transport adapters are supplied
  per deployment.
- The transport lifecycle itself (`sslocal`/nftables) is still external; the
  applier contract is the seam.
- The `bond status` / `bond switch` CLI. The state file, the rehomer log, and
  `SessionCredentialSource.Sessions()` are the observability surface.

## Tests

```sh
make test M=src/mptcp_bonding
TG_NO_SYSTEMD_RUN=1 make go-battery
```

The tests cover legacy-to-peer migration, price/priority ranking, hysteresis,
cooldown, hourly caps, failure-threshold failover, failed-candidate rollback,
retry TTL, per-session credential use, no credential in status/state, the
disabled no-op, payment success/renewal/recovery/ambiguous-2xx, per-session endpoint adoption,
mixed paid/static routing, bonding-tag parsing and fail-closed, registry
merge/expiry/overlay, advert signature validation, polling, and provider wiring.

`src/bond_e2e_test.go` drives the whole client path against two fake peers: a
paid initial selection, a paid switch, and a rejected payment that rolls back to
the previous peer.
