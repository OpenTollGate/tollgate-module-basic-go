- **The OpenWrt SDK package now ships exactly the binaries the normal build
  produced.** The SDK runs `rstrip.sh` over every package's install tree, and
  it handed every Go binary — already `-s -w` or not — to `sstrip -z`; all nine
  packaged binaries on `abef73c` (three arches × three binaries, both SDK eras)
  differed from the staged prebuilts (up to −3.1 MB) and `go version -m` could
  no longer read a packaged binary. `packaging/Makefile` now disables `RSTRIP`
  for this package alone, so every lane that copies `packaging/` — the local
  SDK script, the GitHub and ngit jobs, downstream feeds — inherits it, and
  the new `sdk-parity` repro target fences it with bytes. Release artifacts
  change once as a result (the packaged binaries are now the rebuildable ones).
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
