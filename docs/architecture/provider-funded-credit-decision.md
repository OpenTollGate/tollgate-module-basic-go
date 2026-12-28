# Provider-funded credit: the upstream bill is the cashier

**Status:** Proposed (2026-12-13). The drafting account may not accept its own
proposal; acceptance is a maintainer action.

**Scope:** Go runtime only (`src/providercredit`, `src/provider_invoice.go`,
`src/merchant`'s `GrantAllotment` seam, `provider_topup` config). No portal
change, no routing change, no firmware change.

**Related:** [`payment-backend-disclosure-decision.md`](payment-backend-disclosure-decision.md)
(disclosure contract this record must satisfy),
[`incremental-topup-watermark-decision.md`](incremental-topup-watermark-decision.md)
(the watermark `GrantAllotment` feeds),
[`bearer-instrument-port.md`](bearer-instrument-port.md) (what an authority must
be able to answer), and the open proposal
[`guest-supplied paid uplinks`](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1301)
(the mirror case: a guest *selling* an uplink).

---

## 1. The problem

A router whose own uplink is metered — a prepaid cellular line, for instance —
faces a bootstrap problem that a Cashu-only gate cannot solve:

- The customer has no ecash and no way to get any (no internet).
- The router's uplink balance is zero, so it cannot be spent on that customer
  and is not the thing being sold anyway: what is being sold is *the next
  increment of the upstream balance*.
- Somebody must pay the upstream provider. The only question is **who, and
  through which channel**.

TollGate already solves the same shape one layer up. `POST /ln-invoice` lets a
customer with no ecash pay a Lightning invoice; the router polls until the mint
recognises the payment, then grants. That is a *quote, surface, poll, grant*
machine. This record is that machine with **the quote provider swapped** from a
Cashu mint to the upstream provider's own payment processor.

Nothing about the access path changes. Nothing about ecash changes. There is no
second mint, no shared keyset, and no attempt to make the mint issue against
something other than its own backing.

## 2. Who has internet — the only question that matters

Three topologies, and only two of them admit a solution.

| # | Who has internet | What happens | Supported |
|---|---|---|---|
| 1 | **Router** (uplink funded) | Ordinary TollGate: the customer pays ecash, the router verifies via the mint, the gate opens. | Already shipped |
| 2 | **Customer's device** | Customer pays the provider's own BOLT11 invoice from their phone. The router polls the provider's *public* invoice status and its balance, and grants when the balance has risen. | **This record** |
| 3 | **Nobody** | No party can move value. The router cannot conjure megabytes. | Impossible, by construction |

Topology 3 is stated explicitly because it is the tempting one: "can the router
be topped up while offline?" No. Value has to enter the system through some
online party, and the only candidate in topology 3 is the router itself, whose
only channel to the provider is HTTPS.

The consequence for the fully-offline product is in §7, and it is *not*
this feature.

## 3. What the customer experiences

1. Captive portal offers "pay for data" with the provider's price.
2. Router asks the provider for an invoice for that amount and shows the BOLT11.
3. Customer pays it with any Lightning wallet, on their own connection.
4. Router polls: invoice `Settled` → then re-reads the provider balance until
   the delta covers the amount → then grants the corresponding allotment.
5. Portal shows access granted.

The customer never needs a provider account, never sees the provider's
credentials, and never has to trust the router with a payment it cannot verify:
the invoice is the provider's own, so the money goes to the provider directly.

## 4. Settlement is not credit — the two-event rule

This is the single most important rule in the implementation, and it is the
same lesson this repo already paid for on the mint side: **a payment being
recognised is not the same event as the credit landing.**

The state machine therefore requires *both*:

- provider invoice status ∈ {`Settled`, `Confirmed`}, **and**
- `balance_now − balance_before ≥ amount_paid`, measured in integer micro-USD
  against a baseline read **before** the invoice was created.

If the first holds and the second does not, the purchase moves to
`credit_pending` and grants nothing. It polls again. It never grants on status
alone, and it never treats an unknown status string as success — an
unrecognised state is normalised to *not paid*, because the failure mode of
guessing wrong is free internet.

`credit_pending` is a *paid* record. It is therefore never rewritten to
`expired` as though no money had arrived. After `credit_wait_seconds` it becomes
`grant_failed` with reason `credit_unresolved`: terminal, surfaced as an
operator action with the invoice id, and never retried automatically because the
grant is additive.

## 5. Exactly-once granting (the fund-safety contract)

Per `AGENTS.md`, this is a distributed state machine and must state its point
of no return, its durable state, its recovery behaviour and its compensation.

| Question | Answer |
|---|---|
| **Point of no return** | The provider accepting a payment. Nothing the router does can undo it. |
| **Durable before that** | The purchase record — invoice id, amount, MAC, balance baseline — written and fsynced-by-rename before the invoice is shown. |
| **Durable before the grant** | The record is advanced to `granting` **before** `GrantAllotment` is called. |
| **Crash between those two** | A recovered `granting` record is reconciled to `grant_failed` / `unresolved_grant` and grants **zero** times. It is never retried, because `AddAllotment` is additive and a retry is a free session. |
| **Crash after the grant** | Record is `granted`; further polls are no-ops that return the recorded allotment. |
| **Provider paid, credit never lands** | `credit_pending` waits `credit_wait_seconds`, then becomes `grant_failed` / `credit_unresolved` with an operator action and the invoice id quoted. It is not expired, deleted, or re-granted. |
| **Invoice expired** | Record retained for audit; a new invoice is permitted. A record already known to be paid cannot become `expired`. |
| **Duplicate submission** | Single-flight: while a record is `created` or `credit_pending`, a second `RequestInvoice` is refused with `provider-invoice-open`. |
| **Owner abandoned an unpaid invoice** | Expiry is durable in `expires_at`. After expiry plus a two-minute reconciliation grace, the next request or poll reads provider status and balance before releasing the slot. Provider failure or an unknown status leaves the record open rather than guessing. |
| **Owner abandoned a paid invoice** | `credit_wait_seconds` is independent of the invoice's provider expiry. A later request reconciles it, grants the recorded MAC only if both payment events hold, or surfaces `credit_unresolved`. |

The HTTP client remains the poller; there is no hidden background goroutine.
`poll_interval_seconds` is returned as the `Retry-After` header and JSON
`retry_after` value for an open invoice and retryable provider failure. The two
timing knobs are also live configuration: every HTTP operation passes one
`provider_topup` snapshot into the Manager under its operation lock, so bounds,
price, provider endpoints and timing cannot come from different config
versions. Provider-facing edits rebuild the wire client. Moving `state_file` is
refused until restart rather than splitting payment history across journals.

### 5.1 Retention is archival, never eviction of an obligation

The active snapshot stays bounded at 512 records. On reaching that bound, the
oldest `granted` and `expired` records are written to a new immutable,
individually bounded archive segment and fsynced **before** they are removed
from the active snapshot. A crash can leave a record in both places, never in
neither. Archive segments are not given a second total record ceiling; physical
storage exhaustion fails closed rather than deleting history.

`created`, `credit_pending`, `granting` and `grant_failed` (including
`credit_unresolved`) records are never archived or evicted to make room for a
sale. If all 512 active records carry one of those obligations, creation still
refuses and requires operator reconciliation. That is intentional fail-closed
behaviour, not routine terminal-history growth.

Archiving does not weaken exactly-once semantics. A durable archive ID index is
rebuilt on open, archived records remain readable through `Store.Get`, and
`Create` refuses an invoice ID found in either active or archived history. A
provider cannot cause a second additive grant by reusing an old granted ID after
it leaves the active snapshot.

The `GrantAllotment` seam is deliberately the *same* post-confirmation path a
Cashu or Lightning purchase takes — `grantSessionAccess`, which adds to the
paid-through watermark and opens the gate, rolling the allotment back if the
gate fails. No second granting implementation exists.

## 6. Disclosure

Per the disclosure decision, the two halves are stated plainly rather than
blurred:

- **The provider sees** the line's balance, the amount paid, and whatever
  network metadata a cellular carrier inevitably sees. It does not learn which
  customer received which allotment.
- **The router sees** the payment event and keeps the invoice↔session mapping.
  It holds a per-line bearer credential for the provider's API, which is a
  custody risk and is why it lives in a file outside the config, is never
  logged, and is redacted from every error path.
- **The customer's device** makes an ordinary Lightning payment. The invoice
  memo carries no MAC, no session id and no portal URL.

This is not anonymous. It is *linkable only where the parties already are*: the
provider sees money, the router sees sessions, and the correlation between them
lives in exactly one place — the router's own records — where the operator can
state a retention policy for it.

## 7. The offline case — explicitly out of scope, and why

A router with **no uplink at all** cannot observe provider credit, so this
mechanism cannot serve it. In that topology the customer must arrive already
holding something the router can verify **without any network** — a bearer
instrument.

The candidate is a **per-router, single-use, signed voucher**: one issuer key,
a signature over `{router_id, MB, expiry, nonce}`, verified from a pinned
public key in a few dozen lines, with a durable nonce ledger on the router.

What must **not** be re-proposed, because it fails arithmetic rather than
policy: *two mints sharing one keyset, one that only mints and one that only
melts.* Cashu's spend state is scoped to **the mint that signed the proof**
(NUT-07: SPENT means "in the list of spent secrets *of the mint*"). A local
spent set on a router therefore means "this device has not seen it", not "it is
unspent". With N routers sharing one keyset the same proof is worth N×, and the
loss is unbounded on a *single* router too, because offline redemption never
marks the proof spent at the cashier — so it can be redeemed at the router and
then swapped at the cashier for fresh proofs, repeatedly.

Two further constraints if anyone does pursue offline Cashu later:

- Offline verification needs **public keysets only** (NUT-12 DLEQ). A router
  holding the mint's private keys can mint unlimited megabytes; physical
  compromise becomes insolvency.
- The offline keyset must be **swap-refused at the cashier**, not merely
  unadvertised — otherwise the round trip above is free. CDK has no
  per-keyset swap switch (NUT-04/05 have `disabled`, NUT-03 has no such field),
  so this needs an edge policy, not a config flag.
- And the combination "mint, but never swap and never melt" makes spend state
  vacuous: if nothing is ever marked spent, even an *online* checkstate answers
  UNSPENT forever.

## 8. Accounting: the invariant, and the wire it is missing

An operator needs to decide *how much upstream balance to carry*. With a mint
issuing megabytes and a router redeeming them, the quantity that can be
computed locally without asking the mint is:

```
owed_mb      = issued_mb − redeemed_reported_to_mint_mb − expired_mb
topup_target = owed_mb − provider_balance_mb            (clamp at 0)
```

Top up when `topup_target > 0`. Two honesty conditions belong with it:

- **`issued_mb` is trustworthy** only because the mint is the sole issuer. A
  second issuer, or a shared keyset, breaks the term silently.
- **`redeemed_mb` is trustworthy only if the router reports redemptions
  upstream.** It does not yet. Without that wire the mint's notion of
  "outstanding" never decreases, `owed_mb` grows monotonically, and the operator
  tops up forever against megabytes consumed months ago. Reporting must be
  batched, idempotent and authenticated — the design is not in this PR.

The corresponding statement about **keyset expiry**, which operators will
otherwise discover the hard way: expiring a keyset does not *resolve* a
liability, it **confiscates** it. That may be a legitimate product decision
(gift-card breakage), but it must be printed on the portal, and any intent to
honour old ecash requires renewal *before* `final_expiry`, which reintroduces an
online round trip.

## 9. Non-goals

- No second mint, no shared keysets, no "mint-only" or "melt-only" halves.
- No offline redemption (see §7 — different mechanism, different record).
- No fiat pricing engine: the operator configures one price per megabyte in
  integer micro-USD, and it is the only price the endpoint will quote.
- No refund path from the router. The router never holds the customer's money in
  this flow; refunds are a provider-side matter between the customer and the
  provider, with the router able to quote the invoice id.
- No default price. An enabled configuration without an explicit price fails
  validation rather than silently pricing at 1 micro-USD per megabyte.
