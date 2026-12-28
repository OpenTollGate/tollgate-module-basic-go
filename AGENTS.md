# AGENTS.md

<!-- markdownlint-disable MD013 -->

Instructions for AI coding agents working in this repository.

> **This file is committed and shared.** Every contributor's agent
> reads it. Do not edit it for personal, machine-local, or
> session-specific preferences — only change it when the guidance is
> meant to apply to everyone working on this repo. (`CLAUDE.md` is a
> local, gitignored symlink to this file.)

## Orientation

TollGate turns an OpenWrt router into a Cashu-powered payment gateway
for internet access; the same binary also buys access from upstream
TollGates (reseller mode). Read [README.md](README.md) for the module
map and configuration reference.

- Go code lives under [src/](src/); run all Go tooling from there,
  not the repo root. `make test` (scripts/go-test.sh) is the root-safe
  way to run every module's tests from any directory or worktree; the
  repo root carries a guard package so a root-level `go test ./...`
  fails with the remedy instead of false-greening (#961).
- Much of the behavior only exists on a real router (captive portal,
  firewall, Wi-Fi, `ndsctl`). Unit tests passing does not mean a
  router-visible change works — say so honestly in PR descriptions.

## Cross-Repository Engineering Ownership and Verification

**This repository owns the Go runtime implementation, its unit tests,
source-level contracts (config schema, packaging scripts' offline suites,
the userspace happy-path and installer-contract lanes) and its own
documentation.** It is *not* the authority for anything below that it does
not own — check before you build:

- **Shipping packages** (recipes, pins, feed publication, released
  `.apk`/`.ipk`) are owned by [`FreedomTechFeed/packages`](https://github.com/FreedomTechFeed/packages).
  This repo's `scripts/build-sdk-package.sh` is a reproducible
  *development* build path, not a competing shipping authority.
- **Router integration and deployed-artifact acceptance testing** is owned
  by [`OpenTollGate/physical-router-test-automation`](https://github.com/OpenTollGate/physical-router-test-automation)
  (PRTA). Router-visible verification evidence belongs there, bound to the
  exact artifact sha256 and source SHA. The hardware-fleet tests under
  [tests/](tests/) are retired pending that migration (see `tests/README.md`
  and PRTA's consolidation decision).
- The captive portal is [`OpenTollGate/tollgate-captive-portal-site`](https://github.com/OpenTollGate/tollgate-captive-portal-site),
  consumed at the revision pinned in `packaging/build-inputs.json` — never
  vendored divergently.
- The wire protocol is [`OpenTollGate/tollgate`](https://github.com/OpenTollGate/tollgate);
  the wallet layer is [`OpenTollGate/gonuts-tollgate`](https://github.com/OpenTollGate/gonuts-tollgate)
  (fixes land there first, then bump the `replace` pin).

The canonical policy — ownership map, the four-level verification hierarchy
(source / virtual integration / physical / release acceptance), and the
AI-agent operating principles — is
[`physical-router-test-automation/docs/engineering-policy.md`](https://github.com/OpenTollGate/physical-router-test-automation/blob/main/docs/engineering-policy.md).
Before implementing: identify the owner of the behavior, search open PRs
for the same change, and use the existing canonical runner instead of
creating a new one. A required check that was skipped or never run is
reported as such, never as PASS. Do not duplicate declarations (versions,
ports, package contracts) that another repository owns.

**Protocol PRs are proposals.** Do not merge a TIP in
`OpenTollGate/tollgate`; the protocol maintainers review it. TIP-11:
#68 merged -> #69 reverted -> #70 open. Implementation PRs (e.g. #1311) do
not accept the protocol. Do not change a ruleset or bypass a required
review to force a merge; ask a human reviewer.

All fund-safety, crash-consistency and environment-truth rules below remain
in force.

## New-feature acceptance: module tests + PRTA coverage + human manual validation

Every newly introduced user-visible feature (router-visible behavior, portal
UX, payment flow, admin/CLI surface, packaging behavior) must be validated at
all of these levels before it is considered ready to merge, tag, or release.
This mirrors the PRTA policy in
[`physical-router-test-automation/AGENTS.md`](https://github.com/OpenTollGate/physical-router-test-automation/blob/main/AGENTS.md).

1. **Source-level verification in this repository.**
   - Add/update unit, contract and config-schema tests for the new behavior and
     run `make go-battery` (plus schema/contract checks when config, portal pin
     or shipped defaults change). Unit tests passing does **not** mean a
     router-visible change works — say so honestly in the PR.
   - Keep deterministic tests for branches the code controls; do not make unit
     tests depend on live external services.

2. **Full automated testing in PRTA (router integration/acceptance).**
   - Every router-visible feature must be fully tested in
     [`OpenTollGate/physical-router-test-automation`](https://github.com/OpenTollGate/physical-router-test-automation)
     (PRTA) — router-level acceptance tests (Playwright/pytest) bound to the
     artifact sha256 and source SHAs. Feature repos keep their unit/contract
     tests; PRTA owns the physical/virtual router acceptance evidence.
   - Cover deterministic branches with controlled stubs/mocks and, when the
     feature depends on real external services (mints, upstreams, portals),
     add an opt-in outcome-aware real-network layer that saves raw evidence
     (HTTP status/body, logs, screenshots/video). Never make CI depend on
     external services staying healthy.
   - Reset/isolate state per test (quotes/wallet/lease/config) so local limits
     are not misdiagnosed as external failures; report required checks that
     did not run as `NOT RUN`/`NOT_VERIFIED`, never PASS.
   - Save the run evidence (results.json, logs, video/screenshots) and cite the
     exact command, artifact/commit SHAs, router model/version, and outcomes in
     the PR. Coordinate PRTA test PRs with the implementation PR(s).

3. **Human manual validation by the feature developer/maintainer.**
   - Automated tests — including Playwright videos — are necessary but do not
     replace a human manually exercising the feature on a real router/device.
   - Prepare a deterministic test fixture first (router reachable, expected
     build deployed, clean state, stubs/real mints as appropriate, URLs/ports
     written down). Back up any configuration you change so it can be restored.
   - Walk the developer/maintainer through the manual checks **one step at a
     time**: give one concrete action, state the expected result, then stop and
     wait for their output before giving the next step. Do not batch steps or
     ask them to "test everything".
   - Adapt to what they report (page state, errors, unexpected screens); do not
     reset/restart services or clear quotes/wallet while a tester is mid-step
     or has an unpaid/paid invoice in flight. Never ask a tester to pay again
     after an ambiguous payment error — diagnose the router state first.
   - Capture the human-visible evidence: tester name/role, date/time, device
     and browser/phone, router model + OpenWrt/TollGate versions and artifact/
     source SHAs, exact messages/codes (`#LNxxx`, errors), screenshots, and
     pass/fail per step. Never request seeds, wallet DBs, `wallet_seed.bin`,
     private identities, or passwords.

4. **Findings and fixes belong in the PR.**
   - Any defect, surprise, or product/documentation mismatch found by either
     the automated suite or the human walkthrough must be surfaced in the PR
     description or a PR comment: what failed, how to reproduce, the relevant
     logs/screenshots/response JSON, the fix commit/PR (or a linked follow-up
     issue/PR if out of scope), and the re-test result.
   - Do not quietly patch around a finding or merge with an unexplained
     manual-test failure. If a fix changes behavior covered by tests, update
     the tests (module and PRTA where applicable) and re-run both the affected
     automated checks and the affected manual steps.

5. **Approval before merge/release.**
   - The PR needs explicit human confirmation that the manual validation
     succeeded — a PR review approval or a clear approving comment from the
     feature developer/maintainer or the human tester — linked to the recorded
     evidence. Automated agent sign-off alone is not approval.
   - If the repository rules require a review, request a reviewer and wait; do
     not change rulesets, add bypass actors, or use admin merge to skip the
     gate. Release tags/publication remain a separate human-operated gate.

**PR description template for a new feature or fix:**

```md
## Summary
<what changed and why>

## Automated verification
- Module tests (make go-battery + relevant contract suites):
- PRTA tests / PR link + command(s):
- Artifact / source SHAs + router model/OpenWrt version:
- Results: X passed / Y failed / Z NOT VERIFIED
- Evidence paths/links (results.json, logs, video/screenshots):

## Manual validation
- Tester / role:
- Device + browser/OS:
- Steps walked and observed results:
- Human sign-off: <link to approval review/comment or "pending">

## Findings and fixes
- Findings (repro + evidence):
- Fix commits / follow-up issues:

## Risks / rollback
```

## Fund safety, crash consistency, and distributed transaction invariants

Any change touching payments, wallets, sessions, gates, mints, payouts,
retries, or persistent identifiers is a **distributed state-machine
change**, not a local edit. The router can lose power, the process can be
killed, the mint can rate-limit (429), time out, return 5xx, restart, or
accept a request and lose the response. Every such change must state:
the point of no return, what durable state is written **before** it,
recovery behavior after a crash at each step, retry and duplicate-
execution behavior, and the compensating action if a later step fails.

Hard rules, each earned from a real incident (issue numbers in
parentheses):

- **Never reuse deterministic Cashu derivation outputs.** Once a
  derivation range `[counter, counter+n)` has been exposed to a mint —
  sent in a swap/mint/melt request — it must never be derived again.
  Re-derivation triggers mint error 10002 / "Duplicate outputs" and has
  repeatedly bricked wallets (#257, #266, #480).
- **Persistent keyset counters are monotonic.** Reserve/persist the
  counter range *before* the network call that exposes it (#266), and
  never let a freshly-fetched keyset record (counter 0) overwrite a
  persisted record with a higher counter — that exact overwrite is how
  #480 bricked swaps after restart. See `SaveKeyset`'s monotonic guard
  and `mergeMintURLAliases` in gonuts-tollgate.
- **Canonicalize persistent mint identities at every layer.** The
  wallet DB, `registeredMints`, accepted-mint comparison, and config
  must all agree via `normalizeMintURL` (scheme/host case, default
  ports, trailing slash). Two spellings of one mint used to create two
  keyset/counter/balance copies (#375, #480). New persistence keyed by
  a mint URL must go through the same function.
- **Do not perform irreversible monetary operations (swap, mint, melt,
  LN settlement) before validations that can be done locally** — token
  decode, spending-condition check, swap-fee pre-check, MAC/NDS
  pre-flight all run before `Receive` on purpose (#403, #409).
- **Every irreversible operation followed by fallible work needs either
  durable forward recovery or a compensating action.** `Receive →
  session → gate-open → response` is a business transaction spanning
  the wallet, memory, NDS, and the HTTP client. Wallet-internal
  atomicity does NOT make this chain atomic. When the gate fails after
  a successful Receive, the value is in the operator wallet and the
  customer has nothing (#258, #403 — decide refund vs late-grant
  explicitly; do not silently drop it).
- **Ambiguous network results must be reconciled, never blindly
  retried.** A swap/melt timeout does not mean failure — the mint may
  have processed it. On timeout, query proof/quote state before
  regenerating or retrying; on error 10002 regenerate outputs from a
  *freshly incremented* counter (and note the counter must then also
  advance for the retry range).
- **Retries must be idempotent or use fresh state.** Concurrent
  duplicate submissions of one token must not double-count; retrying a
  melt with the *same* derivation range is a brick.
- **Partial successes must never be discarded.** Drain produced tokens
  before the failing mint must survive the failure (#375); a payout
  that paid the owner but failed a maintainer must record what was
  paid.
- **Process-memory state is not authoritative.** `customerSessions`,
  gate deauth timers, and data baselines live only in memory; Lightning
  quotes are persisted deliberately (`quote_store.go`) because payment
  recognition must survive restart. Anything that affects money, access
  or recovery must either be persisted or reconciled from an external
  authority (NDS client state) on startup — and today it is not, which
  is a known gap: restart loses session metering.
- **Migration paths must preserve value even when individual items
  fail.** A failed item in a batch migration is retained (old DB kept
  or item journaled), never dropped silently.

Before modifying wallet/payment logic, research first — in this order:
the relevant Cashu NUTs (NUT-02 keysets/fees, NUT-03 swap, NUT-04 mint,
NUT-05 melt, NUT-07 checkstate, NUT-19 error semantics), current
upstream `gonuts-tollgate` / `cashubtc/cdk` behavior (CDK's wallet saga
in `crates/cdk/src/wallet/{swap,send,receive,melt}/saga/` is the
reference model for crash-safe Cashu operations), existing TollGate
issues (#257, #258, #266, #375, #403, #417, #480, #481), and Nutshell /
cashu-ts behavior where the spec is ambiguous.

> Do not guess about Cashu or Lightning protocol behavior from local
> wrappers alone. Use web research, z.ai/zread, upstream source,
> specifications, and existing issue history before making
> protocol-sensitive changes.

Tests for payment/wallet changes should kill/restart the process at
transaction boundaries (between counter increment and swap, between
swap and proof save, between receive and session grant, between session
grant and gate open, between gate open and HTTP response) and exercise:
network failure, 429, timeout, mint restart, router restart, mint URL
aliases, keyset rotation, and partial failure. `tests/cloud-lab/` has
lanes for fees, keyset rotation and mint failure — extend it rather
than inventing new harnesses.

### Implementation-specific (Go + gonuts-tollgate)

- **gonuts-tollgate is our fork to maintain.** Upstream `elnosh/gonuts`
  is dead (last release v0.4.2, 2025); we carry ~40 patches. Every
  wallet-level fix lands in `OpenTollGate/gonuts-tollgate` first, is
  tagged, then bumped here. Never fix a wallet bug by patching around
  the fork locally. **The pin is ONE version, identical in every `go.mod`
  that references the fork** — `tests/contract/check-gonuts-pin.py`
  discovers carriers by glob and names
  `packaging/build-inputs.json`'s `.gonuts.version` as the single
  truth; never update a carrier count or list anywhere by hand (that is
  exactly how #791 drifted). Bumps go through
  `scripts/bump-gonuts.sh <tag>`, which rewrites the manifest and every
  carrier together; `release-check` refuses to cut a release while the
  fork has a newer stable tag than the one pinned. Pseudo-version
  integration pins are for branches awaiting their tag and must not
  outlive that tag on `main`.
- **bbolt persistence.** Keyset records (which own derivation counters)
  are nested under mint-URL-named buckets; the DB has no transactions
  spanning "fetch keysets + swap + save proofs". This is why counter
  discipline is manual here — CDK gets it from a single-transaction
  saga record, we get it only from the rules above.
- **Counter ownership.** In gonuts, the derivation counter is *keyset
  state* stored inside the keyset record — every writer of keyset
  metadata (`SaveKeyset`, `AddMint`, keyset refresh, restore) is a
  counter writer and must be audited as such. In CDK the counter is a
  standalone atomic row — the structural difference motivating the
  long-term migration.
- **WalletPort / sidecar.** `src/tollwallet/port.go` is the seam:
  gonuts in-process (default), cdk-go behind a build tag, or a CDK/
  nucula sidecar daemon over AF_UNIX (`sidecar.go`). Money-moving
  sidecar requests surface `ErrSidecarAmbiguous` — reconcile, never
  blind-retry.
- **Single writer per wallet DB (#504).** Exactly one process may hold
  `wallet.db` open for write at any time. The bbolt flock is the
  enforcement mechanism (fork's `InitBolt`: 5 s open timeout →
  `ErrDBLocked`; surfaced as `tollwallet.ErrWalletLocked`), and the
  architecture must never route around it: the `tollgate` CLI is
  socket-routed (`/var/run/tollgate.sock` → the daemon's in-process
  CLIServer) and never opens the DB; a daemon boot that finds the lock
  held fails fast instead of degrading; `CLIServer.Start()` refuses to
  replace a live daemon's socket (probe before remove — a stale file
  from a crash is reclaimed, a live one is not). New wallet-touching
  entry points (migration tools, sidecar configs) must preserve this:
  route through the daemon, or own the DB exclusively. The residual
  assumption — flock actually working on the target filesystem (NAND/
  overlayfs corners) — is lab-verification territory, not code.
- **Pure-Go/OpenWrt constraint.** The binary must stay `CGO_ENABLED=0`
  and build for mips/mipsel/arm/arm64/x86. Any wallet dependency that
  breaks that (e.g. cdk-go FFI on MIPS) belongs behind the sidecar, not
  in-process.

## Environment truth and drift doctrine

Every drift incident in this repo's history has the same shape: a fact
(a pin, a port pair, a bridge name, a toolchain version) was written down
in more than one place, and the copies diverged — #791's gonuts pin
("four go.mod files today" in this file missed a fifth carrier), the
entry_ui port table declared twice (#746), and the audit in #796. The
rules below exist so agents cannot reintroduce the class; follow them
even when a local copy looks easier.

1. **One declaration per fact.** Every environment constant — bridge
   names, admin port pairs, brand prefixes, toolchain and fork pins —
   is declared in exactly one place; everything else consumes it or is
   fenced to it. Restating a value in a second file is how every drift
   started, including the ones nobody has caught yet.
2. **Discovery by glob, never enumeration.** Checks and scripts find
   their subjects at run time (`rglob("go.mod")`, `find src -name
   go.mod`). Never write a count or list of carriers, modules, or
   fragments in prose, comments, or config — "four go.mod files today"
   rots the day a module lands outside the boundary. Say what the check
   discovers, not how many it found.
3. **Manifest truth for externals.** Every external build input is
   pinned in `packaging/build-inputs.json` (Go, node, portal, both SDK
   eras, the gonuts fork) and audited from there. A new external pin
   goes into the manifest with a fence — never into a workflow literal,
   a script constant, or a README table.
4. **Behavioral fences with planted-drift verdicts.** Duplication you
   cannot remove (two languages, two packages, canonical + embedded
   copies) gets a fence that EXECUTES both sides and compares — the
   `check-entry-ui-ports.sh` pattern — plus a verdicts harness that
   plants the drift and requires the refusal. A fence that cannot fail
   is decoration.
5. **Generators write every copy.** When copies must exist, one tool
   rewrites them all in a single run (the cross-vectors generator, the
   gonuts bump script), so a half-update cannot happen. Never update
   one copy of a set by hand.

### Network and interface names

The router's bridge vocabulary is a device fact, not a code choice:
`br-lan` is the customer/guest network (never an administration path),
`br-private` carries the private SSID and the physical LAN ports (the
admin path), `br-mgmt` is the optional management bridge (refused while
absent). The vocabulary is declared once, in Go:
`src/cli/operator_settings.go`'s constants. Shell code and nft fragments
must not invent bridge names; adding one is a schema + docs + fence
change, never a local literal. Interface sets vary by model and radio —
resolve them at runtime by probing (`/sys/class/net`, `uci show
network`), never by per-model or per-target lists. Known unfenced
duplications live in the #796 fence backlog; do not add to them.

### Firewall fragments

Two mechanisms, by design: static fragments shipped under
`packaging/files/etc/nftables.d/`, and the runtime-generated
`34-admin-access-scope.nft` the applier writes from the Go constants. A
port or interface literal in a static fragment is a declaration — it
must be fenced against the same table the setup script is
(`check-entry-ui-ports.sh`'s D2 anchors; see #796 F2), and no new
fragment lands without a packaging test asserting its ports and
interfaces against that table.

### The two OpenWrt eras

Distinguish eras by package manager, never by release strings:
`command -v apk` answers the apk era (25.x), `command -v opkg` the ipk
era (≤24.10). Parsing `/etc/openwrt_release` where the probe answers is
a bug. Build truth is `build-inputs.json`'s `openwrt_sdk.releases.{apk,
ipk}` (both eras' SDK digests pinned); the pinned `.go.version` tracks
the apk era; `scripts/sdk-go-version.sh` (`make audit-feeds`) audits
`go_per_release`, the pinned `.go.version` and the pinned tarball digest
against the live feed branches, the released feed and go.dev/dl; the
ipk-era SDK stages prebuilt binaries, so its older feed Go never compiles
the tree.

Support policy (#796): **25.12/apk is the only feature target.**
24.10.8/ipk is a frozen compatibility lane for the installed base —
security and stop-ship fixes only, no features, matrix rows retained.
The lane's sunset is a deliberate release-time decision with fleet
evidence (lab registry, tester intake), never a silent drop and never
mid-freeze.

### Cross-repo halves

Some contracts span two packages (the entry-port mapping is written by
this module's `99-tollgate-setup` AND the feed's
`92-tollgate-admin-setup`). The named decision record in
`docs/architecture/` is the truth; changes ship gated on both halves
(the WARNING-named re-vendor contract in the README). A cross-repo
contract without a named decision record is a bug.

The feed ecosystem, explicitly, so agents file things in the right
brain: this module owns the Go source and the generated **build
contract** (`packaging/build-contract.json`, fenced by
`tests/contract/check-build-contract.py`); `FreedomTechFeed/packages`
`net/tollgate-wrt` owns the **canonical** OpenWrt feed recipe (its
`test-build-contract.sh` consumes the contract from the pinned tarball);
`FreedomTechFeed/feed` is a **wrapper mirror** of that recipe (synced by
`scripts/sync-from-canonical.sh` — never hand-edit it). Bug routing: Go
code and packaging payloads → here; recipe/pins/portal vendoring → the
canonical feed; anything found in the wrapper → fixed by re-sync, not by
editing the wrapper. When a contract-governed fact changes here (binary
set, go minimum), say so in the PR body — the feed's fences go red on
its next repin until it catches up, and that is the intended signal, not
an accident.

### The two lanes and the contract (the operating picture)

Learned on the 2026-10 SDK-Go lane; follow even when a local shortcut
looks easier.

- **The fast lane is the release pipeline.** Manifest-pinned host
  compile, staged into the digest-pinned SDK — pinned end-to-end, so it
  reproduces months later (measured: ~20 s warm, ~32 s per cold clean
  root, byte-identical). The OpenWrt-SDK way is the **compatibility
  canary**: it exists to notice drift from OpenWrt's own toolchain, not
  to produce artifacts. A red canary is cured by re-tracking the pin
  intentionally (sdk-go-version.sh update + the .go.version bump with its
  go.dev/dl digest + the lockstep literals check-toolchain-parity.py
  names), NEVER by unpinning the fast lane to follow the feed.
- **The build contract is generated, and it owns the shipped set.** To
  ship a new binary: add the `PREBUILT_*` line in `packaging/Makefile`,
  run `scripts/gen-build-contract.sh`, and let
  `tests/contract/check-build-contract.py` go red until every carrier
  and feed catches up — that red is the fence doing its job (#1020 was
  a carrier missing a binary the authority already declared; #1021 is
  the fence that makes it impossible). Never hand-edit
  `packaging/build-contract.json`. A harness script that builds Go but
  is not a carrier carries a reasoned `# contract-exempt:` line, not
  silence.
- **Toolchains come from `TG_TOOLS`, not from whatever is on PATH.**
  Install the manifest Go into `~/.cache/tollgate-tools` (the manifest
  tarball, sha256-verified). A stale install there is how
  "works here, differs there" starts — the lane found 1.25.8 installed
  against a 1.26.9 pin. `portal-build.sh` and `repro-test.sh` both
  default `TG_TOOLS`; do not add a third way.
- **CI economy: seconds vs half-hours.** Fences, contract checks and
  host cross-compiles cost seconds and may run on every push; SDK
  builds cost half-hours and belong on tags, nightly schedules, or
  explicit labels — never per-push, and never for diffs that cannot
  affect a build (the downstream feed once burned 8 × ~31 min of
  runners on a README-only PR; path hygiene is a fence too). Never add
  a lane-local toolchain literal — lanes derive from the manifest or
  the contract (`check-version-sync.sh` refuses literals; that guard
  exists because a lane once built 1.25.0 binaries against a 1.25.8
  pin).
- **The pre-commit hook is load-bearing and was once dead.** It was
  syntactically unparseable on `main` for an unknown stretch — every
  opt-in check (gofmt, gonuts pin, version sync, SSID fences) silently
  not running (#1018). When a hook-dependent check surprises you,
  verify the hook actually executes (`bash -n hooks/pre-commit`; `git
  config core.hooksPath hooks`) before debugging the check.

## Firewall, nftables, and topology-naming rules of engagement

Every rule here was learned from a bench-verified failure on the 0.6.0
train (#754, #755, #756, #757, PR #782's first design, and the 2026-10-09
stop-ship reviews). If a change touches `/etc/nftables.d/`, interface
names, or anything that reloads the firewall, this section governs it.
These are the OPERATIONAL rules; the structural rules — one declaration
per fact, fenced duplication, glob discovery — are the environment-truth
doctrine above, and the two sections cite each other where they meet.

- **Accept is not final across base chains.** In nftables only `drop` and
  `reject` terminate; a packet accepted by one base chain still traverses
  later base chains on the same hook (nftables wiki, "Configuring
  chains"). An accept in a separate earlier-priority chain can therefore
  NEVER shield a flow from a later chain's reject — a fully green
  render-level contract suite hid exactly this bug in PR #782's first
  design (a −2 accept chain "ahead of" the −1 reject), and only a live
  dataplane rig caught it. To exempt flows from a terminal rule: put the
  accepts in the SAME chain ahead of it, or set a mark an earlier rule in
  that chain already honors.
- **Never install firewall rules at runtime** (`nft add/insert`): `fw4
  reload` rebuilds the ruleset from files and silently wipes them.
  Firewall state lives only in `/etc/nftables.d/*.nft` files (fragments
  rewritten by a renderer on convergence are the sanctioned pattern).
- **No interface-name literals in rule lines — shipped or GENERATED.**
  fw4 includes `/etc/nftables.d/*.nft` inside `table inet fw4` in lexical
  order, so `$tg_portal_if` / `$tg_private_if` from
  `00-tollgate-defs.nft` (re-rendered from the router's own config,
  #757) are in scope for every later include. Generated fragments must
  use the defines too. The fencing contract for literals — static and
  generated fragments alike are asserted against the one port/interface
  table — is the doctrine's "Firewall fragments" rule above; the known
  open instance (the Go-side `34-admin-access-scope.nft` generator in
  `src/cli/operator_settings.go` emitting literal bridge names) is the
  #796 F2 backlog item, and #601's planned static `33-` fragment must
  follow the same rule.
- **Same-priority base chains have unspecified order.** NDS's
  `ip filter FORWARD` (iptables-nft) and fw4's `inet fw4 forward` both
  sit at priority `filter`; the whole enforcement bridge relies on their
  relative registration order (see `20-nds-enforce.nft`'s header). Never
  add a new base chain at a priority where cross-chain ordering matters —
  pick an earlier/later priority deliberately.
- **`fw4 reload` procd-restarts nodogsplash** and wipes its runtime
  trust/auth state (bench-verified on 25.12). Any change that adds or
  widens a reload trigger must state what NDS state dies, what restores
  it (keepalive contract), and how long customers are interrupted.
- **"lan" is three namespaces, not one.** (The declared bridge
  vocabulary is the doctrine's "Network and interface names" rule
  above; this bullet is about the rename hazards.) The bridge DEVICE
  (`br-lan`),
  the network SECTION (`lan`), and the firewall ZONE (`lan`) — plus
  `dhcp.lan` and dnsmasq's `local=/lan/` — are independent uci objects
  that share a string by convention only. Renaming one does not rename
  the others: fw4 skips a renamed zone ref with **exit 0** and no syslog
  (#755), setup used to rebind APs to a deleted `network.lan` (#756),
  and netifd regenerates `/etc/config/wireless` bound to `lan` after the
  file is deleted (caught by the topology self-check, 2026-10-09).
  Topology-touching code resolves names from the router's own config
  (the `resolve_*` helpers in `99-tollgate-setup`), warns loudly on
  every non-stock decision, and never silently skips.
- **Go-side interface literals are the same bug class outside the .nft
  files.** Find them by grep, not by list — an enumeration here rots the
  day a new site lands (the doctrine's glob rule). Grep
  `grep -rn '"br-lan"\|"br-private"\|"br-mgmt"' src/` before touching
  interface naming; as of 2026-10-09 that reaches the admin-scope
  generator (`src/cli/operator_settings.go`), `src/identity/identity.go`
  (`StandardInterfaces`), the `ignore_interfaces` default in
  `config_manager`, and `src/upstream_detector`'s bridge-exclusion lists
  — verify against the live grep, not this sentence. The unfenced ones
  are the #796 fence backlog's F1 class.

## Hardware and VM testing (labgrid)

All router- and VM-based testing is coordinated through **labgrid**
(coordinator `ai-legion:20408`). Do not drive lab hardware ad hoc: reserve
through places (`labgrid-client -p <place> acquire` … `release`), and treat
a place held by someone else as theirs. Note some hosts carry a stale
`LG_COORDINATOR` pointing at a dead address — use the hostname form:

```bash
export LG_COORDINATOR=ai-legion:20408
labgrid-client places          # inventory + comments say what each seat is
labgrid-client who             # current holders
```

The lab's single source of truth is the private
**`Amperstrand/conwrt-bench`** repo (ADR-0005): `registry/` for devices,
`labgrid/` for place seeds and examples, `docs/decisions/` for the why,
sops for secrets. `conwrt-lab` is retired — do not add data there. Rules
that every hardware-touching change follows:

1. Never hardcode device IPs, MACs or serial paths — resolve from the
   registry or a labgrid place.
2. Access hardware through labgrid places (`ssh|console|power`), with
   acquire/release for exclusivity during a test.
3. Flashing and adoption go through conwrt tooling
   (`dut_recover.py --from-lab`, `bench_net.py`), which updates the
   registry.
4. A state change ends with a registry commit — flashed, moved or
   adopted devices must be reflected before you walk away.
5. When surprised, reconcile first
   (`lab_registry.py reconcile`) before touching anything.

VM lane: `labgrid/qemu-x86-64.yaml.example` in conwrt-bench is the
pattern — the client runs ON ai-legion (QEMUDriver executes where the
client runs), pristine per-acquire boots via `snapshot=on`. The on-target
package harness is `tests/happy-path/run.sh --artifact <extracted pkg>`;
the artifact is the published bytes from a kind-`1063` event
(hash-pinned via its `x` tag) or, for pre-tag candidates, a local
`scripts/build-sdk-package.sh` build whose sha256 is recorded in the
evidence.

### Host resource discipline (ai-legion)

The bench host is shared by agent sessions, VM lanes, docker stacks and
test soaks. On 2026-10-11 their sum filled all 24 GiB of swap and earlyoom
killed an unrelated session mid-review (six simultaneous opencode cold
boots were the trigger; every consumer was individually legitimate).
Rules, in order of leverage:

1. **Bound every big invocation.** Test soaks, cargo builds, qemu runs:
   give each its own cgroup ceiling —
   `systemd-run --quiet --scope -p MemoryMax=8G -p MemorySwapMax=2G -- go test …`
   — so a runaway dies ALONE with an obvious journal OOM line instead of
   tipping the whole host into earlyoom, which picks victims from every
   other session. `scripts/go-battery.sh` wraps its test legs this way
   when systemd is present.
2. **Fan out sequentially.** Start coding agents one at a time with ~8 s
   gaps; check `free -h` and `journalctl -t earlyoom -n 5` BEFORE any
   fan-out; cap concurrent opencode sessions (~10 including the fleet's
   — each holds 0.8–1.2 GiB for its lifetime). For fan-outs and soaks,
   launch agents through `/usr/local/bin/opencode-bounded` (ai-legion):
   it wraps the session in an `agent.slice` scope with MemoryMax=3G /
   MemorySwapMax=1G (raise via `OC_BOUND_MEM`/`OC_BOUND_SWAP`), so a
   runaway session hits its own ceiling — herdr still detects it, and
   `herdr pane run <pane> opencode-bounded` + `herdr agent rename` is
   the start incantation.
3. **Fixtures are on-demand, not always-on.** AVDs boot via
   `avd-acquire` and come down via `avd-release`; the `avd-reaper` timer
   reaps an un-acquired emulator after 15 min and a stale
   `android-emulator` place lock (acquired with no emulator running)
   after 60 min. Anything that idles for days belongs in a labgrid place
   or shut down. Docker stacks get `mem_limit`s in their compose files.
4. **Treat the alerts as load-shed orders.** The `host-mem-alert` timer
   journals a WARNING past 80% swap and raises a herdr banner the moment
   available memory crosses 20% — that banner is roughly ten minutes
   ahead of earlyoom's 5% kill floor, and it means stop soaks and
   fan-outs NOW, not after the next build finishes.
5. **Destructive docker ops are label-scoped.** On the bench host,
   `/usr/local/bin/docker` refuses `rm|stop|kill|restart|pause` on
   containers without the `ai-legion.lane` label (conwrt-bench ADR-0009;
   journaled refusals; `DOCKER_ALLOW_FOREIGN=1` is the explicit, verified
   override — never a reflex). Lanes label their own compose services; a
   port collision is solved by parameterizing the lane's own publish
   (the #1236 pattern), never by removing the incumbent service, and
   never by feeding `docker rm -f` from a broad `docker ps --filter`.

### Where each class of verification lives (single source of truth)

Complexity has outgrown any single rig — each class has ONE canonical
home, and a change is verified where its failure class is observable:

- **Contract suites** (`tests/contract/`, offline, both CI lanes):
  render-level and structural checks. They CANNOT catch dataplane
  semantics — PR #782's contract suite was green while its ordering was
  dead (see the firewall section). Every contract suite must be
  mutation-checked before it ships: revert the guarded fix and confirm
  the suite FAILS; a suite that still passes on the broken shape has
  decorative assertions. Equally: a gate cited as protection must
  actually test the thing it is cited for (#778's build-purity claim).
- **Bench QEMU lanes** (per OpenWrt era — both 24.10 and 25.12 matter
  when the compat lane is touched; their netifd/nft behavior differs.
  The SUPPORT policy is the doctrine's two-era rule above: 25.12/apk is
  the only feature target, 24.10/ipk security-and-stop-ship only): dataplane ordering and packet
  counters. The #754/#755/#757 re-verify legs with counter asserts are
  the model. Bench VM images must pass an image-doctor check (depmod
  present, kmods non-zero-byte, wpad/veth/ip-full installed) before a
  campaign — stock minimal images ship without them.
- **PRTA** (the `physical-router-test-automation` repo — the deployed-lab
  and campaign harness): `scripts/extensive-test.sh` (tiered campaign),
  the wifi suites (`test_mac80211_hwsim.py`: in-guest radios — scan,
  associate, DHCP, reconnect; `test_virtual_wifi_hwsim_netns.py`: netns
  plane, dual-AP captive journeys; the `--vwifi` cross-VM 802.11 relay
  on the cloud lane), and `scripts/0.6.0-validation/` (phases A–G plus
  the 24h soak). New topology/journey scenarios belong THERE, as cases
  in these suites — not as scratch bench scripts that rot in /tmp.
- **cloud-lab crash lanes** (`tests/cloud-lab/`): the fund-safety
  kill/restart boundaries from the section above; runs anywhere with
  docker (ai-legion has it).
- **Labgrid physical tier**: real RF, real client devices, power-pull
  windows, era-specific kernels (e.g. mt7621 bridge-teardown behavior).
VM-lane pitfalls earned on the 2026-10-08 rc1 bench-verify (evidence:
`ai-legion:~/tollgate-vm/bench-verify/`):

- Under QEMU user networking the guest's `10.0.2.2` IS the host's
  loopback — a pristine VM's "upstream" can be another lane's service
  (the mockgate incident). Never assume rig network isolation, and never
  modify or kill a host service a guest probe happens to reach.
- A radio-less VM still exercises NDS enforcement fully with a synthetic
  pre-auth client: `apk add ip-full kmod-veth`, a netns with a veth
  slaved into the captive bridge. BusyBox `nc` has no `-w`/`-z` — probe
  with `wget` and read the errno ("Operation not permitted" is the nft
  reject signature; a timeout means the packet passed the gate).
- `fw4 reload` procd-restarts nodogsplash, so runtime trust/auth state
  is wiped on every firewall reload — re-trust inside any test that
  depends on it, and suspect it whenever counters "reset themselves".

## Contributing process

Follow [CONTRIBUTING.md](CONTRIBUTING.md). The parts agents most often
get wrong:

- **One logical change per PR**, targeting `main`. No drive-by
  reformatting, no unrelated cleanups, no scope creep.
- **Do NOT commit planning documents** (`*-plan.md`, `PLAN-*.md`,
  `TODO-*.md`, `MOCK-*.md`, scratch notes, agent working files). Add
  them to `.gitignore` instead. Only production documentation is
  committed: `README.md`, `CHANGELOG.md`, protocol specs, module docs.
- **No coding-assistant attribution** in commits or PR bodies — no
  `Co-Authored-By: Claude`, no `Generated with ...` footers.
- Before opening a PR, run the Go battery **from the repo root**:

  ```bash
  make go-battery
  ```

  It runs `gofmt` (must print nothing), `go vet`, `go build` and
  `go test -race -count=1 -tags testenv` in **every** Go module —
  [src/](src/) is a multi-module tree (20 nested `go.mod` files), so
  running those commands from `src/` alone covers only the root module
  and silently skips all subpackages. One implementation:
  [scripts/go-battery.sh](scripts/go-battery.sh).

  If the change touches the config schema, the captive-portal contract
  or a shipped default, also run `node tests/contract/js-schema-lint.mjs`,
  `bash tests/contract/build-purity.sh` and
  `bash tests/contract/check-ssid-format.sh` from the repo root.
- `src/merchant` payment-timing tests (the purchase-session guard and the
  late-receive outcome windows) are the repo's known flake class — if one
  fails under your change, first reproduce it on pristine `origin/main`
  in a throwaway worktree before assuming you broke it (2026-10-08: both
  named windows failed on a clean checkout mid-battery).
- PRs are squash-merged; the maintainer rewrites the final commit
  message.

## PR review requirements

The 13-criteria checklist maintainers run on every incoming PR is
[PR-REVIEW.md](PR-REVIEW.md). Before opening a PR (or after pushing a
substantial revision), review the branch against that checklist and
fix or pre-empt what it surfaces. When asked to "review a PR" in this
repo, use PR-REVIEW.md as the rubric — it specifies the context to
gather, the criteria, the report shape, and the citation format.

## Changelog requirements

Every user-visible change lands as a **fragment** under
[changelog.d/](changelog.d/): `changelog.d/<pr-number>-<short-slug>.<type>.md`,
where `<type>` is `added|changed|internal|deprecated|fixed|removed|security`.
The file body **is** the bullet: it starts with `- `, wraps as you want it in
the changelog, and ends with the PR link
`([#N](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/N))`.
The maintainer folds fragments into
[CHANGELOG.md](CHANGELOG.md) at release time. **Never edit CHANGELOG.md from
a PR** — five PRs editing the same `[Unreleased]` anchor conflicted a dozen
times on the 0.6.0 train (#524, #531), which is why fragments exist; a
`--ours` conflict resolution twice resurrected already-moved entries.
(`tests/contract/check-changelog-duplicates.py` guards the fold; do not
bypass it by hand-editing.)
Every user-visible change lands with an entry in
[CHANGELOG.md](CHANGELOG.md) under `[Unreleased]`:

- Categories: `Added`, `Fixed`, `Changed / Internal` (CI, tests,
  refactors, and docs go in the last one).
- One bullet per change, bold lead-in phrase, linking the PR as
  `([#N](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/N))`.
  Match the existing entries' wrapped style.
- Doc-only or purely internal one-liners may be batched, but don't
  skip the entry — the changelog is finalized into release notes at
  release time (`[Unreleased]` becomes `[vX.Y.Z] - date`, and
  [RELEASE-NOTES.md](RELEASE-NOTES.md) is rewritten per release).
- **Temporary workarounds are registered debt, never silent markers.** Any
  `TEMPORARY WORKAROUND` comment in `src/` must carry a row in
  [docs/temporary-workarounds.md](docs/temporary-workarounds.md) — id,
  owning issue, added-in, invocation contract, review-by — and
  `tests/contract/temporary-workarounds_test.sh` fails the build otherwise,
  including when a workaround grows a call site outside its registered
  contract (#768: the port-80 poke shipped ungated and untracked through a
  whole release train before a bench rig read its log line).
- **Probe/detect code stays side-effect-free.** Out-of-protocol requests to
  third parties (the browser-mimic port-80 class) fire only from the
  session-adoption layer, after validation, never per poll tick — a probe
  hit is not evidence of a TollGate, and a 30 s ticker turns any per-probe
  side effect into a poke loop against gateways already rejected (#768).

## Builds and releases on Nostr

CI ([.github/workflows/build-package.yml](.github/workflows/build-package.yml))
cross-compiles every push, packages `.ipk`/`.apk` per architecture,
uploads each artifact to multiple Blossom servers, and announces it as
a Nostr event. Agents can fetch builds without GitHub access using
`nak`.

**Publisher pubkeys** (release events are signed by CI; two keys are
live depending on which pipeline ran):

- GitHub Actions (historical, through 2026-08-27):
  hex `5075e61f0b048148b60105c1dd72bbeae1957336ae5824087e52efa374f8416a`,
  npub `npub12p67v8ctqjq53dspqhqa6u4matse2uek4evzgzr72th6xa8cg94qxks7ks`.
  The secret is unrecoverable from GitHub (write-only), so nothing new
  will ever publish under it.
- Nostr CI / ngit (from #410 onward):
  hex `6cfc53c04bda7d58dd4dd0471d66f6a4ea7d3e123e78006e0e0c1abc1208ac0d`.
  A dedicated CI release key, deliberately not the maintainer key.
  Filter by `-a` on **both** keys (or rely on the `n`/`v`/`c`/`A` tags,
  which are publisher-independent) to see the full release history.

**Relays**: `wss://relay.damus.io`, `wss://nos.lol`,
`wss://nostr.mom`, `wss://relay1.orangesync.tech`,
`wss://relay2.orangesync.tech`

**Event kinds**:

- **`1063`** (NIP-94 file metadata) — one per published package.
  Tags: `url` (one per Blossom mirror holding the file), `x`/`ox`
  (sha256), `filename`, `n` (package name, `tollgate-wrt`), `v`
  (version: git tag like `v0.5.0`, or `<branch>.<height>.<sha>` for
  branch builds), `c` (release channel: `stable`, `beta`, `alpha`,
  `dev`), `A` (architecture, e.g. `aarch64_cortex-a53`, `mips_24kc`,
  `x86_64`), `format` (`ipk` or `apk`), `compression` (`none` or a
  `upx-*` variant).
- **`30078`** — transient per-arch build coordination between CI jobs;
  deleted with a kind `5` after the release events publish. Not useful
  to consumers.

**Fetching with nak** — single-letter tags (`n`, `v`, `c`, `A`) are
relay-filterable; multi-letter tags (`format`, `compression`) must be
filtered client-side with `jq`:

```bash
# Latest stable builds for one architecture (both publisher keys)
nak req -k 1063 \
  -a 5075e61f0b048148b60105c1dd72bbeae1957336ae5824087e52efa374f8416a \
  -a 6cfc53c04bda7d58dd4dd0471d66f6a4ea7d3e123e78006e0e0c1abc1208ac0d \
  --tag n=tollgate-wrt --tag c=stable --tag A=aarch64_cortex-a53 --limit 10 \
  wss://relay.damus.io wss://nos.lol

# All artifacts for a specific version
nak req -k 1063 \
  -a 5075e61f0b048148b60105c1dd72bbeae1957336ae5824087e52efa374f8416a \
  -a 6cfc53c04bda7d58dd4dd0471d66f6a4ea7d3e123e78006e0e0c1abc1208ac0d \
  --tag v=v0.5.0 --limit 50 wss://relay.damus.io wss://nos.lol
```

Download from any `url` tag (they're mirrors of the same blob) and
verify the file's sha256 against the `x` tag before using it.
