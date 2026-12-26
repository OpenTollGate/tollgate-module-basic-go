- **MPTCP bonds now bring up their LAN-client datapath without an external
  proxy.** The built-in Shadowsocks-over-MPTCP client serves TPROXY and loopback
  SOCKS5 listeners and dials the active peer with Go's `SetMultipathTCP(true)`;
  it supports both classic password and OpenMPTCProuter `base64-key`
  credentials (`mptcp_bonding.key_format`). The credential is kept only in
  memory (never on disk, in a shell script, env or state file), and
  `apply_command` keeps the external-proxy seam. Disable cleans up endpoints,
  policy routes and steering; the in-process listeners stop with the bond.
