- **The RADIUS wire layer exists as a pure, tested core.** `src/radiusserver/`
  now carries the RFC 2865 packet codec the opt-in RADIUS server builds on:
  encode/decode with strict TLV and length validation (trailing padding
  tolerated, truncation refused), Request and Response Authenticator
  computation (`MD5` per §3, wrong secret fails closed), and the PAP
  `User-Password` hiding transform (§5.2) capped at 240 octets — the largest
  whole block count inside the 253-octet attribute limit, rather than the
  RFC's 128, because a compact Cashu token is ~230 octets and deployed
  servers accept it.
  Nothing listens yet and nothing is enabled — this is the testable decision
  layer, written from scratch (no external RADIUS dependency), at 100%
  statement coverage with a decode fuzz target. It deliberately excludes EAP
  and therefore has no Message-Authenticator handling.
