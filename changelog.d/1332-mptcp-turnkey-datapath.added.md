- **MPTCP bonds now bring up their LAN-client datapath without an external
  applier.** The default transport renders an Xray TPROXY inbound + loopback
  SOCKS inbound and a Shadowsocks outbound with `tcpMptcp`, validates and
  installs it root-only (`0600`) with backup/restore of any pre-existing config,
  and enables/restarts the stock `xray` service on peer switches (restoring its
  prior UCI enabled state on disable); `apply_command` keeps the external-proxy
  seam. The bind password never appears in a shell script,
  environment variable or state file, and the disable path stops the proxy and
  removes/restores the owned config alongside the endpoint, policy-route and
  steering teardown.
