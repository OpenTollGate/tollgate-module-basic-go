- **Opt-in proof-of-work tariff and ehash settlement layer** (disabled by
  default; separate from the MPTCP/stealth baseline). New schema-backed
  `mining` config selects either a pure-Go Stratum V1 proxy that validates
  header shares against tracked jobs/difficulty and credits local session
  bytes/milliseconds through the normal merchant/NDS gate path, or a
  `stratum_v2` sidecar bridge that hands the Noise/ehash/CDK work to an
  external translator + `cdk-walletd` over AF_UNIX ([mining roadmap and
  ADRs](docs/MINING-ROADMAP.md)).
