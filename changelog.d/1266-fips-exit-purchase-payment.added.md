- feat(fips-exit): `POST /` on the purchase listener now requires a Cashu token and
  refuses with `402 unpaid` when one is absent or the configured `PaymentVerifier`
  will not vouch for it. The verifier is an injected interface, so `fips_exit` gains
  no wallet dependency and the cross-build fence stays honest.
