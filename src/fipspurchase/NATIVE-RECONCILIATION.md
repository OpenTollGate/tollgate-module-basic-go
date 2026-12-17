# Native purchase attribution: adapter blocked

Status: source audit, not a deployed interoperability result. No production
`PurchaseReceiptVerifier` is implemented; credit remains fail-closed.

## Provenance and scope

Read-only source: `fr34aky/fips-exit` at commit
`ec5f394a0e43d532b1daf6feb9db27703bf535bd` (clean local checkout).
All paths and line ranges below refer to that revision, not a moving branch.
The Go baseline was `bb12a01b5abd7a2a9b7619c3625c63a575d3155c`.
No purchase, mint call, native daemon, or hardware was exercised. The source
expresses the FIPS transport trust assumption; this audit did not verify the
mesh implementation or its deployment. No captured wire fixture is claimed.

## What the actual implementation provides

| Surface | Native source | Binding and limitation |
| --- | --- | --- |
| Exit selection | `payd/client/src/lib.rs:474-526` | Normal resolution requires the IPv6 address derived from the selected npub. `--connect` accepts another address with only a warning. |
| Transport | `payd/client/src/http.rs:1-9,65-107` | Plain TCP/HTTP; relies on FIPS end-to-end authentication, not TLS or a response signature. Host is not authentication. |
| Buyer | `payd/payd/src/http.rs:369-405` | The accepted socket source address is passed as caller; `on_the_mesh` at 127-132 only checks the fd prefix. Authenticity depends on the mesh and local routing, not that prefix check. |
| Token identity | `payd/payd/src/wallet.rs:312-339,512-517` | Text whitespace and `cashu:` are removed. Internal receipt is SHA-256 of sorted compressed 33-byte proof Ys; duplicate Ys are rejected. It is not a token-text digest, signature, or portable receipt. |
| Durable deduplication | `payd/payd/src/store.rs:881-914` | Order creation checks the internal receipt and stores buyer, mint, offer, terms, target and inputs. |
| Same-token reconciliation | `payd/payd/src/orders.rs:448-462,596-607` | Receipt lookup precedes new-offer validation. Existing order must belong to caller and be paid. It returns the original purchase, regardless of the newly requested offer. New-package replay can rotate the management key. |
| Buy response | `payd/payd/src/orders.rs:957-976` | JSON fields are `order`, `paid_sat`, `fee_sat`, `added`, `again`, `package`, optional `key`. No receipt/proof commitment, buyer, exit identity or original offer field. |
| Package response | `payd/payd/src/orders.rs:960-964`; `payd/payd/src/manage.rs:157` | Buy exposes a management view to a key holder, otherwise just `package.id`. Members and current package state are not an immutable purchase record; package id is not the requested offer id. |
| Order lookup | `payd/payd/src/invoices.rs:372-386,459-481`; `payd/payd/src/http.rs:241-261` | GET `/v1/orders/{id}` is buyer-scoped, including stored Cashu orders. Returns `order`, `state`, `method`, `offer`, `bytes`, `days`, `sat`, `mint` (and `request`/`expires` while still payable); paid orders add `paid_sat`, `added`, `package.id`. Does not return the token receipt or explicit buyer/exit. |
| Timeout | `payd/client/src/lib.rs:800-828`; `payd/payd/src/orders.rs:653-662,667-709,730-743` | CLI retries the same POST, then returns WAITING if unresolved. Server work can outlive the connection and restart recovery distinguishes paid from spent elsewhere. This is stronger than NUT-07 SPENT alone. |

`again` is an exit's statement about its internal record, not authentication.
The CLI prints the received JSON (`lib.rs:831-857`), without exporting verified
peer identity, local buyer identity or a token-to-order attestation. The local
Go byte commitment only prevents changing stdin bytes during replay; it neither
computes the native receipt nor authenticates an answer.

## Verdict for the current Go seam

Native operation is **not inherently unauthenticated**: a direct client on a
trusted FIPS transport can correlate its own exact POST with that peer's reply,
then GET the returned order to check the original offer. Absence of a signature
alone is not a reason to reject such an integration.

That is not what the present `Result`/CLI seam proves. It cannot safely promote
arbitrary stdout plus SPENT into an authenticated, durable purchase binding:

