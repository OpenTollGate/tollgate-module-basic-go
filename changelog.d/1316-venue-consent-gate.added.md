- **Venue consent records and the tunnel precondition.** An `upstream_wifi`
  manifest entry can now name the venue's published consent record
  (`consent_url`) and the WireGuard interface that carries its traffic
  (`tunnel`). Joining such a network requires a TLS fetch of the record with no
  redirects, a matching unexpired SSID, a non-denying resale policy, and a
  handshake on the named tunnel within three minutes. `auto_approve_consented`
  removes the per-venue click for `per-session` entries and nothing more: it
  cannot admit an unnamed network or rescue an expired record. Entries without
  `consent_url` keep the previous behaviour exactly
  ([#1316](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1316)).
