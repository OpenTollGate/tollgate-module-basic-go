# Update detection

TollGate tells the operator when its release channel carries something newer
than the version this router runs. It **detects and reports only**: nothing
here installs, upgrades, restarts or reloads a service, writes anything under
`/etc/tollgate`, or opens a listener.

That boundary is structural rather than a promise. `src/updatecheck` cannot
reach a filesystem write, a process spawn or a listener without failing
`TestPackageImportsNothingThatCanWriteOrReload`, which inspects the package's
own import set and refuses `os`, `os/exec`, `syscall`, `net.Listen` and
friends. Applying an update is a separate, gated change; this one is the
read-only half.

The daemon-side half needs its own fence, because an import scan cannot see the
wiring. `TestUpdateCheckWritesNothing` drives a full check cycle and compares a
seeded directory byte-for-byte; `TestDaemonUpdateWiringWritesNothing` parses
`src/main.go` and refuses a write, process spawn, service reload, listener or
`/etc/tollgate` literal **inside** `startUpdateChecker` — the function where a
careless "cache the answer on disk" would land. A file-wide scan of `main.go` is
not usable: that file legitimately listens, execs and reads elsewhere, and the
first cut of this test went red on ten unrelated calls.

Three properties keep the test from passing vacuously. It binds "starts a
checker" to the identifier that received `NewChecker`, so constructing a checker
and never starting it fails. It refuses write verbs by name as well as by
import path, so `config_manager.SaveIdentities(...)` is caught, not just
`os.WriteFile`. And it is anchored on the function's existence and on a real
call site, so a rename or a stub fails instead of quietly disarming it.

It is a **tripwire, not a proof**. A syntactic scan does not follow an indirect
write, so it cannot see a write reached through a helper declared elsewhere in
package `main`, a function value (`f := os.WriteFile; f(...)`), a path assembled
by concatenation, or a package-level variable whose value was computed in
another function. Those gaps are covered — where they are covered at all — by
the import fence in `src/updatecheck` and by the byte-for-byte cycle in
`TestUpdateCheckWritesNothing`; this test exists so the wiring itself cannot
drift away from the shape those two prove.

## Where the answer comes from

**Source: `https://github.com/FreedomTechFeed/packages/releases.atom`**

The feed is the repository the packaging ownership map designates as the
shipping authority, so "newest release" means the newest thing that can
actually be installed on this router — not the newest tag anywhere in the
source history.

Three candidate sources were measured before choosing, and two were rejected
on evidence:

| Source | Measured | Verdict |
| --- | --- | --- |
| Atom feed | HTTP 200, `application/atom+xml`, 3805 bytes, carries `v0.6.0` and `v0.6.0-rc6` | **chosen** |
| GitHub releases JSON API | 60 requests/hour/IP | rejected: a fleet behind one NAT starves itself |
| Nostr kind-1063 (`n=tollgate-wrt`) | 133 events on `relay.damus.io`, 300 on `relay2.orangesync.tech`, every one channel `dev` plus a single rc; **the `stable` channel returns zero** | rejected: a Nostr-only detector could never fire |

The feed is verified rather than trusted:

- one `http.Client` with a 15-second timeout, one GET per check;
- the response **must** be `application/atom+xml` (parameters ignored). A
  captive portal answers HTTP 200 with an HTML login page, so a status code is
  not evidence that the source answered, and a body-only check is not enough
  either — an HTML page can carry an `atom` substring. Both directions are
  tested: wrong content type with a parseable body is a refusal, and the atom
  content type with an HTML body is also a refusal;
- at least one entry title must look like a release (`v` plus three numeric
  components);
- the body is capped at 1 MiB so a hostile or wrong response cannot exhaust a
  router's memory;
- any failure returns a `*FetchError` in one of four classes — `ErrOffline`,
  `ErrUnknown`, `ErrConflict`, `ErrNoRelease` — and **every one of them is
  reported as unknown, never as "up to date"**.

Two entries claiming the same version with different digests is
`ErrConflict`: an inconsistency the operator must see, never something the
parser resolves by picking the first title that parses.

## Channels

One axis, two values. The router follows the channel the operator selected;
the other is never fetched.

- `stable` — the newest title with no pre-release marker (`v0.6.0`).
- `alpha` — the newest title carrying `pre`, `alpha`, `beta` or `rc`
  (`v0.6.0-rc10`).

The setting lives at `update.channel` in `/etc/tollgate/config.json`, is
`stable` when the key is absent (an older config keeps working with no
migration write), and the config schema declares it with `Enum:
["stable","alpha"]` so the admin board renders a dropdown with no UI code of
its own. An unrecognised value is reported as an error rather than silently
coerced — a checker quietly following a channel nobody selected is the same
class of failure as reporting "up to date" from an unreadable source.

