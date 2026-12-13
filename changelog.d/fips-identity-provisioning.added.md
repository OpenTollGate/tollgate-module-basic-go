- **The router can unify its FIPS and merchant identities deliberately.** New
  `tollgate identity status`, `adopt-fips` and `provision-fips` commands show
  the merchant npub, the FIPS npub and the derived `fd…` address, and perform
  the one-way key migration: adopt the existing FIPS key as the merchant key
  (keeping the mesh identity), or provision the merchant key as the FIPS node
  key (keeping the merchant identity). Both back up before writing, and a boot
  check warns when the two keys differ. The commands do not publish a
  `d=fips-exit` advert: a matching key does not make a TollGate an exit.
