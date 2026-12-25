- **The gitleaks triage of #764 is on the config, and the full-history scan is
  clean.** The verdicts of #764 — a baseline scan of 2026-10-08, 89 findings in
  24 groups — are carried over to the `.gitleaks.toml` that #1288 made load again,
  and the 28 test lines committed since then are fingerprinted, each section with
  its reason. Both scan lanes' full-history scans report 0; a new secret at any of
  those paths is still reported
  ([#1289](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1289)).
