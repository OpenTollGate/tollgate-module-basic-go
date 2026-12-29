# Provider-funded float: explicit obligations and unverified assets

## Decision and scope

Prefer a funding path in which customer payments are received by the operator
before value is forwarded to a provider (`customer -> operator -> provider`).
This is a design direction, not an implemented wallet integration or proof of
settlement. `src/uplinkfloat` implements only numerical snapshot evaluation.
It neither receives payments nor issues claims, purchases service, or persists
state. There is no point of no return, retry or crash-recovery boundary inside
this pure package; any future money-moving integration must specify those
boundaries and durable recovery separately before implementation.

No provider-specific API access, invoice visibility, payment attribution,
SIM crediting or settlement guarantee is established here. Such claims require
verified provider contracts and integration evidence. A supplied integer or a
customer's assertion of payment is not that evidence. Network availability for
both payment and delivery must also be verified, not assumed from LAN access.

## Snapshot accounting

```text
L = explicitly supplied outstanding Liabilities
H = Holdings, current independently redeemable asset value
P = ProviderBalance, separate current provider asset value
Outstanding = L
Coverage = P + H
Required = L + Buffer
Solvent = valid arithmetic AND Coverage >= Required
```

All figures must be valued in the same economic unit. A unit label alone does
not convert prepaid service into cash at par. Asset ownership, availability,
valuation, non-overlap, and completeness of liabilities remain caller
responsibilities. Own-issued returned claims are not independent backing and
must not be counted in Holdings merely because they returned to the operator.

### Why gross issuance minus current holdings was removed

Current assets are not cumulative discharged liabilities. Moving value from
holdings to provider credit must not recreate customer debt:

| Snapshot | L | H | P | Outstanding | Coverage |
| --- | ---: | ---: | ---: | ---: | ---: |
| Before asset conversion | 40 | 60 | 0 | 40 | 60 |
| After asset conversion | 40 | 0 | 60 | 40 | 60 |
| After service redemption of 10, provider cost 8 | 30 | 0 | 52 | 30 | 52 |

These examples assume economically valid valuations and actual discharge of
the stated obligations; they do not implement transitions. Returning an own
claim in the service example does not create an asset of 10 in Holdings.

The unreleased `Issued` field is removed from Ledger and Report. Callers must
supply outstanding `Liabilities` from their obligation records; renaming gross
issuance or subtracting current holdings is not a migration. Old snapshots do
not generally contain enough information to reconstruct liabilities. The
obsolete holdings-above-issuance restriction and its sentinel are removed.
Repository Go caller search found only package tests, no production consumers.

## Numerical guarantees, not financial guarantees

`Validate` rejects uint64 overflow of coverage and required coverage with typed
errors. `Solvent` fails closed for invalid arithmetic and otherwise answers only
the numerical comparison. `TopUpNeededChecked` also checks provider addition and
the funded snapshot, rejecting unrepresentable funding. Its horizon product
saturates at MaxUint64: funding meets snapshot coverage and the pre-spend
provider horizon simultaneously, not solvency after spending the horizon.
The deprecated unchecked top-up method does not provide these validation guarantees.

Reports are unverified snapshots that may undercount or overcount. A local proof
could already have been spent elsewhere. `LowerBound` is retained as a deprecated
compatibility field, always false: false means not established, not proven
overcount. `Observed` says only that a comparison number was supplied; `Drift`
is local Holdings minus that number, saturated at the int64 bounds. Equality,
negative drift and positive drift establish neither live backing nor provider
availability. No report claims a reconciled balance or real-world solvency.

Future live-backing claims require an explicit evidence, trust, valuation and
freshness contract for all assets and liabilities. No such machinery is added
by this decision.