- It has no enforced evidence that the peer was the selected exit (including
  refusal of off-identity `--connect`) and that the source identity was the
  configured expected buyer. Copying names into JSON would not fix this.
- The buy reply omits the original offer; a replay deliberately ignores a new
  requested offer. `package.id` and package membership cannot substitute for it.
- The authenticated order view supplies the original offer and mint, but not
  the proof-set identity. A supplied order id may identify a different paid
  purchase of the same buyer. The current seam does not retain authenticated
  request/response correlation that binds it to the durable token intent.
- If the first response is lost, the order id is unknown. The existing recovery
  is another money-moving POST with the same token, not a read-only query by
  token identity. Same-token deduplication is real, but a verifier must not
  quietly invoke a buy or rotate a package key as a verification side effect.

A dedicated trusted transport/custody integration could avoid a wire extension
by owning POST correlation, buyer identity and subsequent order lookup from the
start. That larger boundary is not supplied or validated here; a boolean
verifier over current CLI fields would only pretend to supply it. Neither this
audit nor the proposed extension proves that an exit tells the truth about
service delivery; attribution necessarily trusts the selected exit's record.

## Minimal proposed extension (not implemented or negotiated)

Prefer exposing the server's existing durable attribution, not inventing a
second payment protocol. Proposed additive capability: authenticated read-only
Cashu purchase lookup by proof-set identity for the caller. Endpoint and field
names here are design suggestions, **not existing API names**.

1. Advertise a versioned lookup capability. Absent capability means no automatic
   receipt verification through this path; preserve today's native behavior.
2. Define a public `proof_set_id` algorithm with cross-language vectors: the
   existing sorted compressed-Y hash, duplicate refusal, and explicit mint/unit
   scope. Derive Ys from the token held by trusted custody, never from an
   independently supplied list. Preserve the Go exact-byte journal commitment
   as a separate check, and persist the semantic identity before any submission.
3. Accept lookup by mint, unit and `proof_set_id` on the authenticated buyer
   connection, without token secrets or any redemption/key-rotation side effect.
   Authorize against the stored buyer; foreign records must not leak existence.
   Return unknown/pending distinctly from paid; neither authorizes credit.
4. Return a versioned immutable purchase binding: exit identity, buyer mesh
   identity, order id, mint, unit, `proof_set_id`, original offer and purchased
   terms (bytes/days/price), resulting package id, paid amount and final state.
   Return the same binding on buy success and later reconciliation. Keep mutable
   package usage and management keys outside it.
5. Authentication is mandatory, not supplied by those JSON names. A trusted
   adapter must own the FIPS connection, verify destination key/address and
   expected local source identity, disallow off-identity overrides and unsafe
   routing/proxy paths, and bind the actual lookup response to its request.
   For receipts carried across an untrusted CLI boundary instead, specify a
   canonical versioned signed envelope verified against the pinned exit key
   (including domain separation and key-rotation policy). That is an alternative,
   not a claim that the current native response is signed.
6. Persist the order/semantic-token/intent association before local credit.
   Server paid state must follow durable settlement; pending state must survive
   the redeem/grant crash boundary. On timeout/crash, lookup only; unknown is
   inconclusive, never permission to mint a new token or spend again. Persist
   local credit exactly once under semantic purchase identity so another token
   encoding or caller-chosen journal id cannot credit the same purchase twice.
   An unresolved or revoked grant requires operator reconciliation/explicit
   compensation policy, not an inferred refund or automatic second spend.

Before enabling an adapter, require producer-owned wire vectors and transport
integration tests: correct exit/buyer/token/offer opens; changing each one
individually refuses; foreign order, changed mint/unit, duplicate proof,
re-encoded token replay, off-identity connection, pending/unknown, lost first
response and restart all fail closed or converge to exactly one credit. Exercise
server death before redemption, after redemption and before durable settlement,
and client death before/after durable credit. No synthetic accepting verifier
can satisfy this acceptance gate.

## Verification scope

Run the existing README package commands and
`python3 tests/contract/check-docs-facts.py` from the repository root for the
latter. These check the existing Go gates and repository documentation facts,
not native runtime conformance or the proposed protocol. The proposal does not
change payment code or relax any refusal.
