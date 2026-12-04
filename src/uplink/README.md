# Experimental uplink evidence prototype — DO NOT MERGE

This package is an unfinished prototype, not an operational sales gate.
No production payment handler or advertisement publisher calls its policy.
Passing unit tests do not establish forwarding-path correctness or payment safety.

## Known blockers

- Binding a socket source address does not prove customer forwarding-path traversal.
  The current BoundDialer interface is not trusted path attestation; its Source
  method can only report an address. DNS currently uses the host resolver.
- Policy rejects missing or mismatched seller-selected `ExpectedPathID`. This
  is identity matching, not proof of actual packet traversal.
- Policies requiring entitlement now require `CheckEntitlement`; missing adapter
  or any adapter error denies sale. Tests use synthetic authority verdicts, not
  actual native-client reconciliation. The real authenticated expiry/allowance
  adapter remains unimplemented.
  Freshness rejects future observations (including
  clock rollback) and TTL values overflowing Go's duration representation.
- A non-null entitlement is not authenticated entitlement or settlement evidence.
- Bootstrap is not implemented. Requiring an already-working paid path for its
  first purchase would defeat zero-float bootstrap. A separate durable purchase
  state machine must distinguish control reachability from customer admission.
- No Rust adapter, production enforcement, advertisement integration, physical
  WAN-decoy test, real settlement, or crash-safe purchase recovery is implemented.
- Do not interpret existing code comments claiming path guarantees as evidence.

## Verification of the recovery checkpoint

`go test ./uplink/ -race -count=1 -cover` passed with 80.8% statement coverage;
`go vet ./uplink/` passed. These are package-only checks. The implementation was
written before its tests; this checkpoint is not claimed as original TDD.
Full repository battery, independent review and hardware acceptance remain open.

The native FIPS client remains dataplane owner. This package must not replace its
routing or firewall behavior. Future adapters must preserve native diagnostics
separately from independently measured delivery, and fail closed before new
payments when delivery cannot be established. Customer notices cannot enforce
that rule.
