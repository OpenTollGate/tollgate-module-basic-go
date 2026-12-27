- **The gitleaks config loads again, in both scan lanes.** `.gitleaks.toml` had carried
  an empty allowlist table since 2026-10-26, and gitleaks 8.30.1 refuses to load such a
  config — every scan that read the file stopped before scanning. The table is gone, and
  one path allowlist covers the detect-secrets baseline, whose `hashed_secret` fields are
  digests. The full-history scan now runs and reports 68 lines; the triage of those is
  #764's
  ([#1288](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1288)).
