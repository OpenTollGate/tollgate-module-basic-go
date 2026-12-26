- **Reject unrepresentable uplink float requirements:** validation and reports
  return typed `ErrRequiredOverflow` with outstanding/buffer operands, and
  `Solvent` fails closed on invalid snapshots. Add `TopUpNeededChecked` for
  validated funding calculations; the legacy unchecked method is deprecated.
  Snapshot coverage and provider horizon availability semantics are unchanged.
  ([#1304](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1304))
