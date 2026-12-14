- **Map discovery as a suggestion source.** `tollgate upstream discover`
  subscribes to kind `38787` near the operator-supplied
  `upstream_wifi.location_geohash` on the configured `discovery_relays` and
  lists only networks the consent manifest already names. Entries are
  suggestions: no credential is carried, nothing is joined, and an undeclared
  network is not surfaced at all. Discovery is off unless both a location and a
  relay are configured ([#1316](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1316)).
