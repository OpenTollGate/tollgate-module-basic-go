- **The RADIUS responder now decides who gets on.** `src/radiusserver/auth.go`
  (plan item B3) answers PAP `Access-Request`s with the derived
  tollgate-auth credential extraction (token in User-Name, in User-Password,
  or the 200/178 split reassembled), test-mint-only allowlisting that
  refuses to compile a pattern matching non-test mints and fails closed on
  private/local address literals, wallet redemption through a narrow
  `Redeemer` seam, and the merchant grant seam through a narrow `Granter`
  seam. `Access-Accept` carries `Session-Timeout` = the session's paid-through
  watermark minus now (omitted for byte-metered sessions); replay and any
  failed redemption are a plain `Access-Reject` — the responder never
  cache-accepts, so wallet spent-token rejection stays the source of truth.
  A grant that fails after a successful redemption rejects (never a
  phantom Accept) and the entitlement is journaled. On the merchant side,
  `Merchant.GrantRadiusCredit` is the third caller of the existing grant
  seam: pricing via `calculateAllotmentForUnit`, session and gate via
  `grantSessionAccess`, owed-grant recording on gate failure, and the
  watermark computed in one place. Also fixes the PAP transform's
  `User-Password` cap to 240 octets (the RFC's 128 would reject the
  ~230-octet compact token this server exists to carry; deployed servers
  accept up to the 253-octet attribute limit). Nothing listens yet — the
  listener lands in B5. Nothing logs a token or a secret.
