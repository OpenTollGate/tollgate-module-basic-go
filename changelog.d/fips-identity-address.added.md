- **The router identity exposes its FIPS mesh address.** `GET /identity` now
  carries `fips_ipv6`, derived from the merchant public key exactly as the fips
  daemon derives it (`0xfd` followed by the first 15 bytes of
  `SHA-256(pubkey)`). The operator can see whether the router's merchant
  identity and its FIPS identity are the same key before the deliberate
  `adopt-fips`/`provision-fips` migration.
