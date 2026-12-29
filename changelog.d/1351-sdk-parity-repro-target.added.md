- **`scripts/repro-test.sh sdk-parity` proves the OpenWrt SDK package ships the
  normal build's bytes.** Every earlier target only showed a lane agreeing with
  itself (`binaries` compared two normal builds, `apk` two SDK packages); none
  compared the two. The new target builds the SDK package in one clean root and
  the binaries in another, unpacks the package (`.apk` with the apk-tools of the
  same digest-pinned SDK image, `.ipk` with tar) and requires each of the three
  payload binaries to equal the normal build — three comparisons or a failed
  run. `TG_PACKAGE_FORMAT=apk|ipk` selects the SDK era; it is also a choice of
  the `Reproducibility check` workflow's `packages` job.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
