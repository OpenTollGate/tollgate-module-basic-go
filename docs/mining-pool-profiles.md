# Mining pool profiles

TollGate's mining integration is disabled by default. This document describes
non-secret, operator-selected labels for a downstream SHA-256 miner such as a
Bitaxe. A GL-MT3000 is **not** Bitcoin ASIC hardware: it should not enable
mining until an explicitly allowlisted downstream miner is installed.

## Configuration model

```json
{
  "mining": {
    "enabled": false,
    "backend": "stratum_v1",
    "pool_mode": "shared",
    "upstream_pool": "pool.example:3333",
    "pool_worker": "account.bitaxe-01"
  }
}
```

`pool_mode` is a UI/configuration label, not a provider selector:

| Value | Meaning |
|---|---|
| `shared` | Shared-pool payout model; choose the provider, endpoint, worker, payout configuration, and jurisdiction yourself. |
| `pplns` | Pay-per-last-N-shares model; expect variable payouts tied to a recent-work window. |
| `solo` | Solo/block-lottery model; a Bitaxe should be treated as an educational or lottery-like participant, not as expected income. |
| `custom` | Any other documented provider payout model. |

No profile embeds an endpoint, Bitcoin payout address, worker name, network
location, or credential. `pool_password` is write-only and injected at deploy
time from OpenBao.

## Documented examples — verify before use

These are public documentation examples only, not endorsements or defaults.
Providers change endpoints, terms, fees, jurisdictions, and security support.
Verify current provider documentation directly before enabling a real miner.

| Model | Public example | V1 endpoint / worker convention |
|---|---|---|
| Shared | Braiins Pool | `stratum.braiins.com:3333`; `account.worker`. Prefer its documented TLS or SV2 path where compatible. |
| Shared | ViaBTC | `btc.viabtc.io:3333`; account-specific worker convention. Confirm current account/payout documentation. |
| PPLNS | Public Pool PPLNS | `public-pool.io:13333`; `<bitcoin-address>.<worker>`. |
| Solo | Solo CKPool | `stratum.ckpool.org:3333`; `<bitcoin-address>[.<worker>]`. |
| Solo | Public Pool solo | `public-pool.io:3333`; `<bitcoin-address>.<worker>`. |

Plain Stratum V1 is neither encrypted nor authenticated. When a future Bitaxe
and the selected upstream support it, prefer V1-over-TLS with certificate
validation or Stratum V2. Never configure a plain-V1 backup that bypasses a
protected primary path.

## Activation gates

Before setting `mining.enabled=true`:

1. Merge and build a reviewed mining-capable artifact.
2. Install a SHA-256 miner on an isolated network/VLAN.
3. Bind/firewall the local proxy to only the allowlisted miner; never expose it
   on guest, WAN, or a broad LAN range.
4. Provide an explicit, non-secret `upstream_pool` and `pool_worker`; set the
   upstream password only through the hidden OpenBao prompt.
5. Test connectivity with credits disabled (`credit_*_per_difficulty=0`) and
   `allow_preauth_stratum=false`.
6. Record a rollback command and verify that it stops the listener and removes
   the firewall allowlist.

## eHash settlement is a separate Stratum V2 phase

Stratum V1 provides proxying and local share accounting only. It does **not**
perform eHash/Cashu settlement. That requires the `stratum_v2` backend plus a
reviewed SV2/eHash translator, CDK wallet sidecar, an eHash-capable mint,
operator custody/recovery decisions, and an authenticated SV2 pool endpoint.

The approved initial settlement policy is deliberately limited:

- maximum settlement: **1 sat**;
- maximum daily total: **10 sats**;
- maximum fee: **1 sat**;
- automatic stop at the first ambiguous/unknown outcome;
- no automatic retry after ambiguity; manual re-enable only.

When `stratum_v2` is enabled, TollGate now refuses to start unless all three
non-zero caps and `stop_on_unknown=true` are configured. It serializes those
values in the local AF_UNIX sidecar handshake without including any pool
password or mint secret. The sidecar is still responsible for enforcing the
caps before settlement and for persisting the stop state; it must be
independently reviewed and tested before any real-fund activation. These gates
are not a reason to enable the V1 proxy early.
