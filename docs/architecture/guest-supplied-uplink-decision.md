# Guest-supplied paid uplinks — Architecture Decision

> **Status: Proposed (2026-12-10).** Nothing in this record is in force.
> Acceptance is a human maintainer action: the drafting account may not accept
> its own proposal. This PR changes documentation only, not Go behavior, portal
> behavior, configuration, routing, or payments. No real payouts are authorized.
>
> **Amendment 1 (2026-12-10): operator constraints.** A1 records the qualification,
> credential-lifecycle and exit-IP constraints incorporated into this initial
> proposal. It is a proposed decision, not a claim of deployed protection.

## Context

A guest could offer a phone hotspot or other authorized Wi-Fi uplink and receive
Lightning payments for connectivity actually used by the router. Submission is
an offer, not permission to change routes or spend funds.

This extends, rather than replaces, [Multi-WAN Bonding](multi-wan-bonding-decision.md):
its D1–D10 establish the bonded uplink as a TollGate upstream peer, the reseller
relationship, metering and enforcement boundaries, and proxy-terminated transport.
Its amendment also contains D11. Those decisions remain Proposed; this record
neither accepts them nor duplicates their protocol. A hotspot supplying an
underlay is **not automatically a TollGate peer**: the remote bonding service and
local guest supplier are distinct counterparties, costs and accounting boundaries.

### Existing primitives and missing composition

- [`src/lightning/`](../../src/lightning/) resolves a Lightning address through
  LNURL-pay discovery and an invoice callback. The inspected entry point is
  `GetInvoiceFromLightningAddress`; arbitrary encoded LNURL-p intake is not
  thereby proved supported. Its URL validation is prior art, not proof that a
  new guest-controlled payout endpoint is safe.
- [`src/tollwallet/`](../../src/tollwallet/) exposes `MeltToLightning` and
  quote/melt interfaces. These are payment primitives, **not** a per-guest,
  per-accounting-window exactly-once settlement service.
- [`session.go`](../../src/upstream_session_manager/session.go) owns IP-keyed
  upstream sessions, usage tracking and renewals; [`pricing.go`](../../src/upstream_session_manager/pricing.go)
  handles pricing options, metric/step-size budget checks and trust policy.
  This is the existing upstream purchase path, not guest hotspot postpaid debt.
- [`connector.go`](../../src/wireless_gateway_manager/connector.go) already joins
  a client AP using a station interface (`mode=sta`, `network=wwan`). Its UCI
  error handling avoids exposing credential-bearing arguments/stderr. Existing
  SSID logging and persistent wireless configuration still require a dedicated
  secret-lifecycle review before reuse for guest offers.
- [`src/bond_apply.go`](../../src/bond_apply.go) applies or flushes bond endpoint
  configuration and registers reconciliation. It does not implement a guest
  offer admission policy, a no-leak guarantee, or usage-based supplier payment.
- [`paymentjournal`](../../src/paymentjournal/README.md) already provides a
  durable single-writer intent/reservation state machine, including unknown
  outcomes and paid-but-fee-unresolved holds. It does not send funds or make
  existing session metering durable. Reuse its guarantees where appropriate;
  the window meter, bindings and authoritative reconciliation adapter remain
  missing integration work.

There is no demonstrated end-to-end guest-offer intake, safe credential deletion,
comparative admission, durable guest-usage settlement, public window ledger, or
qualified tunnel-only isolation path in these seams. Existing Wi-Fi joining and
bonding must not be presented as evidence that those features ship.

## Decision

All MUST statements below are **proposed acceptance requirements**, not present
implementation claims.

### D1 — An explicit, revocable offer

The guest submits LNURL-p or a Lightning address, a price, exactly one billing
metric, optional `npub`, SSID and password through a TLS-protected portal.
The offer receives an immutable version and opaque local identifier. Validate
input, payout destination and bounds before association or any monetary action;
resolve payout URLs under an explicit SSRF policy, not unrestricted router access.
An optional npub is not proof of AP ownership or publication consent. No Nostr
private key is requested. Offer changes apply only to future windows.

**Rejected:** automatic purchase from any visible SSID, or interpreting possession
of credentials as operator spending approval. Discovery establishes neither
consent, performance nor a safe price.

### D2 — Credentials are the single biggest risk

SSID/password and any reusable access material are **secrets**. They MUST NOT
appear in logs, error payloads, analytics, shell traces, public dashboards or the
accounting ledger. Redact at every boundary; do not rely on a UI-only mask.
Use least-privilege storage and a narrowly privileged association service; protect
runtime/UCI copies and backups, and document retention and deletion limits on
flash. No plaintext HTTP submission or credentials in URLs is acceptable.

