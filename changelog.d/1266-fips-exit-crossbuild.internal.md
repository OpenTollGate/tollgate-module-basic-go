- **The fips-exit consumer's cross-builds are fenced.** `src/fips_exit/` was
  covered by no check: `build-purity.sh` builds only the main binary, so a cgo
  import there would compile on amd64, pass every test, and fail when the
  package is built for a router. The new fence derives its architecture list
  from the release matrix (variants included: `GOARM=7`, `GOMIPS=softfloat`) and
  asks Go whether the cgo-disabled build drops any file, because a cross-build
  alone does not catch `import "C"` with no `C.` symbol.
  ([#1266](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1266))
