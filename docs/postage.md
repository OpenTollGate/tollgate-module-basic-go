# Postage: paying a transporter on delivery

Status: prototype, unmerged. Unit tests only — nothing here has run against a
mint or a router.

## The problem

A payload travels sender → transporter → recipient. Two things must hold:

1. the recipient can read the payload only if the transporter was paid, and
2. the transporter is paid only if it delivered.

This document says exactly how much of that is achievable, why the rest is not,
and what the wire format is.

## What is achievable, and what is not

**Key-on-payment is achievable. Bytes-on-payment is not.**

The second half is not a missing primitive. NUT-14 locks value against a
preimage, and the mint enforces the preimage — but the mint only ever verifies a
spend, never that a packet moved. NUT-11 signatures cover `Proof.secret`, and
`SIG_ALL` widens that to every input and output of a swap; neither covers an
arbitrary message, so a "receipt" cannot be enforced by a mint.

The structural reason is stronger than "the primitive is missing". Herlihy's
atomicity result for cross-chain swaps holds atomicity if and only if the graph
of obligations is strongly connected — **in a model where every transfer is
recorded on some ledger**. A ciphertext handed to a recipient is not recorded on
a ledger and cannot be. So the transfer that atomicity needs simply does not
exist for bytes, while it does exist for a key.

The honest statement, therefore:

> The transporter is paid only by revealing the delivery key, and the recipient
> can read the payload only once that key exists.

That is *not* atomicity, and it is not symmetric. It is narrower, available
today, and strictly better than a prepaid increment for the recipient.

### The impossibility result, with its conditions

"Fair exchange is impossible without a trusted third party" is a theorem about a
specific model, and stating it without the model is misleading. Pagnia and
Gärtner: *"There exists no asynchronous strong fair exchange protocol tolerant
against misbehaving nodes"* — asynchronous message passing, participants that
may stop, **strong** fairness decided inside the protocol, no trusted component.
Their reduction is to consensus, which FLP already forbids; they note themselves
that *"weakening any of the requirements will probably result in a solvability
of the problem"*.

This design escapes one premise rather than beating the theorem: it does not
claim strong fairness. It claims a bounded loss with an ordering. Gradual
release does not rescue strong fairness either — for an all-or-nothing item
there is a last bit after which the party that stops has full advantage.

## The construction

Two layers, because a published key must not publish a plaintext.

```
payload --[inner: sealed to recipient's key]--> inner
inner   --[outer: sealed under delivery key k]--> envelope
SHA256(k) = the hashlock in the NUT-14 Secret.data
```

The inner layer is sealed from a per-message ephemeral key to the recipient's
long-term key, so only the recipient can ever read it and the ciphertext is not
linkable by inspection. The outer layer is sealed under `k`.

When the transporter claims, `k` is deposited in the mint's spent-proof record.
NUT-14 says the preimage *"can be retrieved using NUT-07"*, and NUT-07's
`witness` field is *"the serialized witness data that was used to spend the
Proof"*. Both reference mints fill it on the `SPENT` branch only. So the claim
publishes `k` **to parties who hold the lock's secret** — the payer and the
payee — not to the world. `Y = hash_to_curve(secret)` is the query key, so a
stranger who never saw the lock cannot ask about it.

### The ordering

```
sender                      transporter                    recipient
  | inner = AEAD(P) to R                                    |
  | k, h = SHA256(k)                                       |
  | outer = AEAD(inner, k)                                 |
  | manifest = sign(h, SHA256(outer), Y, price, ...)       |
  | lock = HTLC(ecash, {pubkeys: T, refund: R, locktime})  |
  |                                                        |
  |---- manifest (preamble or relay) --------------------->|  verify sig,
  |                                                        |  check hash
  |---- outer, lock --------------------->|                |
  |                                      |--- outer ----->|  has ciphertext
  |   claim: spend lock with k           |                |
  |<-------------------------------------|                |
  |   witness recorded → k retrievable   |--- k --------->|  decrypt now
  |                                                         | SHA256(k)==h
```

Three things about this ordering are load-bearing.

- **The recipient funds the lock, not the sender.** The payer and the beneficiary
  are the same party, which is what dissolves the two-party impossibility: the
  recipient has verified the sender's signature before its money is committed,
  so "the payer already knew the key" is no longer fatal.
