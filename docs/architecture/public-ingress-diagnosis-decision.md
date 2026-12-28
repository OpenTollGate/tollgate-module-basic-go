# Ingress diagnosis — can this router be reached from the internet? (decision + scope)

## Status: Proposed (2026-12-28). Implementation PR: `src/ingresscheck/` + `tollgate ingress status`.

## The question

An operator may want to host something on a router they already own rather than
rent a VPS. The first question is not "how do we forward a port" — it is **"is a
public name pointed at this router even reachable?"**, and that question has a
different answer on every line.

## What this feature is, and is not

**Is:** a read-only classification of the router's public reachability, with an
explicit reason, surfaced through the CLI (and, through the rpcd bridge in the
portal repo, the admin board).

**Is not:** provisioning. It does not enable a port forward, write uci, request
a certificate, or probe the network. Two independent reviews of the original
plan (kimi-k3 and glm-5.3, both 2026-12-28) reached the same conclusion: the
provisioning half is already owned elsewhere, and a second writer is a defect,
not a feature.

## Ownership — one writer per fact

| Layer | Owner |
|---|---|
| Reachability diagnosis (this ADR) | this module |
| `ddns-scripts` uci rendering, provider map | conwrt (`ddns` use case) |
| `config redirect` (the forward) | conwrt (`port_forward.py`) |
| Port leases, DNS reconciler, provider adapters, external probe vantage | `tollgate-ingress` |
| Certificate issuance | delegated — the sibling that already holds the provider API access |
| Fallback WireGuard/FIPS ingress | `tollgate-ingress` |

The ruled feature — "DDNS name + TLS cert + narrow port forward for a chosen
local port" — is therefore **not deliverable by this module alone**, and the
module's honest contribution is the diagnosis, the declared intent, and the
status.

## States

| State | Meaning | Operator action |
|---|---|---|
| `direct_v6` / `direct_v4` | A global address exists **and** a completed external probe reached the router | none; publish the service |
| `cgnat` | WAN address is carrier-grade (RFC 6598) or private on **both families** while an external observer sees a different public address | ask the ISP for a public address, or use a relay |
| `no_global_address` | Every WAN address is link-local, ULA or private | nothing to point a name at |
| `inbound_unverified` | A global address exists but no probe has confirmed it | run a probe |
| `inbound_blocked` | A completed probe did **not** reach the router | the carrier or an upstream firewall is dropping inbound |
| `unknown` | The inputs could not be interpreted | fix the input, do not guess |

## The two rules that matter

1. **Only a completed, successful external probe may report `reachable`.** A
   global address is not evidence of reachability; DDNS is a name, not a route.
   A name behind CGNAT resolves and cannot be connected to.
2. **A failed probe outranks a plausible address.** If a probe ran and did not
   reach the router, the verdict is `inbound_blocked` regardless of how good the
   address looks.

## Why read-only is structural, not a convention

`src/ingresscheck/` follows `src/updatecheck/`: a test parses the package's own
non-test sources and fails the build if they import `net/http`, `os/exec`,
`syscall`, `os`, `path/filepath`, `database/sql`, or call `net.Listen`,
`net.Dial`, `WriteFile`, `exec.Command` and friends. A router that decides
whether it is publicly reachable must not be able to make itself so — the
guarantee is the import list, not reviewer diligence. Seven mutations were used
to prove the tests are non-vacuous (unverified-as-reachable, RFC 6598 check
removed, failed-probe fall-through, `net/http` import, TEST-NET-3 check removed,
IPv6 documentation check removed, `To4()` path disabled).

## "Globally routable" is a narrower set than it looks

