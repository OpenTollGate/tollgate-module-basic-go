# Admin Update Notification — Architecture Decision

> **Status: Proposed (2026-12-09).** This record proposes that a TollGate router
> detect that a newer `tollgate-wrt` release exists and surface that fact to the
> operator in the admin board, with no install action in the first slice.
> Acceptance is a maintainer action; the drafting account may not accept its own
> proposal.

**Applies to:** `tollgate-module-basic-go` (detection), `tollgate-captive-portal-site` (board),
`FreedomTechFeed/packages` (release source). Cross-repo contract — see "Cross-repo halves"
in `AGENTS.md`.

## Context

An operator running a router has no way to learn that a newer release exists. Today the
only paths are: notice a forum post, re-run the installer, or read the feed by hand. The
board already *displays* the installed version (`admin/src/routes/dashboard.tsx`, the
Tollgate card), but nothing compares it to anything.

Two facts constrain the design before any code is written.

### The release announcement channel is not the release channel

CI publishes each package as a NIP-94 kind-1063 event and mirrors the blob to several
Blossom servers (`AGENTS.md`, "Builds and releases on Nostr"). The obvious inference is
that a router should read kind-1063 to learn about releases. **Measured 2026-12-09, it
cannot:**

| Relay | events for `n=tollgate-wrt` | channels present | `c=stable` |
|---|---|---|---|
| `wss://relay.damus.io` | 133 | `dev` only | **0** |
| `wss://relay2.orangesync.tech` | 300 | `dev` 299, `rc` 1 | **0** |

Filtering `--tag v=v0.6.0` returns zero events on either relay. So a detector built on
kind-1063 would be a detector that can never fire — the worst possible failure mode for
this feature, because it looks healthy while being permanently silent.

