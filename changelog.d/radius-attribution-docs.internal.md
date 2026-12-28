- **The RADIUS implementation now carries its provenance on its sleeve.** A
  new `NOTICE` and `docs/radius-attribution.md` record that the upcoming
  opt-in RADIUS server (`src/radiusserver/`) is derived from
  [Amperstrand's tollgate-auth](https://github.com/Amperstrand/tollgate-auth)
  (MIT, Copyright (c) 2025 Amperstrand) — the reference demonstration of
  Cashu ecash as a RADIUS credential. The doc scopes exactly what was taken
  (the PAP flow, token compaction for the 253-byte `User-Password` limit,
  the test-mint-only SSRF posture) versus what was rebuilt on module
  primitives, and explains how the MIT-licensed portions sit inside this
  GPLv3 repository. This lands before any derived code so the attribution
  cannot be separated from it.
