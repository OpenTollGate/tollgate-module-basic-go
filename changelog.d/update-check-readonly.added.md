- **The router can now tell an operator that a newer release exists, without
  being able to install it.** `version --check` reads the channel's release feed
  (`FreedomTechFeed/packages` `releases.atom`), compares it against the version
  the binary was built with, and reports one of `up_to_date`,
  `update_available`, `unknown`, `offline`, `no_release`, or `unsupported_target`
  over the existing unix-socket CLI envelope — never `:2121`, which is
  guest-reachable. The comparison is a port of `version_relation` from
  `99-tollgate-setup`, so `-g<hex>` describe suffixes and `rc4`-vs-`rc10`
  ordinals are handled; anything unparseable reports `unknown` rather than
  offering an update. The package imports nothing that can write or listen, and
  a fence test enforces that. **Nothing is installed, restarted, or touched on
  the wallet** — applying an update is a separate decision. The channel is
  `update.channel` (`stable` or `alpha`) in `config.json`.
