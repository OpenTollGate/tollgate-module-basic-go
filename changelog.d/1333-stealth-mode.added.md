- **Generic stealth mode hides the TollGate guest SSID.** The new
  `stealth_mode` schema boolean (default `false`, editable, non-secret) is
  exposed through `tollgate config schema/get/set/save/apply` and the
  schema-driven admin board Settings page. The applier sets `hidden=1/0` only
  on the TollGate guest AP sections (including adopted stock APs labelled
  `tollgate_2g_open`/`tollgate_5g_open`) and leaves private-management APs and
  STAs untouched; compare-and-converge means the default writes nothing. Docs
  state that a hidden SSID is obfuscation, not security.
