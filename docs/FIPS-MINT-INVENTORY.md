# Mint inventory and reserve policy — measured 2026-12-02

Every claim below cites the file it came from. Nothing here is a recommendation
that has been agreed with another maintainer, and nothing is a shipped default in
this repository.

## What each implementation actually accepts by default

### Go TollGate — `config_manager.defaultProductionMints()`

`src/config_manager/config_manager_config.go`, read directly:

```
https://mint.coinos.io
https://mint.minibits.cash/Bitcoin
https://mint.lnserver.com
https://mint.macadamia.cash
https://mint.westernbtc.com
https://kashu.me
https://mint.cubabitcoin.org
```

`defaultTestMint()` supplies `https://testnut.cashu.exchange` **only** on a dev
build (`IsDevBuild()`), and `config_manager_production_mints_test.go` fails the
build if a test mint reaches a production default list. So the Go default list is
seven real mints, and the test mint is injected rather than listed.

### fips-exit — no default list at all

`payd/payd/src/config.rs` declares `pub mints: Vec<String>` with **no default**:

- the operator names the mints the exit sells for;
- `terms` publishes exactly that list as `mints`;
- an operator may also set `wallet_cap` (default `DEFAULT_WALLET_CAP =
  500_000` sat) — "from there on nothing is sold at that mint";
- `channel_mints` is a separate list, empty by default, for mints where the
  operator takes a payment channel.

So there is no overlap to measure *in source*: the exit's accepted set is whatever
its operator configured. Overlap is a **deployment** fact, and it can only be
measured by reading each live exit's `terms`.

### fips2go — 18 source hits for `mint`, no inventory taken

Not inventoried here. Reading its defaults would require the same care as above,
and it is a phone buyer's list, not a seller's acceptance rule.

## Canonicalisation mismatch worth recording

Two normalisations disagree, and a shared contract must not paper over that:

| | fips-exit `mint::name` | this repo's `canonicalMint` |
|---|---|---|
| scheme | forced to `https` unless the host is local | preserved |
| trailing path | kept, trailing slash dropped | kept, trailing slash dropped |
| default port | kept as written | **stripped** (`:443`, `:80`) |
| local hosts | `http://127.0.0.1:3338`, `[::1]`, `localhost` allowed over http | not special-cased |

The `:443` difference is the one that bites: `https://mint.example:443` and
`https://mint.example` are one mint, and fips-exit would treat them as two
`Mint` objects while the Go side would treat them as the same. That is the same
class of bug as #375/#480 (two spellings of one mint creating two keyset copies),
so the shared contract should say: strip a scheme's default port.

## What "substantial overlap" can honestly mean today

Not "the same list". The exit's list is operator-chosen; the router's list is a
compiled default. Overlap can only be established per pairing, at runtime:

1. read the exit's `terms.mints` (the exit already publishes it);
2. intersect with the router's accepted list, canonically;
3. refuse the purchase when the intersection is empty — which is what
   `Preflight` does now, and the reason its mint check exists.

Agreement with other maintainers on a *shared* default list is a separate,
human decision. This document is the input to that decision, not the decision.

## Reserve policy

- **Bootstrap needs no reserve.** The zero-float case forwards the customer's
  first whole token. If the router must first hold a balance at a mint, the
  bootstrap does not exist. So a funded wallet cannot be a prerequisite.
- **Optional pre-funding** is a convenience for repeat purchases: it avoids a
  first-purchase latency and lets the router top up while the path is up.
- **Low-budget alarms** are an output, never a gate. An alarm that stops sales
  would turn a monitoring signal into an outage.
- **A wallet cap is the exit's own protection** (`DEFAULT_WALLET_CAP`), not the
  router's. The router's equivalent is the per-customer and per-session limit,
  which is not implemented here.

## Not implemented

Nothing in this repository enforces any of the above except the runtime mint
intersection in `fipspurchase.Preflight`. There is no shared default list, no
reserve accounting, no alarm, and no measurement of any live exit's terms.
