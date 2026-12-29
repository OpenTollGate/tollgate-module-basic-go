- **RADIUS Accounting-Requests are now recorded as ledger-compatible
  entries.** `src/radiusserver/accounting.go` (plan item B4) verifies the
  RFC 2866 §3 Request Authenticator over the raw datagram, maps
  `Acct-Status-Type` Start/Stop/Interim-Update to the existing ledger's
  `accounting_start`/`accounting_stop`/`accounting_update` events, extracts
  the subject MAC (normalized `Calling-Station-Id`), session id, octet
  counters, session time, NAS IP/identifier and terminate cause, and returns
  the signed `Accounting-Response`. An unauthenticatable, undecodable,
  wrongly-typed or unusable request is dropped with an error and **no
  response** (RFC 2866 §3), never a half-recorded session; a sink failure
  likewise drops the request so the NAS retransmits instead of the server
  acknowledging data that was lost. `src/radiusserver/ledger.go` adds
  `JSONLLedger`, the append-only 0600 JSONL sink whose field names and event
  strings are byte-compatible with the existing ledger, so the same tooling
  reads either. The decision path stays pure — the sink is injected — and
  nothing here logs a secret or a token. No listener starts yet (that is B5).
