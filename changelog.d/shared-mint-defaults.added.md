- **One shared default mint list, declared as a versioned artifact.**
  `config/mint-defaults.json` (revision 1) is now the single declaration of the
  production default mints; `defaultProductionMints()` carries exactly its
  contents. Previously the list existed only as a compiled Go table, so the exit
  side (`fr34aky/fips-exit`, which compiles in no mints at all) could advertise a
  set that never met the router's.

  Every entry is stored in the form `tollwallet.normalizeMintURL` produces, which
  is normative for this file: **a consumer whose own canonicaliser disagrees
  changes, not the file.** That rule matters because the two projects disagreed
  in two ways that are both silent — fips-exit keeps `:443`, we strip it, and
  we normalise a pathless mint to `/` while it strips the trailing slash. Two
  spellings of one custodian meant two wallets with two keyset counters, which
  is the defect class behind #375 and #480.

  Tests pin the artifact: it must be canonical under `normalizeMintURL`, carry no
  test mints, hold no duplicates, fold a table of adversarial spellings
  (`:443`, mixed case, `//`, userinfo, query, fragment) to one identity, and keep
  genuinely distinct mints apart. A guard-can-fail test proves those checks
  reject the spellings they exist for.

  **This is an endorsement, not just a convenience:** a default list means an
  operator who never opens the config trusts these mints. It was already true on
  this side; the decision record states it plainly. The exit's advertised
  `terms.mints` still wins over the default at purchase time, and an empty
  intersection is still refused.

  The exit half needs `fr34aky`'s agreement — its empty default is deliberate —
  so this lands one end of a shared contract, documented in
  `docs/architecture/shared-mint-defaults-decision.md`.
