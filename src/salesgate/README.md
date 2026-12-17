# salesgate — the enforcement that a notice is not

Status: experimental. Nothing constructs a `Gate` in production code yet.

## What it enforces

A policy decision becomes three independent effects, in this order:

1. **The payment path is closed** (`RefuseSale`) — because a purchase endpoint that
   is still open takes money during the time an advert withdrawal takes to
   propagate.
2. **The advert is withdrawn** (`Withdraw`) — a lingering listing is a nuisance; a
   lingering purchase endpoint is a loss.
3. **The customer is told** (`Notify`) — last, and its failure changes nothing.

On the selling side the order inverts, for the same reason: `AcceptSale` must succeed
before `Publish`, so the router never advertises a sale it cannot complete.

## The rule this package exists for

**A customer notice is an output, never the mechanism.** `TestNoticeFailureCannotKeepTheShopOpen`
delivers a notice to a sink that always fails and requires the sale to still be
refused and the advert still withdrawn. If that test ever passes with `Sell=true`,
a notice has quietly become enforcement.

Two consequences are enforced structurally rather than by comment:

- A **panicking** notice sink is recovered and reported (`NoticesPanicked`), because
  the surfaces are already closed by then and a crash would replace a controlled
  refusal with a process death in an unknown state.
- A **panicking or erroring policy** is converted to `Sell=false`, and only an
  explicit `Sell=true` opens the path. `TestPolicyThatCannotAnswerDoesNotPermitASale`
  asserts the reason names the recovery branch specifically, so a "safe" zero value
  cannot stand in for it.

## Hysteresis is the seller's, not the spec's

`Tracker` starts **closed** (nothing has been proven) and is asymmetric by design:
one bad sample closes, several good ones reopen. `CloseAfter < 1` is clamped to 1 —
there is no configuration that ignores a bad sample — and a test asserts that clamp.

Keeping this out of the policy is deliberate: a shared spec should not have to agree
on how many bad samples in a row close a shop.

## What IS wired

- `FromUplink` adapts `uplink.Policy` to this package's `Policy`. It is the only
  place that knows both shapes, and it has no branch that turns an error into
  permission.
- `SwitchPayments` is a real payment gate a handler can ask:
  `AcceptToken()` returns `ErrPurchaseRefused` when closed. **The zero value is
  closed**, so a process that dies before its first evaluation refuses purchases
  rather than serving them because nobody said no yet. A restart does not inherit an
  open gate.
- `StaticAdvertiser` records the listing state instead of publishing it. It reaches
  no relay.

- `RelayAdvertiser` publishes the offer and **withdraws it with a NIP-09 kind-5
  deletion** naming the published event. Stopping to publish is not withdrawal: a
  listing already on a relay stays readable until something deletes or replaces it,
  so a seller that only stops publishing keeps being found while it is closed.
  - A publish counts as listed only if **at least one relay accepted** it; otherwise
    no id is recorded, and a later withdrawal will not fabricate a deletion for an
    event nobody holds.
  - A **refused deletion keeps the listing id**, so a retry is possible. Reporting a
    withdrawn-looking seller that is still findable is the exact state this seam
    exists to avoid.

## What is not implemented

- `PoolPublisher` is a real publisher over `nostr.SimplePool`, and it counts a relay
  only when that relay **said OK**. The drain is the point: this repository already
  learned that ignoring `PublishMany`'s results turns total failure into an
  "announced N/N" success log (`cmd/tollgate-cvm/announce.go`, the #971 E2E). A
  mutation that counts attempts instead of acceptances fails the test.
- `PoolLister` reads back which relays serve an event id, because a kind-5 deletion is
  a request and relays honour them inconsistently.

- `Build` connects a merchant to the chain: the advertisement builder, the relay
  list, the signing key, a policy and a pool. It **asks the merchant for its
  advertisement on every publish** rather than capturing one string, because the
  advertised mint set changes as mints go unhealthy. A test drives a full
  close/reopen cycle to prove it; capturing at construction time fails it.
- `Unwired` enumerates what still has no call site, so a startup log cannot imply a
  gate is protecting something it is not.

## What is not implemented

- **The chain is installed at boot, but off by default.** `src/salegate_start.go`
  wires `Build`, the merchant's advertisement and its signing identity, and
  `merchant.InstallSaleGate`. It does nothing unless `sale_gate_enforce` is on; when
  that flag is on, an unbuildable gate aborts the boot instead of serving ungated.
  A mutation that swallows that error fails the test.
- **No loop drives `Gate.Evaluate`.** The merchant asks the gate on every purchase, so
  the answer is current at the moment of the sale; nothing closes the shop during a
  quiet period, because there is nothing to close — no sale is in flight.
- **No settlement authority.** `startSaleGate` installs an entitlement check that
  denies every entitled sale, because no real adapter exists. With the flag on, a
  router therefore refuses every purchase: honest, and not yet useful.
- **Whether a real relay actually honours the deletion is not tested.** The witness
  relay records the deletion; it does not implement NIP-09 removal semantics.
- `Loop` re-asks the policy on a ticker; it does not itself own freshness, and
  nothing here proves the process is running at all.
- No notice text, no customer-facing copy, no delivery channel.
- Nothing has been exercised on a router.

The tests are about the gate's decisions and its ordering. They are not evidence
that a router stops selling.
