- **The retired-episode test lifts its `failDeauth` marker, so it stops
  handing the valve a spent close streak.** #857 lifted the marker at three
  sites that spend it; `TestUnmeterableEpisodeEscalatesAgainAfterItsSessionIsRetired`
  was a fourth, missed in the same file: its second episode ends with the
  deauth still refused, so the `closeGateCleanup` it registers could only
  log `cleanup: could not close the gate` and leave that MAC's abandonment
  for the next run — the same misleading line on every CI run that #857's
  own body set out to remove. Measured at `-count=10` it fired on all ten
  iterations while the package-global unconfirmed-closes count walked
  1 → 4 → … → 28. The marker is now lifted in a LIFO cleanup that runs
  before the gate cleanup, so the reconcile meets a working deauth: the
  same ten iterations emit no cleanup ERROR line at all, the counter grows
  only by the test's own two in-body episode spends (+2/iteration instead
  of +3, so no carry-over between runs), and each iteration is steady at
  1.62s
  ([#857](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/857)).
