# Public ingress — Architecture Decision

## Status: Decided (2026-12-29)

Publishing one local service to the internet without renting a VPS is split
across three components. `tollgate-module-basic-go` owns the **diagnosis**, the
**declared intent** and the **status view**. It never renders, never forwards
and never issues a certificate.

## Background

`tollgate ingress status` ([docs/ingress-reachability.md](../ingress-reachability.md))
answers whether the line can be reached directly. Knowing the answer is not the
same as publishing a service, and the module cannot do the publishing itself:
`ddns-scripts` uci sections, `config redirect` sections, provider API calls,
certificate issuance and the external probe all belong to components that
already own them. Making this module a second writer of any of those would give
a uci section two writers and a certificate flow two clients.

## Decision

Three owners, one writer per uci section:

| Component | Owns | Does NOT do |
| --- | --- | --- |
| **this module** (`src/ingresscheck`, `src/config_manager/ingress_intent.go`, `tollgate ingress status`, `tollgate ingress plan`) | the router-side **diagnosis** (can this line be reached directly at all), the **declared publish intent** (`config.json` `ingress` section, emitted by `tollgate ingress plan --json`), and the combined **status view** | write `ddns-scripts` uci, write `config redirect`, install nft rules, open a listener, call a DNS provider, request a certificate |
| **conwrt** (`ddns` use case + `port_forward.py`) | the `ddns-scripts` uci section and the `config redirect` forward — the single writer of each | diagnose the line, decide whether a probe proved anything |
| **OpenTollGate/tollgate-ingress** | the provider/DNS/certificate path and the **external probe** that writes `/etc/tollgate/ingress-external.json` | write either uci section, act as the diagnosis |

The module has no credential in the intent: the provider's password/token stays
in the renderer's own protected storage. `ingress.service.update_url` is a URL,
not a secret.

## The intent

`config.json` gains a default-disabled `ingress` section:

```json
{
  "ingress": {
    "enabled": false,
    "service": {
      "hostname": "", "provider": "", "update_url": "", "wan_interface": "",
      "ip_version": "", "protocol": "", "external_port": 0,
      "internal_address": "", "internal_port": 0, "tls": ""
    }
  }
}
```

`enabled` defaults to **false** and is opt-in. `provider` is one of the five
ddns-scripts services conwrt already maps (`cloudflare`, `duckdns`, `noip`,
`dynu`, `desec`) or `custom` (which requires an https `update_url`).
`ip_version` is `ipv4|ipv6|both`, `protocol` is `tcp|udp`, `tls` is
`none|operator_supplied|request`. `enabled` is a confirmation field: the board
requires an explicit operator confirmation to write it.

An upgrade or reinstall cannot enable ingress. A legacy config has no `ingress`
key and unmarshals to the disabled zero value; migration deliberately does not
populate the section, because recording a declaration the operator never made
would be worse than leaving it empty.

## `tollgate ingress plan --json`

Emits one intent object for a sibling to consume and apply. Read-only: no uci
write, no nft rule, no listener, no provider call. Refusals are errors — a
disabled declaration, an unresolvable target, a reserved port, a live listener
conflict or `admin_access=loopback-only` all refuse rather than emit a partial
plan.

The emitted object carries a `recheck` notice field that travels **inside** the
document. That is deliberate: a rail enforced only at emit time is advisory. The
sibling renderer must **re-check every rail against live state at apply time**,
because the internal service may have moved to another port, the hostname may
have been re-pointed, or the intent itself may have been hand-edited since it
was emitted.

## Refusal rails

Checked on the **resolved target** and the **bound socket**, never as string
compares on the config object:

1. **Reserved ports.** A resolved target or a published port that is `:2121`
   (the TollGate discovery API), `:8090`/`:8443` (the admin board) or
   `:8080`/`:443` (LuCI) is refused by name. The target is resolved first — a
   check over the `internal_address` string would pass on a name that points at
   a reserved port.
2. **No shared listener.** The published service must not share a listener with
   the admin board or LuCI. This is checked against the listeners the router
   actually answers on right now (`uhttpd.main`/`uhttpd.admin` `listen_http`/
   `listen_https`), so a router that moved LuCI to a non-standard port is still
   refused, and the refusal names the owner.
3. **`admin_access=loopback-only` cannot enable ingress at all.** An operator who
   declared that nothing off the router may reach the administration surfaces has
   already said this router does not trust off-router peers; a published service
   could not be operated. Clear `admin_access` first.
4. **An unresolved or loopback target is refused.** An address that resolves to
   nothing is not a target; `127.0.0.1`/`::1` is a router-local service, not one
   to publish.
5. **A disabled declaration emits nothing.** An empty intent a sibling might
   apply is a refusal, not a plan.

The rails are **not** wired into boot-time config validation: nothing acts on
the section at boot, so a half-written enabled section is refused at plan time
with a precise reason rather than blocking the router from starting.

## State display

`tollgate ingress status [--json]` renders the declared intent beside the
reachability verdict. Neither half is upgraded into the other: the intent is
what the operator DECLARED, the verdict is what an external probe PROVED. A
reachable line is not a permission to publish, and a declared intent is not
reachability — the status view never prints a "reachable" claim that no
completed external probe supports. A declaration that cannot be published yet
carries the first rail that refuses (or the reachability verdict that blocks
it) as `plan_refusal`.

## Explicitly out of scope

ACME issuance, fallback WireGuard/FIPS ingress, Nostr discovery hints, and
multi-ingress failover. This module is not an ACME client and does not discover
its way around a CGNAT line.

## Related

- [docs/ingress-reachability.md](../ingress-reachability.md) — the diagnosis and
  its states
- [docs/architecture/nodogsplash-port-2121-decision.md](nodogsplash-port-2121-decision.md)
  — why `:2121` is a reserved port
- [docs/architecture/default-ui-and-entry-port-decision.md](default-ui-and-entry-port-decision.md)
  — which listener owns `:8080`/`:443`
