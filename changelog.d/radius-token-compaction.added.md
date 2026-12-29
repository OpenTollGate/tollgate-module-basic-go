- **Cashu tokens now fit in a RADIUS credential.** `src/radiusserver/`
  gains token compaction (plan item B2), derived from Amperstrand's
  tollgate-auth size analysis with the MIT notice preserved on the file:
  `CompactToken` drops the NUT-12 DLEQ blocks that make a V4 token ~378
  octets — a client-side mint-honesty check that redemption does not need —
  so a single-proof token fits the 253-octet `User-Password` limit.
  `DecodeToken` summarizes a token (mint, unit, amount, proof count) without
  exposing secrets; `SplitToken`/`JoinSplitToken` implement the 200/178 split
  for tokens whose mint URL is too long to fit even compacted. Because the
  module keeps its zero-external-dependency rule, this includes a minimal
  definite-length CBOR codec that preserves map key order and unknown fields,
  refuses indefinite lengths/tags/floats, and bounds recursion and declared
  collection sizes so a forged header cannot exhaust memory. Verified against
  real CDK-produced tokens: re-encoding a token with nothing to strip
  reproduces CDK's CBOR byte for byte. 100% statement coverage, two fuzz
  targets green.
