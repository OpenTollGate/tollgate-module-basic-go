- **The RADIUS path now has a named seam.** A decision record
  (`docs/architecture/radius-ledger-seam-decision.md`) establishes that the
  opt-in RADIUS server is the third caller of the grant seam the mining
  tariff opened: token redemption stays on the existing
  `Receive`/`calculateAllotmentForUnit` path, the grant goes through the same
  snapshot → `AddAllotment` → valve sequence, `Session-Timeout` is derived
  from the paid-through watermark (never the raw allotment, so top-ups and
  the Wi-Fi controller's re-auth clock agree), a failed grant after a
  successful redemption records an owed grant (#403) instead of answering
  Accept, and the session subject is the `Calling-Station-Id` MAC — nothing
  else.
