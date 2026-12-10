- **`tollgate version` reports whether the release channel carries something
  newer, and never installs it.** The router could not previously tell an
  operator it was behind. A read-only checker now fetches the atom feed of the
  feed repo that owns the packages (`FreedomTechFeed/packages`), compares it
  against the version the binary was built with, and reports the answer as a
  `update` block on the existing `version` command — cached for 24 hours, with
  1h/6h/24h backoff while the source is unreachable, and `unknown` rather than
  "up to date" whenever the comparison cannot be made. `tollgate version
  --check` forces a live check. Two version-ordering traps are handled
  explicitly: a `-g<hex>` git-describe suffix (which otherwise makes every
  feed-built router report itself ahead of its own release) and a joined
  pre-release counter (`-rc4` is split to `-rc.4`, without which rc4 sorts
  above rc10). The package imports nothing that can write, exec or listen, and
  a test enforces it. The release channel is operator-selectable at
  `update.channel` (`stable` or `alpha`) and defaults to `stable`. Nothing
  under `/etc/tollgate` is written, no service is reloaded, no listener is
  opened, and no route is added on the guest-reachable payment port.
  ([#1294](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1294))
