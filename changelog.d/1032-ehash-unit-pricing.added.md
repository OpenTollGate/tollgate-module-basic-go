- **An epoch-denominated mint is priceable when the operator declares it, and
  refused when they do not.** A hashpool-style mint issues ecash in a per-epoch
  unit (`hash_…_<epoch>`), not sats. The pricing gate already compares a token's
  unit against the mint's configured `unit`, so an operator who declares it gets
  correct arithmetic; a sat token presented to that mint, or an epoch token
  presented to a sat mint, is refused rather than divided by a satoshi price.
  Tests pin all three directions, so the behaviour cannot regress silently while
  the wallet-side work lands.