Changing the channel takes effect on the next check; no daemon restart is
required, because the checker reads the channel through a function rather
than capturing it at construction.

## The two version traps

Both were measured, and both fail in a way that never self-corrects.

### 1. git-describe suffixes

Feed-built binaries embed `v0.6.0-g9364f2e`. Compared raw, semver reads the
`g9364f2e` pre-release identifier as *later* than a bare `v0.6.0`, so every
router built from source would report itself **ahead** of the release it was
built from — forever, on every unit. `NormaliseVersion` therefore strips a
trailing `-g<hex>` before comparison.

### 2. Joined pre-release counters

The counter in `rc4` is numeric: `rc4` precedes `rc10`. Semver compares a
single identifier alphanumerically, so `v0.6.0-rc4` compares **greater than**
`v0.6.0-rc10` — the fleet would think rc4 was the newest rc ever published and
never offer rc10. `NormaliseVersion` splits a dash-joined counter into its own
dot-separated identifier (`rc4` → `rc.4`), which orders correctly.

`NormaliseVersion` applies, in this order:

1. trim, and strip a leading `v` or `V`;
2. strip a trailing `-g<hex>` git-describe suffix;
3. strip a trailing `-r<digits>` package revision (`0.6.0-r1`);
4. map the apk underscore spellings `_alpha`, `_beta`, `_rc`, `_pre` to their
   hyphen forms;
5. split a joined pre-release counter (`-rc4` → `-rc.4`);
6. refuse anything that does not reduce to `major.minor.patch` plus an
   optional recognised pre-release label.

Every step is load-bearing and each has a test that fails when it is removed
or reordered.

## Ordering, and what "unorderable" means

`CompareVersions(local, remote)` returns one of `Older`, `Same`, `Newer`,
`Unorderable`. It compares the normalised forms with
`golang.org/x/mod/semver`.

`Unorderable` is a verdict in its own right, **not** a synonym for `Same`:
branch builds of the form `branch.height.sha`, the `dev` sentinel and the
empty string are not release markers, and "we could not tell" must never be
rendered as "up to date". It is `Unorderable` when *either* side fails to
normalise.

## State machine

The checker holds one in-memory `Status` behind a mutex. Nothing is persisted,
which is what keeps this package outside the crash-consistency rules that
govern the wallet.

```
                       Start(ctx)
                           |
                    InitialDelay (60s)
                           |
              +------------+------------+
              |                         |
          CheckNow()                CheckNow()
              |                         |
        fetch + compare            fetch fails
              |                         |
   CheckedAt = now                  keep CheckedAt
   failures = 0                     Latest = ""
   wait = 24h ±10% jitter           UpdateAvailable = false
                                    wait = BackoffFor(failures)
```

- `Start(ctx)` returns immediately and runs the loop in a goroutine; only the
  first call starts one, and cancelling `ctx` stops it.
- `Last()` reports the cache and never touches the network.
- `CheckNow(ctx)` forces one live check and stores the result.
- Success caches for **24 hours with ±10% jitter**, so a fleet that booted
  together does not hit the source in lockstep.
- Failure backs off **1h → 6h → 24h**, where it stays: an offline router makes
  one attempt per step and never loops.
- A failure preserves the timestamp of the last **success** and clears the
  claimed latest tag. A stale tag beside a fresh error would read as a fresh
  answer.

Status fields: `current`, `latest`, `update_available`, `comparable`,
`channel`, `checked_at` and `error` (omitted when empty). `comparable` is
false whenever either side is not a release marker, and in that case
`update_available` is meaningless and must not be read as "no".

## How it surfaces

- `src/main.go` constructs one checker during boot, after
  `apiStartup.markReady()`, and hands it to the CLI server as the
  `UpdateStatusProvider` seam (modelled on `SetPeeringStatusProvider`).
- `src/cli` renders the block and a one-line summary. The summary says
  `UNKNOWN` for a failed check and for an unorderable pair, `not run yet`
  before the first check, and `up to date` only when the comparison actually
  succeeded and the router is current.
- `src/update_adapter.go` is the only place `updatecheck.Status` and
  `cli.UpdateStatus` meet: the CLI is a separate Go module that the root
  module already depends on, so it cannot import the checker back.

There is deliberately **no** HTTP route on `:2121`. That port is
guest-reachable — `30-backend-firewall.nft` admits it from `br-lan` and
`99-tollgate-setup` allowlists it in nodogsplash — so the answer is published
only over the `tollgate.sock` CLI socket, which the admin board reaches through
ubus.

### Operator commands

```sh
tollgate version            # cached answer; no outbound fetch
tollgate version --check    # forces one live check, then reports it
```

The default is the cached path on purpose: `tollgate version` is polled by
monitoring, and a live fetch on every poll is exactly what the rate-limited
API would have punished.