The shipping authority is `FreedomTechFeed/packages` (`AGENTS.md`, "Cross-Repository
Engineering Ownership and Verification"): that repo owns the recipe, the pins and the
published `.apk`/`.ipk`. Its release feed is the right source, and it works:

```
GET https://github.com/FreedomTechFeed/packages/releases.atom
→ 200, application/atom+xml, 3805 bytes, entries: v0.6.0, v0.6.0-rc6
```

The atom feed is preferred over the JSON API specifically because the JSON API is rate
limited to 60 requests/hour per IP — a fleet of routers behind one NAT would exhaust it.

Kind-1063 remains the right *verification* surface (it carries the sha256 `x` tag), and
becomes available as a primary source once the stable channel is actually published
there. It is not primary today.

### A naive version comparison reports every router as ahead of itself

Two measured traps, both confirmed by running `golang.org/x/mod/semver` against real
strings:

1. **The git-describe suffix.** Feed-built binaries embed `v0.6.0-g9364f2e`, not the bare
   tag — `GO_PKG_LDFLAGS_X` sets `cli.Version=$(PKG_SOURCE_TAG)-g$(PKG_SOURCE_SHA7)`.
   `semver.Compare("v0.6.0-g9364f2e", "v0.6.0")` returns **+1**. An implementation that
   skips the strip reports *every* feed-built router as newer than the release it was
   built from, forever.
2. **Pre-release numeric ordering.** `semver.Compare("v0.6.0-rc4", "v0.6.0-rc10")` returns
   **+1**, i.e. rc4 sorts *above* rc10, because the pre-release identifier is compared
   lexically. Splitting `-rc4` into `-rc.4` fixes it: the comparison then returns **-1**.

Both traps are already handled correctly in this repository — in shell, by
`normalize_version` / `version_key` / `version_relation` in
`packaging/files/etc/uci-defaults/99-tollgate-setup` (lines 288-403), covered by
`tests/uci-defaults-setup-marker-order_test.sh`. Those functions return
`SAME|OLDER|NEWER|UNORDERABLE`.

**This decision therefore does not invent a comparison rule.** The Go implementation
ports that table, and is pinned by a test whose cases are taken from the shell test. A
second, independently-invented comparator is the drift class `AGENTS.md` ("Environment
truth and drift doctrine", rule 1: one declaration per fact) exists to prevent.

## Decision

1. **Detection runs in the daemon, exposed on the unix socket only.**
   A goroutine in `tollgate-wrt`, in a new `src/updatecheck` package following the
   `src/wan_health` precedent (no separate `go.mod`). It fetches the atom feed once,
   normalises and compares, and holds the result in memory behind a mutex.

2. **It does not persist state and does not touch money or access paths.**
   No writes under `/etc/tollgate`, no wallet access, no gate/NDS/valve interaction, no
   service reload. It is therefore outside the distributed-state rules in `AGENTS.md`
   ("Fund safety, crash consistency"). Cache 24 h with jitter on success; back off
   1 h → 6 h → 24 h on failure so an offline router makes one attempt per step and never
   loops.

3. **It is NOT exposed on `:2121`.**
   That port is reachable from the customer bridge: `30-backend-firewall.nft` admits it
   from `$tg_portal_if`, and `99-tollgate-setup` allowlists it in nodogsplash. Publishing
   "you are on version X, here is the artifact URL and digest" to every unpaid guest is a
   disclosure this feature does not need. The result is reachable over
   `/var/run/tollgate.sock` via the existing CLI, and the board reaches it through rpcd.

4. **The board reads it through rpcd, not a new API.**
   Two new `tollgate` ubus methods, `update_status` (cached) and `update_check` (forced),
   each a one-line shell-out in `openwrt/rpcd/tollgate` to a `tollgate --json update …`
   subcommand, following the existing `status)` / `health)` / `ui_links)` pattern. ACL:
   `tollgate.read`. Nothing is added to the `unauthenticated` group.

5. **The channel is operator-selectable, on the main config.**
   Decision 2026-12-09: routers follow **both** `stable` and `alpha`, with the operator
   switching in settings. This is one axis with two values, not two feeds.

   The setting lives on the main `Config` struct (`config_manager_config.go`), **not** on
   `InstallConfig`. `InstallConfig.ReleaseChannel` exists and defaults to `"stable"`, but
   it is dead: `InstallConfig` is absent from `GetConfigSchema()`, is not covered by
   `TestSchemaCoversAllConfigStructFields`, and no setter writes the field. A value there
   would never render in the board.

   On `Config` it costs almost nothing: `config_schema.go` already supports `Enum`
   (used for `log_level`, `metric`, the admin-bind and `entry_ui` fields), so the board's
   `schema-form.tsx` renders a dropdown with no new UI code, and `config_set` is already
   in the rpcd write ACL — no new method is needed to change the channel.

6. **`unknown` is a first-class state and never renders as "up to date".**
   The state machine is `ok | up_to_date | no_release | offline | conflict | starting |
   unknown`. `latest` is null with a `reason` when the feed is unreachable, and
   `checked_at` preserves the last successful check (0 = never).

   This mirrors an existing invariant: a wallet failure must not be reported as "no
   reachable mints" (the #1078 class). A router that cannot reach GitHub must say it does
   not know, not that it is current.

7. **No install action in this slice.**
   Detection and notification only. The apply step is a separate decision with a
   materially different risk profile — see "What must be true before this ships", item 5.

## Invariants

- The check is side-effect-free: no writes outside memory, no service reload, no wallet
  open. This also satisfies `AGENTS.md`'s probe rule ("probe/detect code stays
  side-effect-free") — a captive portal that returns HTML 200 must produce `unknown`, not
  a poke loop.
- The comparison rule is the shell table's rule. Any divergence is a bug in the Go port,
  not a design choice, and the ported table test is the fence.
- An unorderable local version (a branch build `<branch>.<height>.<sha>`, or the `dev`
  sentinel) never offers an update. It reports that it cannot compare.
- A content type other than `application/atom+xml`, or an atom document with zero
  release-shaped titles, is an error — never "no update available".
- Two conflicting published tags for the same version is a `conflict`, rendered as a
  warning, never offered. This mirrors `docs/release-trust-model.md`, where a digest
  conflict in an immutable channel is never legitimate.
- The channel selector is `stable` (no pre-release marker) or `alpha`
  (`pre|alpha|beta|rc`), matching the installer's existing channel vocabulary rather than
  introducing a third spelling.

## Alternatives rejected

- **Nostr kind-1063 as the primary source.** Rejected on measurement: zero `c=stable`
  events exist on the reachable relays (133 and 300 events sampled, all `dev` plus one
  `rc`). It remains the correct *digest verification* surface and can be promoted once
  the stable channel is published there.
- **The GitHub JSON releases API.** Rejected: 60 requests/hour per IP. Correct for the
  installer, which runs once per install; wrong for a fleet that polls.
- **Exposing the result on `:2121`.** Rejected: guest-reachable, and it publishes the
  installed version plus artifact URLs to unauthenticated clients.
- **Putting the channel on `InstallConfig`.** Rejected: dead field, not in the schema, not
  in the board, never written.
- **Letting the board construct artifact URLs itself.** Rejected: the repo has been bitten
  twice by tag-vs-version-vs-asset spelling differences, and arch alone does not identify
  an asset (`mips_24kc` is both `ath79/generic` and `ath79/nand`). The router resolves and
  the board renders what it is given.
- **A second, purpose-built semver comparator.** Rejected: a second declaration of a fact
  that already exists, and the existing shell version is the one with test coverage and
  field history.
- **Shipping the whole feature including apply in one change.** Rejected on the
  one-logical-change-per-PR rule (`CONTRIBUTING.md`) and because the apply step carries
  restart, session-loss and rollback risks that deserve their own review.

## Known trap: firewall fragment names no longer describe their contents

`31-admin-board-not-guest-reachable.nft` hardcodes `{8090, 8443}` and
`32-luci-not-guest-reachable.nft` hardcodes `{8080, 443}`. Under `entry_ui=board` the
board owns `8080`/`443`, so the *board* is protected by the fragment named for *LuCI*.

Do not rename them here — they are declared literals fenced by
`tests/contract/check-entry-ui-ports.sh`, and renaming is its own change. This note exists
so that nobody reasons about guest reachability from a filename.

## What must be true before this ships

1. The ported comparison table is pinned by a test whose cases come from
   `tests/uci-defaults-setup-marker-order_test.sh`, and the test can be shown to FAIL when
   the git-describe strip or the pre-release split is removed.
2. The feed fetch rejects a wrong content type, an empty release set, and a non-200 with
   distinct errors — proven by tests, not by reading.
3. A test asserts the check writes nothing under `/etc/tollgate` and reloads no service.
4. The board renders `unknown` for the offline state, proven in a mock-mode Playwright
   run. "Up to date" on an unreadable feed is a ship-blocker.
5. **Apply is a separate decision and is not approved by this record.** Before any install
   action is proposed, these must be answered:
   - A daemon must never open `wallet.db` while another process holds it — a lock at boot
     is a boot *failure*, not degraded mode (`AGENTS.md`, single-writer #504). Any
     in-daemon `apk add` collides with the postinst's own stop/start. An apply has to be a
     detached helper, sequenced after a drain.
   - Every apply ends every paid session: session state is process-local, and a restart
     closes NoDogSplash's authenticated clients — "the customer must buy again"
     (`src/merchant/startup_reconciliation.go`). The UI must show the active session count
     and offer defer-until-idle.
   - Rollback is effectively absent. `apk add pkg=<ver>` downgrades but pins
     `/etc/apk/world` so the router stops following the channel; `--force-downgrade` does
     not exist on 25.12; there is no 24.10 feed. `wallet.db` carries no schema/version
     marker, so a downgrade across a wallet-semantics change is unrecoverable.
   - Downtime is measurable, not hypothetical: 347 s to the first `:2121` accept with mints
     blackholed, 113 s refused (`src/startup_gate.go`).
   - The 24.10/ipk lane must REFUSE a feature update rather than offer one. 25.12/apk is
     the only feature target; era is detected by `command -v apk`, never by parsing
     `/etc/openwrt_release`.
   - `docs/architecture/wallet-integration-decision.md` states "Never auto-update
     on-device". That line was written about the wallet library pin, not the package. The
     operator must rule on whether it extends to a dashboard-triggered package update
     before that work is scheduled.

## Implementation slices

| Slice | Repository | Content | Gate |
|---|---|---|---|
| 1 | `tollgate-module-basic-go` | `src/updatecheck` (normalise, compare, fetch), `UpdateStatusProvider` seam, `version --check`, `update.channel` on `Config` + schema | ported table test, planted-drift proof, `make go-battery` |
| 2 | `tollgate-captive-portal-site` | `update_status` / `update_check` rpcd methods + ACL, dashboard InfoCard, settings section, 13 locales, mock-mode Playwright spec | offline rpcd guard, mock-mode spec incl. the offline state |
| 3 | `FreedomTechFeed/packages` | repin the module commit and re-vendor the board in **one** release carrying both halves | feed's own contract fences |
| 4 | `OpenTollGate/physical-router-test-automation` | router-side acceptance bound to artifact sha256 + source SHA | PRTA |

Slice 1 lands as a no-op by itself (nothing calls it) and slice 2 renders a card whose
calls fail until slice 1 ships — that is intentional and must be said in both PR bodies.
Slice 3 is the atomicity boundary: until the feed releases both halves together, the
feature is not real for an installed router.
