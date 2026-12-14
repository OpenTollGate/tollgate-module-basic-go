- **A TollGate can issue reputation receipts to its buyers.** With
  `TOLLGATE_REPUTATION_SELLER=1` the router makes five 2048-bit RSA token keys
  per 30-day period (off the payment path), advertises them as
  `["tokens", "<period>", "<key set id>"]` plus TIP 11 in `tips`, and accepts
  a blinded token request on the purchase (`X-TollGate-Token-Keys` /
  `X-TollGate-Token`, or `token-keys`/`token` tags on the legacy kind-21000
  event). Signatures are returned as `token` tags and headers after the
  purchase settled, keyed by the token fingerprint so a retry gets the same
  signatures. `tollgate reputation keys` and `tollgate reputation certificate
  --period … --relays …` show and publish the period certificate. A signing
  failure never fails the purchase.
