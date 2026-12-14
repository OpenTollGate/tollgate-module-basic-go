- **Publish your own network to the map.** `tollgate upstream publish <SSID>`
  signs a kind-38787 event for an open network at the configured
  `location_geohash` and sends it to `discovery_relays`. The entry carries
  `security: None` and `captive: true` and has no way to express a credential;
  the management SSID is refused. Publishing an upstream venue's key is a
  separate, consent-gated path: it requires `publish: allow` in the venue's own
  record *and* an operator opt-in, and absence denies
  ([#1316](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1316)).
