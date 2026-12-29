- **The build-contract fence no longer mistakes prose for a carrier.**
  `scripts/check-dangling-replace.sh` and `scripts/release-check.sh` matched the
  carrier hint on the words "go build" inside comments (and an `echo`), although
  neither builds a shipped binary, so the pre-commit carrier-coverage leg failed
  on main. Both carry the fence's documented `# contract-exempt:` line with
  their reason.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
