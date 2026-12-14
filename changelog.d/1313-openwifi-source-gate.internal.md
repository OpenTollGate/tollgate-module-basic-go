- **Open-WiFi upstream admission rule.** New `src/openwifi_source` package that
  decides whether a network may be used as an upstream: a genuinely open
  network, a venue whose own HTTPS origin publishes a consent record the
  operator declared, or a map entry carrying a verified owner claim. Resale is
  deny-by-exception — only an explicit `deny` refuses, and the parsed
  `ResaleSource` records whether permission was stated or presumed — while an
  absent expiry always refuses. Unverified password entries are refused by rule,
  `venue` scope is refused pending a containment rule, and the package performs
  no I/O. Not yet wired into the detector or the gateway manager
  ([#1313](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1313)).
