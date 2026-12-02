# fipspurchase — the buy seam and its recovery rules

Status: experimental. Nothing calls this package from production code yet.

## What it encodes, and where the rules came from

The exit codes are not invented. They are the documented contract of the shipped
buyer, `fr34aky/fips-exit`'s `fips-exit-pay` (`docs/buying-from-linux.md`):

| Exit | Meaning | Action here |
|---|---|---|
| 0 | done | complete |
| 1 | exit refused, or the command failed | abort |
| 2 | asked wrongly | abort |
| 3 | **not decided** — an order waits, or a token's end is unknown | reconcile |
| any other | undefined (killed, signalled) | reconcile |

The tool already guarantees that re-sending the same token is the same purchase,
and keeps its own state under `~/.local/state/fips-exit-pay/<npub>.json`. So an
undecided outcome is recoverable by asking again — which is why **no outcome in
this package produces another spend**. There is no retry action; the only way to
spend again is a new intent that an operator created knowingly.

## Ordering

1. Persist the intent (`Put`, fsynced, atomic rename).
2. Invoke the tool.
3. `Reconcile` with the observed exit code.

Step 1 must complete before step 2, and `Reconcile` refuses a token whose intent
was never recorded — because without a record we cannot tell whether that token
was already sent, reconciling would be guesswork, and paying again is unsafe.

The intent stores a **token identity**, never the token: the state file is
long-lived and a token is a bearer instrument.

## What is not implemented

- An invocation wrapper that actually runs the binary and captures its exit code.
  It is deliberately absent rather than written from the docs alone: the
  machine-readable `--json` output has to be observed first, and inventing its
  shape would produce a wrapper that parses nothing.
- Mint/unit/fee/package pre-checks before a purchase.
- Whole-token bootstrap forwarding and its one-credit rule.
- Any Rust adapter, or any change to the native client.
- Real settlement against a mint, on hardware or otherwise.

Tests here exercise the seam's decisions, not a purchase. No money moved.
