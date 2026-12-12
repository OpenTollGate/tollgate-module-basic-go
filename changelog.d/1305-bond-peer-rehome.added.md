- **The MPTCP bond can list peers, rehome on health or price, and buy a
  per-session Cashu credential.** `mptcp_bonding.peers[]` supersedes the single
  `server` (a legacy config is synthesised into one peer); a pure selector ranks
  by priority, sats/GiB, and health with hysteresis, cooldown, and an hourly cap.
  A paid peer buys a Cashu token, receives an ephemeral Shadowsocks password and
  optional per-session endpoint, and never writes the credential to config or
  state. Kind-10021 `capability=bonding` adverts are discovered from Nostr relays
  and direct URLs, merged with static seeds, and rejected unless the bonding
  extension is exact. A failed candidate restores the previous peer; the
  transport stays external through an applier seam. ([#1305](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1305)).
