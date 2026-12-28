- **Provider-funded credit: a zero-balance uplink can now sell access.** When the
  router's own metered uplink is empty there is nothing to spend and the customer
  has no way to obtain ecash, so neither side can move value. `POST
  /provider-invoice` closes that gap by having the customer pay the *upstream
  provider's* own BOLT11 invoice from their own connection, while the router polls
  the provider's public invoice status and balance and grants once the credit has
  actually landed. It is `/ln-invoice` with the quote provider swapped — no second
  mint, no shared keysets, no keyset games. Settlement is explicitly not credit:
  a paid invoice grants nothing until the provider's balance has risen by the
  amount paid, an unrecognised status normalises to *not paid*, and the purchase
  record reaches `granting` durably **before** the grant so a restart reconciles
  to `grant_failed` rather than re-granting an additive allotment. The enabled
  feature stays live rather than wedging: invoice expiry is durable, an abandoned
  unpaid invoice is reconciled against provider status and balance before its
  single-flight slot is released, a paid-but-uncredited invoice ends in
  `credit_unresolved` after `credit_wait_seconds` instead of being expired, and
  terminal granted/expired history is archived so the 512-record active journal
  cannot permanently refuse new sales. `poll_interval_seconds` and
  `credit_wait_seconds` drive the retry hint and the bounded wait, and each
  request pins one live `provider_topup` snapshot so a runtime price edit cannot
  split bounds from MB conversion. Off by default
  (`provider_topup.enabled=false`): a disabled feature constructs nothing, opens
  no credential file and starts no goroutine. Amounts are integer micro-USD
  throughout and there is no default price, so an enabled configuration without an
  explicit one fails validation instead of silently pricing at 1. The decision
  record states what this does **not** do — offline redemption, with the
  N-router double-spend arithmetic written down — and that the accounting
  invariant's redemption-reporting wire does not exist yet. ([#1310](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1310))
