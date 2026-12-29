- **Deployment profile presets: the `venue` composition renders itself.** Plan
  item C2 adds `src/config_manager/deployment_profiles.go`, a pure renderer
  that composes the two opt-in planes the deployment matrix marks as proven
  in-repo: the RADIUS responder (Mode A, loopback) and an MPTCP bond uplink.
  `ApplyVenueProfile` overlays the preset onto an existing config without
  mutating it, so a caller can render a candidate and diff it before applying
  anything; `RenderProfile` returns the indented JSON an applier persists. The
  preset fixes two invariants: the RADIUS listener must be loopback (a LAN
  address is a deliberate Mode B decision that belongs to the `headend`
  profile, not a typo to paper over — decisions D3/D5), and the bond policy is
  always `guest_only`, so a broken bond can never take the operator's
  management access with it (D5). The bond relationship is validated with the
  same `ValidateMPTCPBondingIntent` the loader and `SetDotPath` use, so a
  preset that renders is guaranteed to pass validation when persisted. The
  renderer is pure — no socket, no file, no command — mirroring
  `mptcp_bonding`'s pure-decision/applier split; the existing
  `config_manager.SaveConfig` is the applier. `venue+roaming` (F1) and
  `headend` (E2) are named but refused explicitly until those items land,
  rather than silently rendering an incomplete config. No listener is started
  and no default changes: a config that never calls the preset is byte-for-byte
  unchanged.
