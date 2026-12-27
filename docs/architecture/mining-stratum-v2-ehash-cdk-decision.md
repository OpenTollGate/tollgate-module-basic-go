# Stratum V2 ehash / CDK sidecar decision

**Status:** accepted (2026-12-25). **Scope:** `stratum_v2` mining backend and
the mirrored contract for `tollgate-module-basic-rust`.

## Decision

`mining.backend="stratum_v2"` does **not** link Rust, Noise, SRI crates or CDK
into the Go binary. It connects over AF_UNIX to an external sidecar
(`stratum_v2.sidecar_socket`, default
`/var/run/tollgate-sv2-sidecar.sock`) that owns the Noise-encrypted Stratum V2
connection and an ehash-capable pool/mint; the sidecar interacts with
`cdk-walletd` on `stratum_v2.cdk_socket`.

The Go side speaks a small newline-delimited JSON protocol (version 1):

1. On connect, Go sends one `config` line:

   ```json
   {"type":"config","protocol_version":1,"ehash_mint_url":"https://…",
    "mint_keyset_id":"…","unit":"ehash","pool_noise_pubkey":"…",
    "cdk_socket":"/var/run/cdk-walletd.sock","upstream_pool":"…",
    "pool_worker":"…"}
   ```

   It never carries `pool_password` or a mint secret; those are injected into
   the sidecar from the trust root / OpenBao.
2. The sidecar emits `share` events:

   ```json
   {"type":"share","client_mac":"aa:bb:cc:dd:ee:ff","difficulty":1.0,
    "accepted":true,"ehash_token":"cashuB…","unit":"ehash"}
   ```

   `accepted` must be true and `difficulty` at least
   `stratum_v1.min_share_difficulty` for credit. `ehash_token`, when present,
   is forwarded to the optional `TokenSink` hook and counted; the sidecar
   itself redeems/mints into `cdk-walletd`.

Malformed lines and unknown event types are ignored/logged, never fatal.
The backend is opt-in and fails soft: if the socket is absent or unreachable,
the daemon logs the error and keeps the base TollGate path running.

## Ehash as payment

Ehash uses an operator-declared custom unit on an accepted mint
(`accepted_mints[].unit` and `price_unit`), which the existing merchant and
upstream payment code already prices without a whitelist (an epoch unit may be
arbitrary length). Upstream TollGates accepting the same ehash mint/unit can be
paid through the normal TIP-02 token flow when the router runs
`wallet.backend=cdk`.

## Rust implementation contract

`tollgate-module-basic-rust` mirrors the same JSON `mining` block and the same
`MiningBackend` lifecycle, with native SV2 + CDK:
`stratum_v1` fallback and `stratum_v2` using SRI/Noise and in-process CDK
minting/redemption. It must accept the same config field names/defaults so a
site can switch implementations without editing site config.
