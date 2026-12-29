# Ingress reachability — can this router be reached directly?

`tollgate ingress status` answers one question, honestly:

> Can this router be reached directly from the outside, or is the line behind
> carrier NAT?

It is a **diagnosis**, and it is useful even when the answer is no. The opt-in
public-ingress feature ("publish one local service without renting a VPS") is not
deliverable by this module alone — see [Ownership](#ownership-this-module-does-not-publish-anything)
below — but every later decision depends on the answer this command produces.

## What it reads

Two sources, both already existing on the router:

| Source | What it provides | Who writes it |
| --- | --- | --- |
| `ubus call network.interface.wan status`, `…wan6 status` | the addresses the WAN interfaces carry | the router (netifd) |
| `/etc/tollgate/ingress-external.json` | the address an **outside** service reports seeing, and the outcome of an inbound connection attempt | a sibling component that owns the external probe (see [Ownership](#ownership-this-module-does-not-publish-anything)) |

The external record is optional and may be absent. Absent means *no external
evidence exists yet*; it is never read as a failure.

```json
{
  "echo":  { "ipv4": "81.169.145.7", "ipv6": "2a00:1450:4001:80e::200e" },
  "probe": { "completed": true, "inbound_ok": false, "reason": "connection timed out" }
}
```

## The verdict is a state, never a yes/no

`unknown` and `no` are different answers, and an operator acting on this
diagnosis has to be able to tell them apart. So the verdict is an explicit state
in one JSON object on stdout, **and** an exit status a shell can branch on:

| State | Meaning | Reachable |
| --- | --- | --- |
| `direct_v4` | a public IPv4 exists, the external echo agrees, and a completed probe connected back over it | **yes** |
| `direct_v6` | the same for a global-scope IPv6 address | **yes** |
| `cgnat` | the WAN address is RFC 6598 shared space (`100.64.0.0/10`), or a private address the external echo contradicts | no |
| `no_global_address` | only private, link-local, documentation or ULA addresses exist | no |
| `inbound_unverified` | an address exists but no external probe has completed | no |
| `inbound_blocked` | a completed probe says the inbound connection failed | no |
| `unknown` | the question cannot be answered from what was read | no |

Exit status is `0` for the two direct states and `1` for every other state — the
same contract as `tollgate ssl covers`, so a shell can branch on the verdict
instead of parsing prose. The reason is printed either way.

```console
# tollgate ingress status
reachable: no (cgnat) — the WAN address 100.64.12.7 is RFC 6598 shared space
(100.64.0.0/10): the carrier NATs it, so no inbound connection can be published
on this line
$ echo $?
1

# tollgate ingress status --json
{
  "success": false,
  "command": "ingress status",
  "state": "cgnat",
  "reachable": false,
  "reason": "the WAN address 100.64.12.7 is RFC 6598 shared space …",
  "wan4": ["100.64.12.7"],
  "external_record": "/etc/tollgate/ingress-external.json",
  "error": "this router is not directly reachable",
  "timestamp": "2026-12-28T21:48:19Z"
}
```

### The one hard rule

**`inbound_unverified` is not reachable.** A reachable verdict requires a
*completed external probe*. Specifically, none of the following is evidence:

- a plausible-looking public address;
- a successful bind on a port;
- a configured forward (port-forward, UPnP, NAT-PMP, DMZ);
- the absence of an error.

An address is a claim about where packets are *sent*. Whether inbound packets
*arrive* is a different question, and only a connection made from outside this
router answers it. A router whose line is CGNAT-blocked can bind any port it
likes and still be unreachable — which is exactly the case this command exists
to name.

The two direct states therefore require **all three** of: a global address, an
external echo that agrees with it, and a completed probe that reported success.
Anything less is `inbound_unverified`, `inbound_blocked` or `unknown`.

Two precedence rules matter on real lines:

- **A failing probe is reported, not masked.** When the probe completed and
  failed, the verdict is `inbound_blocked` even on a CGNAT line: the operator
  supplied evidence, and the command reports it rather than hiding it behind a
  generic NAT verdict. The addresses read are still in the JSON `wan4`/`wan6`
  fields; the reason text carries the probe's own failure reason.
- **A proven direct verdict in one family outranks the other family's NAT
  diagnosis.** A dual-stack CGNAT line (DS-Lite: private/shared IPv4 plus a
  native global IPv6) is genuinely reachable over v6, so a completed probe that
  the v6 echo confirms yields `direct_v6`. Without that probe the same line is
  `cgnat`, and a probe alone — with no agreeing echo — never outranks it.

### Which field a consumer should branch on

Branch on **`reachable`** (or the exit status), not on `state == "cgnat"`.
A line whose WAN address is RFC 1918 private space with no contradicting echo
lands in `no_global_address`, not `cgnat`, and it is just as unpublishable.
The state tells you *why*; `reachable` tells you whether anything can be
published at all.

## What this can and cannot prove

**Can prove** (from what it reads):

- that the WAN address is RFC 6598 shared space or a private address the echo
  contradicts — i.e. the line is CGNAT, and no inbound connection can be
  published on it at all;
- that only private/link-local/documentation/ULA addresses exist — i.e. there is
  nothing global to publish to (RFC 5737, RFC 2544 and RFC 3849 space is global
  unicast by every standard-library address test, so it is excluded explicitly
  rather than reported as publishable);
- that no external evidence exists yet (`inbound_unverified`), which is *not* a
  no and must not be reported as one;
- that an outside connection attempt completed and failed
  (`inbound_blocked`), when the external record says so.

**Cannot prove**:

- that inbound connections arrive, without an external probe having run. This is
  the whole point of the `inbound_unverified` state;
- anything about a *specific service*: the diagnosis is about the line, not
  about whether a given host:port behind it is listening;
- anything about the carrier's policy beyond the evidence collected: a CGNAT
  verdict says the address is not publicly routable, not why the carrier chose
  that;
- that a published service stays reachable: addresses and carrier policy change,
  and the verdict is a point-in-time reading.

### Inbound reachability is router/hardware-only evidence

The `direct_v4` / `direct_v6` states are the only ones this product treats as
proof, and they can be produced **only** by a completed external probe result.
No amount of local configuration, firewall inspection or interface reading can
substitute for it. On a router whose line is behind CGNAT, the honest answer is
`cgnat` and stop — there is no local workaround.

**NOT RUN.** No router or line has been probed as part of the change that added
this command. The states above are classified from supplied facts; the
classification is unit-tested against fixtures, and the external record is
produced by a sibling component that has not yet been built. Treat every verdict
as *unverified* until an external probe has actually run against the line in
question.

## Read-only by construction

`src/ingresscheck/` cannot write, run a process, or open a listener. That is
structural rather than a convention: `TestPackageImportsNothingThatCanWriteOrListen`
parses the package's own imports and fails if `os`, `os/exec`, `net`,
`syscall`, `database/sql` or their equivalents appear. The single exec-based
reader in the product lives in the command layer
(`src/cmd/tollgate-cli/ingress.go`), on the other side of that boundary, and it
runs `ubus call … status` and nothing else.

This command opens no listener, writes no uci, installs no firewall rule, and
touches no wallet.

## Refusal list

These are refusals, not defaults to be configured around:

1. **Never publish `:2121`** (the TollGate discovery API), the **admin board**
   (`:8090`/`:8443`), or **LuCI** (`:8080`/`:443`) on any WAN interface. The
   administration surfaces stay where they are.
2. **Never install nft rules at runtime**, and never write literal interface
   names into rule lines. Firewall state belongs to the image's packaging, not
   to a command that runs on a live router.
3. **Never emit a reachable state from a bind or a configured forward.** Only a
   completed external probe may do that.
4. **Never claim success when the line is CGNAT-blocked.** Say so and stop.

## Ownership: this module does not publish anything

Publishing one local service end to end needs three components, and this card is
only the first:

| Component | Owns |
| --- | --- |
| **this module** (`src/ingresscheck`, `tollgate ingress status`) | the router-side **diagnosis**: can this line be reached directly at all |
| **conwrt** (`ddns` use case + `port_forward.py`) | the `ddns-scripts` uci section and the `config redirect` forward — the single writer of each |
| **OpenTollGate/tollgate-ingress** | the provider/DNS/certificate path, and the **external probe** that produces `/etc/tollgate/ingress-external.json` |

One writer per uci section. This module emits no uci, no nft fragment and no
listener, and it is not an ACME client: those are the siblings' jobs, and the
declared-intent half of this work is tracked separately.

## Related

- [docs/architecture/nodogsplash-port-2121-decision.md](architecture/nodogsplash-port-2121-decision.md) — why `:2121` is the way it is
- [docs/architecture/default-ui-and-entry-port-decision.md](architecture/default-ui-and-entry-port-decision.md) — which listener owns `:8080`/`:443`
- `src/updatecheck/` — the read-only fence this package is modelled on
