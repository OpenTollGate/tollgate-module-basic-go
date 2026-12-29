- **Evaluate provider-funded float with explicit liabilities and unverified backing.**
  The pure `src/uplinkfloat` snapshot package takes outstanding `Liabilities`,
  distinct current `Holdings` and `ProviderBalance` assets in a common valued
  unit. `Outstanding()` returns liabilities; required coverage is liabilities
  plus buffer, and coverage is the sum of non-overlapping assets. The unreleased
  gross `Issued` field and holdings-above-issuance restriction are removed;
  callers must supply actual obligations, not rename gross issuance.
  Numerical solvency fails closed on overflow. `TopUpNeededChecked` validates
  input and funded snapshots and preserves the saturated pre-spend horizon
  contract, not post-spend solvency. Reports never verify live backing:
  deprecated `LowerBound` is always false (not established); `Observed` and
  signed `Drift` are numeric comparisons only. No network, persistence,
  transfer, redemption or provider-integration operations are introduced.
  ([#1304](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1304))
