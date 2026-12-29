- **Document the proposed opt-in RADIUS server and its protocol boundary.**
  Plan item C4 records the config defaults, source-network secrets, PAP
  settlement/accounting flow, composed-profile limits, and outstanding router
  acceptance gates. Hostapd WPA2-Enterprise uses EAP rather than top-level
  RADIUS PAP, so no working wireless integration or physical evidence is
  claimed. The guide links the implementation and attribution PRs and keeps
  enablement explicitly off by default.
  ([#1409](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1409))
