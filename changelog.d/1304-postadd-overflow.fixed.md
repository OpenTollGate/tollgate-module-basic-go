- **Reject unrepresentable funded uplink snapshots.** `TopUpNeededChecked` now
  checks provider addition and resulting coverage before recommending a top-up,
  returning a typed error instead of an amount that makes the ledger invalid.
  Exact representable boundaries and saturated snapshot-horizon semantics remain
  supported. ([#1304](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1304))
