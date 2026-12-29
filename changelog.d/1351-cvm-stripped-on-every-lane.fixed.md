- **`tollgate-cvm` is built stripped (`-s -w`) on every lane, like its two
  siblings.** It was the one contract binary compiled without `-ldflags`, so it
  carried ~3 MB of symbols; the OpenWrt SDK happened to strip it during
  packaging (rstrip → sstrip: 12.2 MB → 9.1 MB on `mipsel_24kc`) while the
  normal build and the SDK-free `.ipk` lane shipped it whole. With the SDK no
  longer rewriting binaries, the recipe strips it itself, so all three lanes ship
  the same, smaller daemon. `scripts/build-sdk-package.sh` also builds it once
  (an unconditional duplicate of its stanza ran twice).
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
