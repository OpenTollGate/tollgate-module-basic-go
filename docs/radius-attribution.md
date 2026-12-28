# RADIUS server attribution

The RADIUS server package in `src/radiusserver/` is derived from
[tollgate-auth](https://github.com/Amperstrand/tollgate-auth) by Amperstrand
(MIT License, Copyright (c) 2025 Amperstrand), which demonstrates Cashu ecash
as a RADIUS credential, live at nodns.shop. Adapted for
tollgate-module-basic-go under the same MIT license, with the module's
zero-dependency constraint and tollwallet settlement pipeline.

## What was taken, and from where

| Derived from tollgate-auth | Where it landed here |
|---|---|
| The concept and PAP flow: Cashu token in the RADIUS credential field, redemption, `Session-Timeout` derived from sats | `src/radiusserver/` auth handler |
| Token compaction to fit the 253-byte RADIUS `User-Password` limit (`docs/radius-token-size.md`) | `src/radiusserver/` token compaction |
| Test-mint-only default and SSRF hardening posture (`testMintPattern`, never `.*`; private/local mint IPs blocked) | `src/radiusserver/` mint validation |
| Replay/reused-token rejection as the acceptance boundary | `src/radiusserver/` auth handler |

Nothing was imported as code. tollgate-auth's implementation lives under
`internal/` packages that Go forbids importing externally, and its RADIUS
binary is wired to its own sessiond, ledger, operator, and wallet — all of
which this module replaces with its own primitives (`tollwallet`, the
session-grant ledger, `config_manager`). The files in `src/radiusserver/`
that are derived rather than inspired carry the preserved MIT license header
on top of the file.

## License interaction

This repository is licensed GPLv3. tollgate-auth is MIT, which is
GPL-compatible: MIT-licensed material may be incorporated into a GPLv3 work,
and the MIT copyright notice and license text stay attached to the derived
files. The combined work distributes under GPLv3; the derived portions remain
available to their author's terms. See [LICENSE](../LICENSE) and the headers
on the derived files.

## Reference deployment

tollgate-auth runs the reference deployment at `nodns.shop` (UDP 1812,
RadSec TCP 2083). Its repository also documents operational constraints this
module inherits — most importantly
[`docs/radius-token-size.md`](https://github.com/Amperstrand/tollgate-auth/blob/main/docs/radius-token-size.md),
which is why full Cashu tokens cannot be sent as a raw RADIUS PAP credential
without compaction.
