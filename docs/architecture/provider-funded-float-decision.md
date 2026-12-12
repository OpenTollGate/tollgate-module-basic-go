# Provider-funded float: where the money comes from

A customer with no ecash pays the **provider's** invoice and gets ecash issued
here. This note works out whether that is sound, and it decides the shape of
the funding path.

**Decision.** Customer payments run through **our** wallet
(`customer → us → provider`), never through the provider's invoice tree. The
position is then evaluated by `src/uplinkfloat`, which reports a **lower bound**
on coverage and the drift against an external observation, and never claims a
reconciled balance.

## Observation: the customer's payment is not ours to see

silent.link's public API (`/api/v1/order/{token}/topup` → invoice, then
`/api/v1/invoice`) exposes an invoice and its status **only to the holder of
that order's token**. The gateway in front of it is BTCPay, and BTCPay's
Lightning rail is one node's invoices.

Two things follow, and both matter:

1. **The router cannot learn what the customer paid.** There is no endpoint we
   are entitled to call that says "this invoice was settled" for an invoice we
   did not create.
2. **A customer-paid invoice does not raise our SIM balance.** It raises the
   *provider's* balance for *our* SIM only if the invoice was created against
   our IMSI — and even then, that is a top-up *we* ordered.

So "customer pays the provider's invoice, we mint them ecash, we top up the
SIM" is broken in a specific way: **we would be issuing credit against money
we never received, and we would still have to pay for the top-up ourselves.**

## What the payment does buy

One thing, and it is genuinely worth having: **proof the customer has money and
a working Lightning wallet.** A paid invoice is a settled payment. That is a
sybil filter, a fraud signal, and — for a customer who arrived with nothing —
a way to *demonstrate* solvency.

It is not, however, a way to acquire the value.

## The construction that is sound

Run the customer's payment **through our wallet**, not the provider's:

```
customer --BOLT11--> our node --BOLT11--> silent.link top-up
        (we receive)          (we pay, for our IMSI)
```

Then the position keeps this shape:

```
I  (issued to customers)   R  (operator wallet holdings)
P  (provider balance)      O  (outstanding) = I - R
C  (coverage) = P + R                 C >= O + Buffer  to be solvent
```

and the ledger reconciles from our own books, with no dependence on being able
to read a third party's invoice. `src/uplinkfloat` is that arithmetic: it
evaluates a snapshot, it does not fetch one.

## Is it still useful without internet?

Yes — and this is the part worth keeping. The customer is on the **LAN**, not
the internet. They can:

- reach the captive portal,
- pay a BOLT11 invoice **we** mint (it needs their phone's LN wallet, which may
  be on mobile data — that is fine and normal),
- receive ecash in the portal, spend it in the portal.

The router's WAN leg is ours and stays online. Being offline was never the
customer's problem; it was the *router's*, and the router is the party that
has internet by definition of selling it.

## Consequences for the implementation

Build **the funding path**, not the pass-through:

1. A BOLT11 invoice **the router** mints, denominated in the same unit the
   portal sells.
2. On settlement, mint ecash to the customer's key — not to the router.
3. Then hand that ecash straight into an ordinary session purchase, so the
   customer never has to hold a token.

This is sound, self-contained, testable without the provider, and it does not
need any silent.link integration at all. The provider coupling is the *next*
step: paying the top-up from our own balance.

## The residual honesty problem

`R` is unobservable: Cashu proofs on this host's filesystem versus the mint's
record. `src/uplinkfloat` therefore reports a **lower bound** (`I + R` is at
least what we can count) plus the drift against any external observation, and
never a claimed "reconciled" state. A local count that is *long* against the
mint's record is reported as an overcount — `Report.LowerBound` clears — rather
than folded into a balance. The ledger tells you when to top up; it cannot tell
you the mint is honest.
