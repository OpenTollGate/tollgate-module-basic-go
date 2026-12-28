# TollGate v0.7.0-alpha.1 — Manual Router-Test Release

> **Alpha / testing only — not a stable release.** This candidate is published
> to the `alpha` channel so the exact tagged package can be installed and
> tested on a physical router. Do not treat it as a production recommendation.
> The final `v0.7.0` release will be prepared only after the manual validation
> matrix recorded in the release plan is accepted.

## What this candidate is for

This alpha packages the selected v0.7.0 pre-release batch, including:

- **Closing Cashu mint safety.** Closing mints are removed from normal invoice
  selection, the wallet exposes guarded `wallet migrate-closing` recovery and
  export paths, and NUT-05 melt support/amount and fee guards protect fund
  movement.
- **Clear captive-portal guidance.** The shipped portal is pinned to commit
  `24e2b55`, which maps closing-mint refusal to `LN010 Mint is closing` and
  updates remaining balance inline after access is granted.
- **Router setup and runtime fixes.** The management subnet is persisted and
  honours a provisioned value; init.d stops wait for verifier work and sweep
  stray processes; terminal captive-portal rejection is family-neutral; and
  MPTCP packaging declares `ip-full` for both supported package-manager eras.
- **Upstream reliability.** The uplink address reaches the bond, accepted
  MPTCP policy values match bond validation, post-switch verification has a
  bounded/test-observable lifecycle, and NDS post-payment pokes cannot outlive
  their test or owner.
- **Wallet/package updates.** `gonuts-tollgate` is updated to v0.17.1 and
  mint unit-pricing boundary coverage is included.

## Manual acceptance matrix

Test the artifact identified by the exact `v0.7.0-alpha.1` tag on the physical
router. Record the router model, OpenWrt version, installed package filename
and SHA-256, configuration/mints used, and pass/fail evidence for:

1. Closing-mint lifecycle, `wallet migrate-closing`, export fallback, and
   Lightning refusal codes/mint filtering.
2. Captive portal `LN010` copy plus inline remaining balance.
3. Management subnet persistence, including a provisioned subnet.
4. Init.d/service stop sweep, captive-portal terminal rejection, and the
   `ip-full` package dependency.
5. Mint unit pricing, bond uplink address behavior, and gonuts v0.17.1
   wallet/melt behavior.

## Known limitations and release gates

- This is an alpha-channel prerelease. Manual hardware validation is incomplete
  at the time of publication.
- Known conformance red, tracked in #1237: the `swap-replay-rejected-ladder`
  scenario does not settle a payment after a dropped swap response followed by
  a duplicate-output rejection from a NUT-19-blind mint. No fresh derivation is
  exposed (`no-output-reuse` passes), but `service-or-refund` fails. This is a
  pre-existing wallet resume-wiring gap, not introduced by this alpha.
- Installer-contract known-reds for #911 remain asserted on OpenWrt 25.12:
  apk-tools completes the transaction despite the failing preinst, so
  `contract:preinst-refuses-empty-root` and the resulting
  `contract:no-provisional-marker` are red in the live lane. The other
  installer checks pass; no check is relaxed.
- `tests/contract/check-build-contract.py` still reports an existing
  carrier-coverage drift: `scripts/check-dangling-replace.sh` does not name
  `tollgate-cvm`/`tollgate-wrt`, and `scripts/release-check.sh` does not name
  `tollgate-cvm`. Regeneration, build-input pinning, binary authority, and
  architecture authority pass; this alpha does not change those scripts.
- The alpha is not the final `v0.7.0` release and must not be published to the
  `stable` channel.

## Verification completed before the candidate

On the selected-merge mainline, formatting, build, vet, root testenv tests,
affected module tests, dependency synchronization, changelog checks, init.d
stop, rebrand gutter, `ip-full`, and private-subnet packaging tests passed.
The candidate release-preparation commit will run its own version and release
pre-flight before tag creation.
