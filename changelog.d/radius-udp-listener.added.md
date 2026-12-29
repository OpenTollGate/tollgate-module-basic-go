- **The opt-in RADIUS responder now has a real UDP listener, still off by
  default.** `src/radiusserver/server.go` (plan item B5) adds `Start`, which
  returns no server and no error when `radius.enabled=false`, binds
  `127.0.0.1:1812` when no listen address is set (a non-loopback address is
  always an explicit operator choice), and serves Access-Requests and
  Accounting-Requests through the B3/B4 handlers. Rate-limited, unknown-NAS,
  undecodable, unauthenticatable and unsupported-code datagrams are dropped
  without a response, exactly as RFC 2865 §3 and RFC 2866 §3 require, and the
  read loop never faults on one bad packet. Concurrency is bounded: when every
  handler slot is occupied a datagram is dropped rather than queued, because a
  NAS retransmits anyway. `secrets.go` adds the per-NAS secrets file — one
  `<network> <secret>` per line, longest-prefix match on the datagram's source
  address, refusing any file readable by group or others — and `ratelimit.go`
  a bounded per-source token bucket whose map cannot grow without bound. No
  secret or token is ever logged. `src/radius_wiring.go` wires it into boot
  behind the config flag with the wallet and merchant as the settlement seams;
  `Merchant.RedeemRadiusToken` redeems through the same in-flight duplicate
  guard the portal path uses, so one note cannot reach the mint twice (#639).
  A RADIUS startup failure is logged and never fatal: an optional responder
  does not take the money path down with it.
