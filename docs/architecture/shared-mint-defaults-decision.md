# Shared Mint Defaults Across TollGate and fips-exit

## Status: Proposed (2026-12-07)

## The problem this decides

A router that sells access must accept a token minted somewhere, and a phone or
container exit must accept a token minted somewhere. Today those two answers are
reached independently:

- **Go TollGate** compiles in seven production mints (`defaultProductionMints()`,
  `src/config_manager/config_manager_config.go`). A test mint is injected only on
  a dev build, fenced by `config_manager_production_mints_test.go`.
- **fips-exit** compiles in no mints at all. `payd/payd/src/config.rs` declares
  `mints: Vec<String>` with no default; the operator names them, `terms` publishes
  them, and an optional `wallet_cap` (default 500 000 sat) stops selling at a
  mint once that balance is reached.

So an operator running both ends can end up with a router that accepts mints its
upstream exit does not, or the reverse, and the purchase fails at the last step
with no explanation the customer can act on.

This document proposes one shared default list, and states exactly what is and is
not being agreed.

## Decision

**Adopt one shared default mint list, published as a versioned artifact that both
projects consume, and ship it as the default in both.**

The list is data, not policy: a canonical JSON document with a revision number,
checked into this repository and consumed by the exit through a pinned reference.
Neither implementation hardcodes the URLs a second time.

### The list

The initial revision is the seven mints Go TollGate already ships. Nothing new is
being introduced or endorsed; the change is that one list becomes the single
source instead of one compiled table plus an empty default:

| Mint | Notes |
|---|---|
| `https://mint.coinos.io` | already in `defaultProductionMints()` |
| `https://mint.minibits.cash/Bitcoin` | " |
| `https://mint.lnserver.com` | " |
| `https://mint.macadamia.cash` | " |
| `https://mint.westernbtc.com` | " |
| `https://kashu.me` | " |
| `https://mint.cubabitcoin.org` | " |

`https://testnut.cashu.exchange` stays out of the production artifact. It remains
available through the existing dev-build injection on the TollGate side, and on
the exit side through explicit operator configuration.

## What "shared" has to mean mechanically

A shared list that the two ends canonicalise differently is worse than no list,
because the failure is silent. Two normalisations disagree today:

| | fips-exit `mint::name` | TollGate `canonicalMint` / `normalizeMintURL` |
|---|---|---|
| scheme | forced to `https` unless the host is local | preserved, lowercased |
| default port | **kept as written** | **stripped** (`:443`, `:80`) |
| trailing slash | dropped | dropped |

`https://mint.example:443` and `https://mint.example` are one mint. Until now the
exit would hold two `Mint` objects and the router would hold one — the same class
of defect that cost real money in #375 and #480, where two spellings of one mint
created two keyset and counter copies.

**Therefore, in the same piece of work as the shared list:**

1. The shared artifact stores every URL already in canonical form, so no consumer
   has to guess.
2. A contract test asserts that both canonicalisers produce identical output for
   every entry in the artifact plus a table of adversarial spellings (default
   ports, mixed case, trailing slashes, `%2F` in a path).
3. A consumer that fails to canonicalise a list entry to the stored form refuses
   the entry loudly rather than quietly keeping two.

## What happens when the ends still do not meet

A shared default list makes the *common* case work. It does not make every pairing
work, because the exit's list is still ultimately the operator's:

- The exit publishes `terms.mints`, which is authoritative for that exit.
- The router intersects that with its accepted list, canonically, and **refuses the
  purchase when the intersection is empty** — which `fipspurchase.Preflight` already
  does.
- The shared list only changes which mints are in the accepted set by default; it
  never overrides what an exit actually advertises.

That ordering matters and should not be reordered later for convenience: the
advertised terms win, the default list supplies the starting set.

## Consequences to state plainly

- **This is an endorsement.** Shipping a list means every operator who never opens
  the config is trusting seven custodians by default. That was already true on the
  TollGate side; adopting it on the exit side makes it true there too. Operators
  who care must override it, and the docs must say so in one sentence rather than a
  paragraph.
- **A mint on the list can still vanish.** The shared default is not a liveness
  guarantee; a dead mint in the list means a purchase that fails at the first step.
  The intersection-and-refuse path already handles it, and a low-balance alarm
  should never be turned into a sales gate.
- **Bootstrap is unaffected.** The zero-float first purchase forwards the
  customer's whole token and needs no funded wallet, so the list cannot become a
  prerequisite for the router holding a balance.
- **Rollback is a revision bump.** Because the list is a versioned artifact rather
  than a compiled constant, removing a mint is a data change both ends can take
  without a code release.

## Alternatives considered

**No shared list (the previous recommendation).** Correct that the exit's list is
operator-chosen, and correct that runtime intersection is the only real meeting
point. Rejected because it leaves the default sets disagreeing, and a customer
discovering that at checkout is a worse failure than an operator discovering it in
the docs.

**Empty default plus an example file.** Honest, but it makes every fresh install
sale-less until configured, which is a worse first-run experience than a list of
seven that the operator can replace.

**Per-operator negotiation at runtime only.** Requires the exit to be reachable
before the router can decide what it accepts, which breaks the offline and
first-boot paths.

## Open questions this document does not answer

- **Whether the exit project accepts any default at all.** This is fr34aky's
  decision, not ours. Its current empty default is deliberate, and the proposal
  here needs his agreement to become real on that side. Until then this record
  describes one end of a shared contract.
- **Where the artifact lives.** This repository is the obvious host because it
  already owns the config schema, but a shared artifact used by two projects may
  belong in neither — possibly `OpenTollGate/tollgate` alongside the wire
  protocol. Not decided here.
- **Who may change a revision.** A list of custodians with no revision owner is
  how a default becomes accidental policy. Needs an owner and a review rule before
  the second revision exists.
- **Whether the exit should also pin `wallet_cap` defaults per mint.** Related but
  separate: today `wallet_cap` is one number, not one per mint.
