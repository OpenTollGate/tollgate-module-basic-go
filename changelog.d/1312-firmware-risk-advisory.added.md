- **Firmware-risk advisory on upstream scans and joins.** A scan record, and a
  successful `upstream connect`, now carry one advisory line when the AP's
  vendor prefix matches a family that commonly ships MediaTek's closed
  `mt_wifi` driver, linking the public advisory and the OpenWrt device list.
  The hint is a likelihood derived from the BSSID vendor prefix only, reports
  its basis, never affects selection or pricing, and is suppressed for
  TollGate peers, which already run the OpenWrt stack the advisory names as the
  fix. Nothing is sent, published, or probed to produce it
  ([#1312](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1312)).
