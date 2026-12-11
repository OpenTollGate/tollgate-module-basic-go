- **The provider-funded float ledger reports a lower bound and says so.** The
  new `src/uplinkfloat` package evaluates a reseller's position as pure
  arithmetic over a snapshot: outstanding ecash (issued minus operator
  holdings), coverage (provider balance plus holdings), a `Policy`-buffered
  solvency test, and `TopUpNeeded`, which answers how much provider balance
  closes both the solvency gap and a forward-horizon commitment at once without
  ever going negative. Holdings are unobservable — local proofs versus the
  mint's record — so `Report` states outright that coverage is a lower bound and
  `ReportAgainst` carries the signed drift against an externally observed count
  instead of claiming a reconciled balance; a count that is long against the
  observation downgrades `LowerBound` rather than pretending the two agree.
  Snapshots that cannot be interpreted (holdings above issuance, coverage
  overflow) are refused with a typed error rather than clamped. No network, no
  persistence, no clock.
  ([#1304](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1304))
