- **Venue rule wired into candidate selection, relay retry, and guest default.**
  The admission rule now demonstrably gates `findKnownCandidates` (and the
  reseller and fallback selectors), with tests that drive the selector rather
  than the rule alone; entries without a `consent_url` keep #1264's behaviour.
  `upstream publish` retries the same signed event up to three times instead of
  minting a second one, and defaults to the router's guest SSID when no SSID is
  given so the admin board can publish with one button
  ([#1316](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1316)).
