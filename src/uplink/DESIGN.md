# Uplink, purchase and bootstrap: the seams

Three packages, each with one job and one contract. The point of the split is
that they can be replaced independently once there is a spec everybody agrees
on, without touching the others.

```
  native client ──┐
                  ├─→  uplink.Snapshot (one document, versioned)
  our probes  ────┘          │
                             ├─→ uplink.Decide ─→ uplink.Gate ─→ refuse sale
                             │                        └──────→ Notice (output only)
                             │
  fips-exit-pay ←── purchase.Buy (intent durable before the call)
                             └──────→ Journal (one file per token identity)

  first token  ──→ bootstrap.Forward ─→ Settle ─→ Grant (one credit)
```

## What each package owns

| Package | Owns | Does not own |
|---|---|---|
| `uplink` | What is known about the path, and whether a sale may start | Sockets, routing, wallets, the tunnel |
| `purchase` | One purchase intent's life, and never spending twice | Mint protocol, token format, pricing policy |
| `bootstrap` | The zero-float first sale's stage machine | Where the token comes from, how it is redeemed |

The native client stays the dataplane owner. `uplink` reads its status file; it
never writes one, never installs a route, never touches `fw4`.

## The measured/reported split

Every `Evidence` carries `Measured bool`.

- `Measured: true` — produced by this router probing the path it sells.
- `Measured: false` — claimed by a provider.

`Decide` reads only measured evidence. A native client saying `mode=network` is
a report and cannot allow a sale. This is enforced by test
(`TestNativeEvidenceIsNeverMeasured`, `TestReportedEvidenceCannotOverrideFailure`)
rather than by convention.

## Freshness and restart

- Each entry carries `ValidForMS`. **Zero means never usable**, not valid
  forever — a defaulting bug here is a sale on ancient evidence.
- Future `ObservedAt` is treated as stale, not fresh.
- `Snapshot.BootID` is checked by `Store.ReadForBoot`. Evidence from before a
  restart does not describe the path after it.
- The document is written to a temp file, fsynced, then renamed. A reader sees
  the old document or the new one, never a torn one.

## Failure semantics

`Decide` returns a `Verdict`; the zero value denies. Ordered, least ambiguous
first:

1. `not-carrying` — a probe positively failed, or carried zero bytes.
2. `evidence-stale` — a required probe exists but is too old.
3. `evidence-unknown` — a required probe was never measured.
4. `conflicting-evidence` — two measurements of one probe; refuse to pick.
5. `no-required-probes` — no policy is not a licence to sell.

`OutcomeCarrying` with `Bytes == 0` counts as failure. That is the "small ping
only" case: something answered without carrying a payload.

## Notices are an output

`Gate.Evaluate` stores the verdict, then derives a `Notice`. A notice is what
the customer is told **after** the refusal. Nothing in the sale path consults a
notice, and `TestNoticeIsAnOutputNotTheMechanism` pins that a notice is never
the mechanism.

## The purchase seam

`purchase.Buy` enforces one rule:

> A hard timeout is not a failure. It is an unknown, and an unknown is resolved
> by asking, never by buying again.

Sequence:

1. `Journal.Check(token)` — an existing record for this token identity is
   resolved, not re-sent.
2. `Journal.Create(intent)` with `O_EXCL` — durable before the tool runs.
3. Invoke the tool with the token on **stdin**, never argv.
4. Interpret the response conservatively: `0` with a package is currently
   treated as success by this prototype; `1` is ambiguous, not proof of
   non-spend; `3` is waiting. Response validation still needs hardening before
   production use.
5. `Journal.Update` with the resulting state.

Timeout and waiting both land in `StateReconcile`, and `MaySell` refuses while
any intent is unresolved.

Only `SHA-256` of the token bytes is stored. The token itself never reaches the
journal (tested).

## The bootstrap stage machine

`quote → forwarded → settled → credited`, with `failed` as a terminal side exit.

- `Forward` returns the token bytes unchanged. No split, no swap, no margin —
  asserted with `bytes.Equal`.
- `Grant` only from `settled`, exactly once. Replay returns
  `ErrAlreadyCredited`.
- Bounds (mint, unit, price, cashu method) are checked in `CheckOffer` before
  anything moves.

## How to change this later

- **Add a probe**: emit an `Evidence` with a new `Name`, add that name to the
  policy's `Required`. No schema change. Set `ExpectBody` and
  `RequireBound` for any probe that decides a sale.
- **Add a field**: additive JSON is readable by older readers
  (`TestParseRejectsNewerMajorAndKeepsAdditive`). A breaking change bumps
  `SchemaVersion`, and old readers refuse it rather than misread it.
- **Replace the buy tool**: implement the interpreter in `Interpret` against
  the new tool's documented exit codes and JSON body, and pass a different
  `Command`. Nothing else in the sale path changes.
- **Replace the native client**: emit the same neutral document from a new
  adapter. `Decide` does not know who wrote it.

## Known gaps — read this before quoting the code as done

- **Not wired into `main.go`.** These are libraries with tests, not a running
  router. No config keys, no scheduler. "The router stops selling" is not yet
  true of any binary.
- **No bench test.** The integration gate (router, exit, mint, first purchase,
  customer traffic, cutoff) has not been run.
- **No Rust adapter.** The contract is language-neutral, but only the Go side
  exists.
- **Mint overlap is measured, not agreed.** TollGate ships 7 production
  defaults (`mint.coinos.io`, `mint.minibits.cash/Bitcoin`, …). fips-exit ships
  **no** default and requires `MINTS` explicitly. Automatic overlap today is
  zero. Making it non-zero is a config decision neither project has taken.
