# Update check — decision record

## Status: Decided (2026-12-10)

The router gains a **read-only** release-update check. It reports what is newer;
it never installs, restarts, or touches the wallet. Applying an update is a
separate decision and is not implemented here.

## Context

There is no update-check code in this repo today. An operator running
`v0.6.0-rc4` has no way to learn from the router that the feed publishes
`v0.6.0`. The two facts needed to answer "is this current" already exist
elsewhere in the tree but were never joined:

- the running version, injected at build time (`cli.Version`, from `VERSION`);
- a channel-aware version comparator, in shell, in
  `packaging/files/etc/uci-defaults/99-tollgate-setup` (`normalize_version`,
  `version_key`, `version_relation`).

## Decisions

### 1. Source: `FreedomTechFeed/packages` `releases.atom`, not Nostr kind-1063

Measured before deciding: `relay.damus.io` returns 133 events and
`relay2.orangesync.tech` 300 for `n=tollgate-wrt` — **every one tagged `c=dev`**,
with a single `rc`. `c=stable` returns zero. A Nostr-only checker would be a
detector that can never fire: it would report "up to date" forever. That is the
worst possible failure for this feature.

The atom feed is the repo-designated shipping authority (see `AGENTS.md`,
cross-repository ownership), needs no auth, has no rate limit, and carries the
releases. The GitHub JSON API is 60 requests/hour/IP — a trap for the obvious
implementation, and not used.

Kind-1063 remains corroboration only, once the stable channel is actually
populated there.

### 2. A captive portal returns HTML with HTTP 200

The payload is accepted only when the content type is `application/atom+xml`
(parameters permitted) **and** at least one entry title matches
`^v\d+\.\d+\.\d+`. Anything else is `unknown` — never `up_to_date`, never
`no_release`. This is the `#1078`-class lie in a new costume and is the single
most important assertion in the package.

### 3. Comparison is ported from the shell, not reinvented

`version_relation` in `99-tollgate-setup` is already the authority, and already
has a test. Two traps it handles that a naive `semver.Compare` does not:

- Feed-built binaries embed a `-g<hex>` git-describe suffix. Raw
  `semver.Compare("v0.6.0-g9364f2e","v0.6.0")` returns **+1**, so every router
  would report itself ahead of the release it is behind.
- `semver.Compare("v0.6.0-rc4","v0.6.0-rc10")` returns **+1**, which is wrong.
  The pre-release label is split to `rc.4` / `rc.10` so ordinal comparison is
  numeric.

Unparseable versions — `<branch>.<height>.<sha>` dev builds, the `dev`
sentinel — are `UNORDERABLE` and report `unknown`. They never become an offer.

### 4. Read-only, and mechanically so

The package may not import `os`, `os/exec`, `syscall`, or anything that opens a
listener. `TestPackageImportsNothingThatCanWriteOrListen` enforces this by
parsing the package's own imports, so a future edit that adds a write fails the
suite rather than review. `TestOneCheckIsExactlyOneRequest` pins that one check
is one HTTP request. `TestFenceRejectsAWrite` proves the fence can fail.

This is why the feature is outside the AGENTS.md distributed-state rules: it
writes nothing, so there is no point of no return, no recovery path, and no
compensating action to define.

### 5. Exposure: the unix socket, not `:2121`

`:2121` is guest-reachable — `30-backend-firewall.nft` admits it from `br-lan`
and `99-tollgate-setup` allowlists it in nodogsplash. Publishing "you are on
version X, here is the URL and digest" to every unpaid guest is the easiest
wrong turn in this design. The status rides the existing
`/var/run/tollgate.sock` CLI envelope, behind an `UpdateStatusProvider` setter
modelled on `SetPeeringStatusProvider`, with a nil provider answering `unknown`.

### 6. Channel is one axis, configured, defaulting to stable

`update.channel` is `stable` or `alpha` (`UpdateChannelStable` /
`UpdateChannelAlpha`, declared once in `config_manager`). It lives in
`config.json`, not `install.json`: `InstallConfig` is not in
`GetConfigSchema()`, so a value there would never render in the admin board.
`InstallConfig.ReleaseChannel` and `.InstalledVersion` remain dead fields and
are left untouched — deleting them is separate cleanup, not this change.

An upgraded config that predates the field deserialises to `""`, which reads as
stable, so no migration write is needed for existing routers.

### 7. Backoff, so an offline router does not loop

Cache 24h ± jitter on success; back off 1h → 6h → 24h on failure; first attempt
~60s after startup. A router with no uplink makes one attempt per step, not a
tight retry loop.

## What this does NOT do

- **No install, no restart, no `sysupgrade`, no `apk add`.** All of that is
  blocked on a separate ruling.
- **No board UI.** The admin board is `tollgate-captive-portal-site`, a
  different repo; it needs its own PR once this status is available.
- **No `:2121` route, no new listener, no nft fragment, no packaging change.**

## Consequences

- The daemon gains one goroutine and one outbound GET per cache period. It is
  inert until a caller asks, and answers `unknown` whenever it cannot prove
  otherwise.
- `version --check` becomes a human-usable command and the wire contract the
  board will consume later.

## Verification

- 34 tests in `src/updatecheck`, including the frozen 3805-byte atom fixture.
- Planted-drift: removing the `-g<hex>` strip fails 4 tests; flattening the
  rc ordinal fails 3, including `TestPlantedDriftOrderAwareComparison`.
- Write fence: planting an `os.WriteFile` to `/etc/tollgate` fails the import
  fence and names the path.
- Not verified: nothing has run on a router. The checker has never been driven
  against the live feed from device hardware.
