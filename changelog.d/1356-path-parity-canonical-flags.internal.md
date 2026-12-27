- **`path-parity` compares like with like.** The repro-check job now builds
  both paths — the clean-root host build and the cloud-lab Docker image — with
  the one canonical flag recipe (`packaging/build-env.sh go_ldflags`: Version,
  GitCommit, BuildTime, GitBranch) and the digest-verified pinned Go, so
  "identical binaries" means identical to what the release lane ships. It used
  to compare two builds made with ad-hoc flags (`-s -w -X main.version=<VERSION>-r0`,
  a no-op stamp in the service module) while labelling them canonical.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
