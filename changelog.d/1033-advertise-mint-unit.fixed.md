- **The advertisement now carries the unit a mint actually issues, not only the
  unit it is priced in.** `MintConfig` distinguishes `unit` (what the mint
  issues, as declared on the wire) from `price_unit` (what the operator charges
  in), and `CreateAdvertisement` used to read only the latter. On a satoshi mint
  those are the same string, so nothing noticed. On a hashpool-style mint they
  differ: `price_unit` is `sat` while the mint issues an opaque per-epoch unit
  such as `hash_0219004a47ba57c5ab411ac50c223c287ff673385c09141108549da9d413213bbd_1883276439067173`,
  so the gateway advertised a satoshi mint while pricing in ehash and no token a
  miner held could match it.

  The tag now uses `unit`, falling back to the canonicalised `price_unit` when
  `unit` is empty. An empty `unit` still means a satoshi mint, and a config that
  spells it `sats` still cannot put `sats` on the wire — every deployed config
  behaves exactly as before.

  This is also the ESP32 interop question in one field: the ESP32 advertises its
  wallet's unit verbatim (`nucula_wallet_unit()` into the same tag), so a gateway
  that rewrote the unit disagreed with it before the first request.

  Three tests pin it: an epoch unit is advertised in full, an empty mint unit
  still advertises `sat`, and a gateway serving both a satoshi and a hashpool
  mint offers both units rather than dropping one. Reverting the fix turns the
  first and third red again.
