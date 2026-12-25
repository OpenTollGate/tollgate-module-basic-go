# Mining / ehash boundary and settlement decision

**Status:** accepted (2026-12-25). **Scope:** opt-in mining tariff and ehash
settlement in `tollgate-module-basic-go` (mirrored as a shared config contract
in `tollgate-module-basic-rust`).

## Context

A router with electricity can do useful proof-of-work even when its CPU share
is economically tiny. That work can replace free onboarding handouts with a
real, bounded tariff: a client that submits accepted shares gets a throttled
session, without requiring a pre-funded Cashu wallet. Separately, ehash
(Stratum V2 share-blinded Cashu tokens) can give a router a bearer asset that
an upstream TollGate accepts through the normal TIP-02 payment path.

The existing module already has the wallet seam (`wallet.backend`: `default` /
`cdk`), schema-backed config and custom-unit pricing (`unit` on accepted
mints), but no mining, Stratum or ehash logic.

## Decision

1. Mining is a **separate, opt-in track** (`mining.enabled=false` by default)
   and never part of the MPTCP/stealth baseline. With mining off, behaviour is
   identical to today.
2. Two interchangeable backends sit behind one config switch:
   - `stratum_v1`: pure-Go proxy + local session credit (no mint, no bearer
     token);
   - `stratum_v2`: bridge to an **external** Stratum V2 / ehash translator +
     `cdk-walletd` sidecar.
   They share config/validation/lifecycle, not identical semantics: SV1 yields
   local session credit, SV2 yields wallet tokens plus optional credit.
3. The Cashu mint stays external. The repo never bundles a mint, never stores
   mint/pool secrets, and never hardcodes a site, SSID, IP or credential.
   `mining.pool_password` is a schema secret (write-only, redacted, preserved
   on blank save).
4. `gonuts` remains valid for sat-only routers; custom ehash units require
   `wallet.backend=cdk` (or native CDK in the Rust implementation). This work
   does not attempt to shrink the Rust/FFI sidecar to gonuts size.
5. Pre-auth exposure is narrow: `stratum_v1.allow_preauth_stratum` manages one
   `allow tcp port <listen_port>` NDS `users_to_router` entry; no blanket
   pre-auth internet.
6. Router CPU mining is off by default and not claimed to be profitable.
   Attached ASICs / LAN miners are the realistic hash source; the router is the
   proxy, meter and valve.

## Consequences

- A disabled or invalid mining config never blocks boot.
- Crediting reuses the merchant's normal session top-up and NDS gate opening
  (`GrantMiningCredit`), so byte/time metering and closure follow the same
  audited path as paid sessions.
- Ehash settlement inherits the existing custom-unit pricing and upstream
  payment path; operators declare the ehash mint and its unit/price.
- Hardware acceptance (PRTA) and a sidecar service recipe remain follow-up
  work; the contract and source-level tests live here.
