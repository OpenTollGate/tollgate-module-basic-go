- **Every release lane ships the CVM daemon.** The GitHub `compile-binaries`,
  `package-ipk` and `package-apk` jobs, the ngit stage-1 lane and the shard
  templates compiled and staged two binaries while `packaging/Makefile` requires
  three (`PREBUILT_CVM`): every SDK package lane died at `package/compile`
  ("prebuilt CVM daemon not found") and every hand-assembled `.ipk` shipped no
  daemon at all. All lanes now build and stage `tollgate-cvm` (and its init
  script where the payload is assembled by hand), and the build-contract fence
  judges every workflow step and generator template: a step that stages one
  contract binary must stage the whole set.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
