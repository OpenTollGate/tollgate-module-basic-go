- **The MPTCP bond can steer a non-gated LAN without weakening the portal
  gate.** `mptcp_bonding.trusted_steering_cidrs` names additional IPv4 client
  networks (such as a managed private LAN) whose forwarded TCP enters the
  TPROXY proxy without an NDS mark; local/LAN destinations and the bond peer
  still bypass steering. Captive-portal guest networks stay on the NDS-marked
  `steering_cidr` rules so pre-authentication traffic never gets a free tunnel.
- **Bond reconciler learns already-up uplinks at startup.** The detector's
  initial interface scan now seeds the bond sink with existing up interfaces,
  so a router that boots with both STAs already associated does not stay
  unconfigured until a link flaps.
- **Guest SSID renaming also covers adopted stock APs.** `ssid_suffix` /
  `private_ssid_operator` now converge the same discovered guest AP sections
  stealth mode uses (including `default_radioN` sections labelled
  `tollgate_2g_open`/`tollgate_5g_open`).
