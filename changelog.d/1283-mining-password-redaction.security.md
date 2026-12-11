- **Protect mining pool credentials in CLI configuration reads.** Redact the
  Stratum password, report whether it is set, and preserve the stored password
  when a redacted configuration is saved without a replacement.
  ([#1283](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1283))