The portal prominently recommends a **dedicated hotspot and dedicated password**,
not the guest's home/shared Wi-Fi credentials. It must offer “Stop selling” and
“Delete stored credentials” instructions and controls. Stop revokes admission,
ends routing and closes the current accounting window; deletion removes reusable
local copies without erasing accrued financial obligations. Explain how to rotate
the hotspot Wi-Fi password **after disconnecting/stopping sale**, because deletion
on the router cannot revoke a copied password. Rotation/revocation must prevent
future reuse, including after restart.

**Rejected:** retaining credentials indefinitely for convenience, logging SSIDs
as harmless labels, or promising secure erasure of every flash copy. A retained
credential can outlive the sale; a dedicated password limits that exposure.

### D3 — One explicit metric and price per offer

Use the ADR-157 / [TIP-01](https://github.com/OpenTollGate/tollgate/blob/main/TIP-01.md)
`metric` and `step_size` vocabulary, together with
[TIP-02](https://github.com/OpenTollGate/tollgate/blob/main/TIP-02.md)'s
`price_per_step` and explicit price unit, not a new “bandwidth price” field. The executable vocabulary in `pricing.go` is
`milliseconds` or `bytes`. A per-minute offer is `metric=milliseconds` with
`step_size=60000`; per-byte uses `metric=bytes` with an explicit positive step
size (one for a literal per-byte price). State the currency unit alongside every
price. ADR-157 is a requested alignment reference, not a new numbered record
allocated here; its precise source/revision must be pinned before implementation.

Exactly **one** metric applies to an offer version: never time plus bytes.
Persist the accepted price and rounding rule with the window. Use bounded integer
arithmetic, accumulate fractional entitlement without rounding each sample up,
and reject overflow, missing units, zero step size and unsupported currencies.

**Rejected:** comparing raw prices across different units or charging both time
and volume. Cheap-looking numbers are meaningless without their denominator.

### D4 — Measure first; qualify against the incumbent and operator objective

Before carrying customer traffic, the router MUST measure the candidate through
its own isolated path: usable throughput, latency, loss, reliability and total
cost including tunnel and settlement costs. Compare against a recent incumbent
baseline under comparable load. Record the objective, sample freshness, confidence
and admission reason. Missing or inconclusive evidence refuses admission.

An operator-declared minimum service floor and budget are mandatory. Refuse an
offer that violates them or is worse under the chosen multi-objective policy.
A **slower but cheaper or more reliable** link can qualify; speed alone is not
the verdict. Continue measurement, use hysteresis, and stop use on revocation or
failed health/isolation checks. If hardware cannot probe without disrupting the
incumbent, refuse unattended admission rather than silently stealing its radio.

**Rejected:** a blanket “slower than incumbent means reject” rule, provider speed
claims, RSSI-only ranking, or price-only admission. None establishes useful
connectivity for the operator's selected objective.

### D5 — Measured usage, zero use means zero payment

Attribute each billable window to one offer version and uplink. Split windows at
route/price changes; bonded paths need separately attributable usage, not the
same aggregate byte count credited to every provider. Proposed byte accounting is
customer payload at the router's per-uplink attribution boundary before tunnel
encapsulation, both directions, excluding control, probes and tunnel overhead.
Retransmission treatment and attribution must be qualified before publishing a
price. Time accounting is measured active forwarding intervals with eligible
customer traffic, not merely association, standby availability or wall-clock
uptime; the activity interval granularity remains a blocking measurement.

No customer use means zero billable usage and zero payout, even if a probe ran or
LNURL imposes a minimum invoice amount. Persist subminimum accrued debt and any
rounding remainder; never invent usage to meet an invoice minimum. On stop/delete,
retain that debt and provide a reconciliation/claim path. Payment fees are shown
separately from supplier earnings and bounded by operator policy.

**Rejected:** paying on connect, paying estimated offered bandwidth, or counting
health checks as sold traffic. These reward availability or testing, not usage.

### D6 — Durable accounting before the monetary point of no return

Write and sync a durable closed-window record **before payout**: stable window
ID, offer/version, private recipient binding, uplink attribution, counter epochs
and deltas, time range, metric/step size, price unit/rate, rounding remainder,
amount owed, fees/reservation and state. Persist metering checkpoints before route
or counter resets. A reset, missing interval or uncertain attribution is a hold
for reconciliation, never guessed usage or silent debt deletion.

Use a stable idempotency key scoped to operator ledger, offer version and window;
serialize workers and refuse conflicting rebinding. Reuse the payment journal's
intent/reservation pattern. Before external submission, durably bind the invoice,
payment hash, quote/provider operation ID and submission state. The point of no
return is the external monetary request: an error after it may mean paid.
`MeltToLightning` alone does not provide these window-level guarantees.

Recovery requirements:

1. Before durable intent: no send. After intent but before submission: revalidate
   consent to the accrued obligation, destination, budget and expiry.
2. After submitted/timeout/crash: mark unknown, retain reservation and liability,
   and query the authoritative wallet/mint quote and payment state using the
   **same** immutable identifiers. Do not fetch a fresh invoice and pay again.
3. Proven paid: durably record settlement and authenticated actual fee; retry
   only the local ledger/public-view completion. No second payment compensates
   for a failed dashboard write.
4. Proven unpaid final failure: preserve debt; a replacement attempt needs a
   durable link to that definitive result and a fresh valid operation under the
   same window obligation. Pending/conflicting/unavailable evidence stays held
   for operator reconciliation, with exportable private evidence, not blind retry.

[AGENTS.md's fund-safety rules](../../AGENTS.md#fund-safety-crash-consistency-and-distributed-transaction-invariants)
document real wallet-bricking incidents from reused deterministic outputs and
non-idempotent money paths. This proposal must not repeat that class of incident.
Wallet-internal atomicity is not atomicity across usage, payout and publication.

**Rejected:** a periodic in-memory payout loop, retry-on-timeout, or ledger-after-
payment ordering. A restart can otherwise lose debt or pay twice.

### D7 — Untrusted underlay, isolated customers and tunnel-only exit

Treat the guest AP, its DHCP/DNS and its upstream as hostile infrastructure.
It must not reach router management, private LANs or other customer segments.
Other guests' traffic must not become visible to the supplier as plaintext or
per-customer network identities. Customer traffic on this underlay must use an
authenticated encrypted tunnel to the selected VPS/proxy, with no direct-WAN
fallback. Scope includes IPv4, IPv6, DNS and UDP, route churn, boot, tunnel loss,
and restart. Unsupported traffic is blocked rather than sent directly.

Only traffic actually routed through the tunnel exits through the VPS IP. The
provider's public IP remains the **transport source**; the carrier and VPS can
observe underlay addresses and timing/volume metadata. Encryption does not make
that association disappear or promise anonymity/legal immunity. Underlay control
and tightly scoped router-originated health probes are explicit non-customer,
nonbillable exceptions; they may expose the provider IP to their destinations.
They must not create a general customer bypass or carry customer DNS queries.

A **separate guest-isolation research spike/PR** must establish the actual data
path and deployment gate, including tunnel failure and bypass observations.
This document is independently mergeable; deployment is not permitted until
that dependency proves the required isolation and no-direct-WAN behavior. No
isolation implementation or claim of current safety belongs in this docs PR.

**Rejected:** trusting a joined AP, equating NAT with isolation, or claiming the
provider IP has “nothing to do with” traffic because a bonding tunnel exists.

### D8 — A public read-only accounting view, not a public secret store

Propose a public, read-only window ledger suitable for a Grafana table/dashboard:
opaque window ID, interval, opaque uplink label, billing metric, aggregate usage,
amount owed, amount actually paid, explicit currency and settlement state. Show
unknown/pending/failed separately from paid and make corrections traceable rather
than overwriting history. Grafana reads a sanitized projection, never the wallet
or credential store; it cannot trigger payouts or modify offers.

Public amounts and uplink attribution are aggregate, not per-customer activity.
Use an opaque nonidentifying supplier label by default. Publishing an npub or
other guest identity requires **separate, explicit opt-in**; no such consent has
been given. A Lightning address, SSID, underlay IP or invoice is not a public
label. Credentials, customer identities, destinations, DNS, packet captures and
raw payment evidence remain private. Limit temporal/detail granularity to avoid
revealing individual customers; explain that already-public records cannot be
recalled. Identity-publication opt-in is proposed policy, not existing consent.

**Rejected:** dumping the internal journal into Grafana or calling an npub
“public anyway.” Financial transparency does not authorize identity linkage.

### D9 — Operator responsibility and honest terms notice

The operator decides whether to enable guest-supplied uplinks in their jurisdiction
and service arrangements. A consumer ISP/mobile plan **may** prohibit resale or
sharing; this is contract-specific, not a blanket claim. Do not encourage bypass
of those terms. Proposed concise demo small-print acknowledgement:

> “Only offer a connection you are allowed to share or resell. Your provider's
> terms and local rules may restrict this. An encrypted tunnel does not remove
> your responsibilities.”

**Rejected:** promising legality, anonymity or immunity through the VPS exit, or
claiming every consumer contract prohibits resale. Neither is supported here.

### D10 — Acceptance is not rollout

This record and its changelog are the entire change. Later work must separately
review portal/credential handling, measurements and admission, durable accounting
and wallet recovery, the sanitized public view, and the isolation dependency.
Use this repository for runtime/source contracts, the portal repository for UI,
and PRTA/labgrid for router-visible acceptance evidence. Initial experiments use
synthetic fixtures and no real payouts. Neither merging this proposal nor a green
Go battery enables selling, accepts the bonding proposal, or proves deployment.

**Rejected:** hiding implementation, new defaults or automatic payouts inside a
documentation PR. Each safety gate needs evidence before activation.

## Open questions this record does not close

| Question | Measurement or evidence that closes it |
| --- | --- |
| Which quality/cost thresholds and hysteresis admit a slower link? | Paired candidate/incumbent trials under load, repeated over time; publish confidence, cost model, minimum floors and operator-selected objective. |
| Can the radio probe without displacing current service? | PRTA/labgrid trials on supported hardware recording association, interruptions and rollback; refuse unsupported topologies. |
| What counts as an active time interval and a payload byte? | Controlled transfers, idle gaps, bidirectional traffic, retransmissions and route switches against an independent byte/time oracle; quantify rounding and attribution error before fixing interval size. |
| Can bonding attribute bytes once per supplier? | Compare per-path accounting with reconstructed payload under loss/retransmission and path changes; no activation until duplicate credit is excluded. |
| Are durability and payout recovery real on the target? | Restart and physical power-loss tests at every checkpoint/send/settlement boundary, disk-full and clock-reset tests, concurrent workers, ambiguous provider responses; prove one obligation paid at most once and debt never lost. |
| Which wallet exposes authoritative outgoing reconciliation? | Contract tests of quote/payment lookups, final-unpaid versus pending semantics and authenticated fees using non-value fixtures; hold unsupported adapters. |
| Are secrets revocable across every copy? | Synthetic-secret checks of logs, API errors, UCI, backups and permissions; stop/delete/restart tests followed by hotspot rotation and failed reconnection. |
| Is customer traffic tunnel-only and isolated? | Separate isolation spike/PR with captures and counters on both sides for IPv4/IPv6/DNS/UDP, tunnel failure, boot and route churn; demonstrate blocked direct fallback and scoped probe exceptions. |
| Does transparency reveal customer activity or guest identity? | Privacy review of sparse/single-customer windows, aggregation/delay experiments and explicit identity-consent UX; choose publication granularity and retention before enabling the view. |
| Are protocol vocabulary and intake compatible? | Pin the ADR-157 source/revision and TIP-01 revision; fixture-test minute/byte offers, currency conversion refusal and LNURL-p versus Lightning-address parsing. |
| Are the offered connections permitted? | Operator review of the actual provider terms and applicable local requirements; acknowledgement usability review, not a technical test or generic legal conclusion. |

## Consequences

A guest supplier can become an accountable paid underlay without pretending to
be the remote TollGate peer. The costs are sensitive credential custody, new
durable obligations, measured admission, and an independently qualified privacy
boundary. These are prerequisites, not optional polish. Existing lower-level
primitives reduce work but do not close the end-to-end safety gaps.

---

## Amendment 1 (2026-12-10) — operator constraints before initial publication

**Status of this section:** proposes constraints; it does not clarify accepted
production behavior. These were incorporated before the initial proposal commit,
so there is no earlier accepted text to supersede.

### A1.1 — Qualification is multi-objective

D4 deliberately rejects a speed-only veto. Slower-but-cheaper or more-reliable
links can qualify within explicit floors, budget and measured operator objectives.

### A1.2 — Credential lifecycle and truthful exit claims

D2 requires prominent dedicated-hotspot guidance, TLS intake, stop/delete controls
and password rotation after stopping. D7 limits VPS exit claims to tunneled
traffic and requires no customer direct-WAN fallback; metadata visibility remains.

### A1.3 — What is NOT in force

No guest-sale feature, offer schema, price, identity-publication consent, firewall
rule, isolation guarantee, Grafana deployment or payout has been enabled by this
record. The separate isolation spike is a deployment dependency, not a condition
for independently merging this Proposed document. Acceptance remains with a human
maintainer, and implementation/qualification remain future work.
