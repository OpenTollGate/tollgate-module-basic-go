# RADIUS ledger seam: which grant entry point a RADIUS Access-Accept reuses

**Status:** Accepted (2026-12-29). Plan item A1 of the opt-in RADIUS server
plan (`.opencode/plan/opt-in-radius-server.md`, operator checkout). Doc-only
record; no code. Precedes `src/radiusserver/` (plan items B1–B5).

**Governing context:** the opt-in mining tariff already solved the problem
this record must solve — turning a non-portal validation event into the same
session allotment and gate opening a Cashu purchase gets. The RADIUS path is
the third caller of that seam (portal purchase, mining share, RADIUS token).

---

## 1. The question

A RADIUS `Access-Request` carries a Cashu token and a `Calling-Station-Id`.
After redemption, which existing entry point turns that into a session and a
`Session-Timeout`, and where does the value the RADIUS server puts in
`Session-Timeout` come from?

## 2. The precondition: the mining PR is merged

The plan's A1 asked this record to establish which of two cases holds:

1. The mining PR (`Merchant.GrantMiningCredit` reuse) is merged → the RADIUS
   path reuses the grant seam; or
2. It is not → B3 derives `Session-Timeout` directly from the redemption
   amount and the seam becomes a follow-up refactor.

**Case 1 holds.** [#1337](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1337)
(feat(mining): opt-in Stratum V1 proof-of-work tariff and SV2 ehash sidecar
bridge) is merged on `main`. `Merchant.GrantMiningCredit` exists at
`src/merchant/merchant.go` and its tests pin the configured-metric behaviour
(`src/merchant/mining_credit_test.go`).

## 3. The seam, as it exists on main

```
Merchant.GrantMiningCredit(mac, bytes, millis)        merchant.go  (exported; mining caller)
Merchant.grantSessionAccess(mac, allotment)           lightning.go:777  (unexported)
  ├─ NormalizeMACAddress
  ├─ snapshotSession → AddAllotment (top-up watermark contract,
  │    docs/architecture/incremental-topup-watermark-decision.md)
  ├─ openGateForSession → valve.OpenGateUntil(ms) / OpenGate(bytes)
  └─ restoreSession on gate failure (the grant is atomic with the gate)
CustomerSession{StartTime, Metric: "milliseconds"|"bytes",
                Allotment, Consumed}                  merchant.go:28
sessionPaidThroughUnix(session) = StartTime + Allotment/1000   merchant.go:131
```

The portal payment path calls the same `grantSessionAccess` after
`Receive` + `calculateAllotmentForUnit` (lightning.go:2020), and on a gate
failure after a successful Receive records an owed grant (#403 discipline)
that a monitor retries.

## 4. The answers

### 4.1 The RADIUS path reuses the merchant grant seam — it must not re-price or re-open gates

A `src/radiusserver/` handler may not reimplement pricing, session bookkeeping,
or valve calls. It contributes exactly what the mining ledger contributes for
shares: a validated amount and the MAC the session is for.

Because `grantSessionAccess` is unexported and `radiusserver` is a separate
package, B3 adds **one exported merchant entry point** mirroring the mining
shape — taking the redeemed amount (or the token) and the
`Calling-Station-Id` MAC, calling the same snapshot → `AddAllotment` → gate
sequence, and returning the granted session. Redemption itself stays on the
existing path (`Receive` + `calculateAllotmentForUnit`), which keeps pricing
(mint-specific, custom-unit aware) in one place.

### 4.2 `Session-Timeout` is the paid-through watermark, not the raw allotment

For the `milliseconds` metric, RADIUS `Session-Timeout` (RFC 2865 §5.16, in
seconds) is `sessionPaidThroughUnix(session) − now`, clamped at ≥ 0. That is
the same instant `valve.OpenGateUntil` arms, so the Wi-Fi controller's
re-authorization clock and the router's gate agree on one horizon. Deriving
it from the raw `Allotment` instead would drift for top-ups (the watermark
grows; the anchor does not — incremental-topup-watermark-decision.md).

For the `bytes` metric there is no time horizon to advertise. The
`Access-Accept` omits `Session-Timeout` (the controller keeps the session
until accounting ends) — the same asymmetry the portal has between its two
metrics. Re-authorization via RADIUS accounting interim updates is the
controller's job, not the module's.

### 4.3 Replay and the owed-grant discipline are inherited, not reimplemented

The token replay boundary is wallet `Receive` (spent tokens are rejected
there); the RADIUS layer does not cache-accept. If the grant half fails after
a successful redemption (portal manager down, valve error), the RADIUS path
records the same owed-grant journal entry (#403) rather than answering
`Access-Accept` for a session that does not exist — a RADIUS Accept that
doesn't open anything is the radius-path version of a silent lost payment.

## 5. What B3 must not do

- Must not call `valve` directly from `radiusserver` — gates open only
  through the merchant seam.
- Must not derive `Session-Timeout` from the token amount.
- Must not treat `Access-Accept` as successful if the grant half of the
  exchange failed.
- Must not bind the session to anything but the normalized
  `Calling-Station-Id` MAC (no username-based sessions; the token is the
  credential, the MAC is the subject — the same mapping mining uses for
  its worker MAC).