- **The manifest must reach the recipient out of band** — in the payment preamble,
  or on a relay addressed to its npub. If it travels with the payload, the
  transporter suppresses it and the recipient has nothing to check and nothing to
  poll.
- **The transporter also relays `k` directly.** Then NUT-07 is verification, not
  availability, and the recipient does not wait a mint round-trip to read.

## What it stops, and what it does not

| Cheat | Outcome | Bounded by |
|---|---|---|
| Claims without forwarding | Spend is public to the parties; recipient holds a key and no ciphertext | One payload's fee, per sender |
| Reveals `k` before forwarding | Recipient can decrypt the instant bytes arrive, but has nothing until they do | Nothing lost |
| Forwards garbage | Caught at the manifest's payload hash | One payload's fee |
| Replays an old payload | `binding` and `payload_hash` reject it | Nothing lost |
| Forwards, relays `k`, never claims | Recipient reads the payload; funder refunds at `locktime`; provider unpaid | Provider: one payload of transit |
| Withholds the claim until `locktime` | The lock refunds and `k` stays inside it — the recipient holds ciphertext it can never read | **Delivery is lost** |
| Mint lacks NUT-14 | Refused before a lock is built | Nothing, if the gate runs |

**The lost-delivery row is the price.** A provider that delivers and then walks
away leaves the recipient with undecryptable bytes and nobody at fault under the
protocol: the refund protects the funder's money and destroys the delivery. That
is inherent to putting the key inside the lock rather than in the sender's hand,
and it is the right trade — the alternative was a sender that could withhold at
will.

**The aggregate ceiling is reputation, not protocol.** The per-cheat bound is one
payload per sender. A provider that cheats ten senders once each has taken ten
payloads and the protocol has no opinion about it.

## The x-only gap

A FIPS node identity is a Nostr secp256k1 keypair, x-only, shown as an `npub`;
there is no HD derivation, the nsec *is* the secret. An npub cannot be used as a
NUT-11 lock key: the lock needs the **33-byte compressed** form because the spend
condition must know the parity bit, and a reference mint rejects an x-only lock
as a malformed compressed key.

Accepting a 33-byte key on trust is a hole, not a convenience: a sender that
embedded a key it controls would build a lock the transporter can never spend,
let the payload be carried, and then take the refund. So the compressed key must
arrive with a Schnorr signature over a message binding both forms —
`AttestCompressedKey` / `VerifyCompressedKeyProof`.

Note that the same key signs a manifest fine: the x-only gap only bites when the
npub is used as a *lock* key, because signing takes the x-only form directly.

## Mint requirements

NUT-14 is **optional**, and its own caution is that an unsupporting mint *"may
treat the proof as regular anyone-can-spend proofs"*. That is an open wallet, not
a degraded mode. NUT-07 is required too, or the claim is not observable.

`CheckMintSupport` returns an error rather than a warning, and the caller must
fall back to a prepaid increment for that session. Both reference mints
(Nutshell, CDK) advertise 11 and 14 unconditionally and store the witness on the
`SPENT` branch, but the advertisement is a bare boolean with no per-NUT fields —
so a probe has to be a real locked spend, not an `info` read.

## Wire format

`Manifest` is the sender's signed statement. Every field is covered by the
signature; a field that is not signed can be rewritten in flight.

| Field | Meaning |
|---|---|
| `payload_hash` | SHA-256 of the outer ciphertext — recomputable the instant bytes arrive |
| `key_hash` | `SHA256(k)` — the lock's `Secret.data` |
| `lock_y` | `hash_to_curve(serialized Secret)`, compressed — the NUT-07 query key |
| `length` | ciphertext length, so a truncated payload is detected |
| `sender`, `recipient`, `transporter` | x-only keys |
| `price` | millisats, mint URL, unit |
| `locktime` | unix seconds after which the refund path opens |
| `binding` | link or session identity, so a payload cannot be replayed into another |

`lock_y` deserves its own line: it must be derived from the serialized secret,
not from `k`. A manifest carrying `SHA256(k)` here would name a value no mint
ever answers for, and the reveal would be unobservable.

## Not done

- No mint round-trip. The claim and the witness retrieval are specified but not
  exercised.
- No router behaviour, no timing, no metering integration. The prototype is the
  wire format only.
- **Time-to-plaintext is unmeasured**, and the direct relay of `k` assumes the
  link survives between the payload and the key. A link drop in that window
  falls back to the mint, which is the case to test first.
