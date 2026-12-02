# fipspurchase — the buy seam and its recovery rules

Status: experimental. Nothing calls this package from production code yet.

## What it encodes, and where the rules came from

The contract is read from the shipped source — `fr34aky/fips-exit`,
`payd/client/src/lib.rs` and `payd/client/src/show.rs` — not from prose alone:

| Exit | Constant | Meaning | Action here |
|---|---|---|---|
| 0 | `DONE` | done | complete |
| 1 | `FAILED` | exit refused, or the command failed | abort |
| 2 | `USAGE` | asked wrongly | abort |
| 3 | `WAITING` | **not decided** — an order waits, a token's end is unknown | reconcile |
| other | — | killed, signalled, undefined | reconcile |

Two facts in that source carry the safety property:

1. **`again: true`** in the success answer means *this token bought it before*.
   That is the reconciliation signal: an earlier attempt's answer was lost, the
   token was already spent, and the exit says so instead of charging again.
2. An undecided answer (code 3) tells the user to run the same command with the
   same token, because *it is the same purchase*. The tool re-sends; it does not
   re-derive.

So **no outcome in this package produces another spend**. There is no retry
action. The only way to spend again is a new intent an operator creates knowingly.

`--json` prints the exit's own answer, a line each, as plain ASCII with non-ASCII
`\u`-escaped so a hostile exit cannot move the terminal cursor. Parsing therefore
reads whole lines and rejects a package id that is not `p` + 16 small hex digits,
or a key that is not 64 hex digits — both shapes are the tool's own checks.

## Ordering

1. `Put` the intent (fsync, atomic rename).
2. Invoke once.
3. Classify. Undecided/unknown → `Recover` with the **same** token identity.

Step 1 must complete before step 2, and `Execute` refuses to invoke when `Put`
fails: an invocation we cannot account for is the one case that can genuinely
lose money. `Recover` refuses a token with no recorded intent for the same
reason — without a record we cannot tell whether it was already sent, so
reconciling would be guesswork and paying again would be unsafe.

The intent stores a **token identity**, never the token: the state file is
long-lived and a token is a bearer instrument. The token reaches the tool by file
(`--token-file -`), never in argv, which the tool documents as readable by other
users of the machine.

## What is not implemented

- **Nothing has been run against a real exit or mint.** Tests use a scripted
  runner and a fake binary; no money moved and no mesh was involved.
- Only the offer preflight exists (`Preflight`): terms version, the exit that
  answers, the package and its positive price, the cashu method, and at least one
  shared mint compared with canonicalised URLs. It does not yet check the token's
  unit, its face value against the price, or the mint's fee; it does not consult
  the mint at all.
- The bootstrap's RULES exist and are tested (`Bootstrapper`): replay refused
  before any invocation, offer and token-mint compatibility checked before
  forwarding, access granted only on a settlement verdict, exactly one credit.
  `MintSettlement` queries NUT-07 but requires an authenticated purchase-receipt
  verifier. No production receipt adapter exists today. The credit ledger
  is `MemoryLedger` (in-memory) or `FileCreditLedger` (durable, one fsynced record per
  token identity, atomic). The file ledger is what makes "one downstream credit" a claim
  about the LEDGER rather than about one process lifetime: a crash after the mint settled
  but before the customer was credited now has a record, and a replay across a restart is
  refused. `TestBootstrapCreditsOnceAcrossTwoRunsWithAFileLedger` runs the whole bootstrap
  twice over one directory and requires exactly one credit.

  Honest limit: the durable write uses `os.Link`, which fails when the target exists, as a
  second line of defence behind the `os.Stat` check. That second line is NOT covered by a
  test — a unit test cannot interleave two processes past the Stat, so a mutation replacing
  Link with Rename stays green. It is there because a real process race would be silent.
- Any Rust adapter, and any change to the native client.
- Reserve policy, pre-funding alarms, mint overlap inventory.
- The physical bench matrix in `physical-router-test-automation`.

Tests exercise this package's decisions. They are not evidence that a purchase
works.

## Proof state is not purchase attribution

`VerifySpent` implements NUT-07 and requires every requested Y exactly once with
state SPENT. Foreign, duplicate, missing, pending and unspent responses cannot
establish complete spent state. This proves neither who redeemed the token nor
which purchase received it. A buyer may have redeemed it elsewhere.

`MintSettlement` requires **both** complete spent state and an injected
`PurchaseReceiptVerifier`. Missing/rejecting/error verifiers deny credit, even
with all proofs SPENT and `again: true`. CLI success, `Again`, and `Key` are not
authentication. The verifier must authenticate the selected exit's receipt and
bind the durable intent/token identity, package, and expected buyer, including
binding proof material to that token. Request exit/package/mint must agree
with the intent. `Buyer` must come from trusted configuration and match the
intended credit recipient, never from unauthenticated CLI output.

This is a fail-closed integration seam, **not a receipt wire protocol**.
No production receipt verifier exists. Test authorization is explicitly synthetic
and proves only local gating logic, not real purchase authentication.
The bootstrap proof-derivation and file-ledger restart fixtures explicitly inject
`syntheticReceiptVerifier{authorized: true}`, set the expected buyer, and bind the
intent exit/mint to the request. They test derivation and replay under synthetic
authorization; they do not supply a production receipt adapter.

Run the full package checks from `src` (no test exclusions):

```sh
go test ./fipspurchase -race -count=1 -cover
go vet ./fipspurchase
go test ./salesgate ./uplink ./reserve -race -count=1
```

`Run` derives Ys with NUT-00 hash-to-curve when no Ys are supplied; it currently
also accepts caller-supplied Ys. Neither path establishes authenticated purchase
attribution. No real funds, exits, hardware or production receipt were exercised.
