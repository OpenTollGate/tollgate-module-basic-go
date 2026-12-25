- **Nested MPTCP bond secrets are redacted and preserved on save.**
  `tunnels[].private_key` is now blanked by `config get`, reported in
  `secret_set`, and kept when a wholesale `config save` sends it back empty, the
  same contract `password` and `peers[].credential` already follow.
