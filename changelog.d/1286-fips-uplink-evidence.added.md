- **Experimental `uplink` and `fipspurchase` packages: local evidence, and a buy
  seam that never spends twice.** Neither is wired into a payment path or an
  advert publisher; this is a draft checkpoint, not a working reseller.

  `src/uplink` reads a local read-only envelope (proposed as UPLINK-01,
  OpenTollGate/tollgate#59) and answers one question: may a *new* paid sale
  start? It fails closed on stale evidence, a foreign boot or config generation,
  a future timestamp, an overflowing validity window, a mismatched
  seller-selected path id, an envelope whose `delivery_state` disagrees with its
  own `customer_path`, an absent entitlement validator or a validator error.
  Native diagnostics cannot raise the delivery state, and a customer notice is
  never consulted: withholding the sale is the enforcement.

  `src/fipspurchase` wraps the shipped `fips-exit-pay` after reading its source,
  not its prose: exit codes 0/1/2/3 are its constants, and `again: true` in the
  success answer means *this token bought it before*, which is the
  reconciliation signal for a lost answer. An intent is persisted (fsync, atomic
  rename) before the tool runs and the tool is never invoked without one;
  undecided or unrecognised outcomes reconcile with the same token and there is
  no code path that spends again. `Preflight` refuses an offer whose terms
  version is unknown, whose answering exit is not the one named, whose package is
  not sold at a positive price, which does not take cashu, or whose mints do not
  intersect the router's accepted list after canonicalisation.

  **Not verified:** nothing has run against a real exit, mint or mesh. Package
  ids and keys are checked against the tool's own shapes; token unit and face
  value are not, the mint is not consulted, bootstrap and its one-credit rule are
  not implemented, and no hardware test exists. `merchant.PurchaseSession` now asks
  the gate before it decodes a token, and a merchant with **no gate installed refuses
  every sale** — an enforcement bug that only closes the shop is recoverable, one
  that leaves it open takes money for nothing. A mutation that removes that call site
  turns the test red.

  The gate is **off by default** (`sale_gate_enforce`). That default is the whole
  reason this can ship: a router carrying this code with no evidence producer would
  otherwise refuse every sale, turning a missing file into an outage. When the flag is
  on, a gate that cannot be built is a **fatal boot error** — a router that would sell
  without being able to measure its own customer path must not reach the serving state.
  `sale_gate_relays` and `uplink_evidence_path` are its deployment inputs; the signing
  key is the merchant's existing identity, because a kind-5 deletion must be signed by
  the key that signed the offer. `docs/FIPS-PHONE-EXIT-SCOPE.md`
  records why a phone exit is an open feasibility question — the shipped
  `fips2go` exit node is a Docker container using `ipip6` tunnels and `ip_forward`,
  privileges a normal phone app does not have — and scopes one peer, one
  destination, measured from the peer, with no money. See
  `docs/FIPS-MINT-INVENTORY.md` for what each implementation accepts by default.
  ([#1286](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1286))
