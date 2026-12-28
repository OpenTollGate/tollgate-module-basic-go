- **Open-WiFi upstream admission rule.** New `src/openwifi_source` package that
  decides whether a network may be used as an upstream, given the position that
  the network is never trusted: nothing is admitted without an authenticated,
  verified tunnel to the operator's exit — not even an open access point. Within
  that precondition, admission requires a genuinely open network or a venue
  consent record fetched from the venue's own HTTPS origin, with resale
  deny-by-exception and an absent expiry always refusing. The package performs
  no I/O and is not yet wired into the detector or the gateway manager
  ([#1313](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1313)).
