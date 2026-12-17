- **The management subnet no longer moves on a re-run.** The auto-selected
  private /24 (including the random collision fallback) is persisted in
  `tollgate.private_subnet`, and a provisioner can pin it with
  `TOLLGATE_PRIVATE_SUBNET`. The operator's `tollgate.private.ipaddr` still
  wins. A version bump that re-runs the setup keeps the bridge address and its
  DHCP clients instead of drawing a new subnet. The offline
  `tests/uci-defaults-private-subnet_test.sh` covers the operator pin, the
  persisted prefix, the provisioner value, the fresh-setup draw, and the
  re-run.