The first version of `isGlobal` asked only whether an address was non-private,
non-loopback, non-link-local. That answers `true` for the **documentation
ranges** — `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `2001:db8::/32`
— and for `192.0.0.0/24`, `192.88.99.0/24`, `198.18.0.0/15` and `240.0.0.0/4`.
None of them is reachable from the internet, and a lab router or a test fixture
can genuinely hold one, so the feature would have answered "you have a global
address" for a line that cannot be reached — the exact silent-wrong answer this
package exists to prevent.

A second defect in the same function: **v4-mapped addresses** (`::ffff:a.b.c.d`)
are kept by `net.IP` as 16 bytes, and Go's predicates answer differently for the
mapped and the 4-byte form, so a carrier-grade or documentation address in
mapped form passed as global.

Both are fixed by running every IPv4 range test on `To4()` and by requiring
IPv6 to be global unicast outside `2001:db8::/32`. The test suite was rewritten
so its fixtures use genuinely routable addresses: the original fixtures used
`203.0.113.7` and `2001:db8::1` as stand-ins for "a public address", so the
tests were asserting the bug.

### Four further rounds, and what actually ended them

Cold review found the same class of miss four more times, and the fixes that
finally closed it were **structural rather than another entry in a list**:

1. **`2000::/3` is now enforced as the IPv6 base rule.** Go's
   `IsGlobalUnicast` is *not* that range — it is also true for discard
   `100::/64`, Teredo `2001::/32`, NAT64, `::ffff:0:0/96`, ORCHID and
   unallocated space. The comment had claimed `2000::/3` while the code applied
   the weaker predicate; that gap is how the earlier misses got in.
2. **The non-routable prefixes are a CIDR table**, checked with
   `net.ParseCIDR` / `Contains`. Five consecutive rounds of hand-written byte
   arithmetic produced a mask bug: `2001:10::/28` written as `v6[3] == 0x10` is
   a `/32` check, so `2001:1f::1` was reported reachable, and `2001:2::/48`
   written as a `/32` wrongly rejected the real address `2001:2:1::1`. A prefix
   string cannot be mis-masked.
3. **Fixtures now pin prefix EDGES, in both directions.** The earlier tests
   only probed the first address of each range, which is exactly why a `/32`
   standing in for a `/28` survived five rounds.
4. **`cgnat` no longer outranks a global address on the other family.** A
   dual-stack router behind carrier-grade IPv4 with a global IPv6 was told "no
   inbound connection can reach it" — false. CGNAT is only the verdict when
   neither family is globally addressed.
5. **Two exceptions in `192.0.0.0/24`:** `192.0.0.9/32` (PCP anycast) and
   `192.0.0.10/32` (TURN anycast) are globally reachable per IANA. Never a
   plausible WAN address, but "I cannot think of a case" is not "not routable".

The read-only fence went through the same process. It began as an identifier
list and was defeated three times: `import n "net"` (an alias defeated name
matching), `net.DefaultResolver.LookupIPAddr` (a method on a non-import
receiver), and `import . "net"` (a dot-import makes its names bare identifiers,
invisible to a selector walk). It is now AST-based, resolves aliases by import
path, refuses dot-imports outright, and refuses dangerous method names wherever
they appear.

**And the harness testing the fence had its own verdict problem.** Deleting a
dangerous name from it left the suite green, because every planted case was
already caught by an import rule — nothing exercised the name rule alone. The
planted sources now put each rule in exclusive territory (a locally declared
type whose method is `Dial`, and `os/exec.LookPath`, which only the import rule
can refuse). Both the real check and the harness call one `fenceViolations`;
the first version duplicated the rules and so tested the duplicate.

The lesson this ADR should carry: **a fence that cannot fail is decoration, and
a test of that fence is itself a fence.** Every one of these was caught by
mutation or by cold review, never by reading the code.


## Alternatives rejected

- **Having the module write `ddns-scripts` / `config redirect` uci.** Rejected:
  conwrt already renders both, and two writers on one uci section is the exact
  collision the module's own "refuse if another program owns the section" check
  exists to prevent.
- **Having the module run the external probe.** Rejected: `tollgate-ingress`
  already ships a synthetic probe and ingress agent; a second vantage is a
  second thing to operate.
- **Building ACME issuance in the module.** Rejected: duplicates
  `tollgate-ingress`'s DNS reconciler and is a subsystem of its own.
- **A boolean `reachable` without states.** Rejected: "false" cannot express
  "no address" vs "CGNAT" vs "blocked" vs "not checked", and those four lead to
  four different operator actions.

## Open (operator)

- Where the external probe result comes from (hosted vantage vs operator-supplied).
- Whether the module should declare publish intent at all, or only diagnose.

## Known gap in a sibling (filed there, not fixed here)

`conwrt/scripts/use_cases/port_forward.py` renders the forward but has **no
parity golden** — the golden set covers `ddns.sh`/`ddns-custom.sh` and nothing
for port forwarding. The forward path is therefore less proven than the DDNS
path, and that gap must close before the ruled feature can be called complete.
