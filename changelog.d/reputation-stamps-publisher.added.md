- **The seller certifies and stamps its periods on a timer.** With
  `TOLLGATE_REPUTATION_RELAYS` set, the router publishes the current and next
  period's certificates immediately after the keys are ready and then hourly,
  submits each certificate's id (with a nonce) to OpenTimestamps's
  aggregators, asks the calendar for the proof on later runs, checks the block
  header against mempool.space and blockstream.info, and publishes the NIP-03
  kind-1040 proof beside the certificate. `TOLLGATE_REPUTATION_PUBLISH_SECONDS`
  overrides the interval for tests/operators.
