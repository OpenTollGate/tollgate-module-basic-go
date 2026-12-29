package mptcp_bonding

import (
	"fmt"
	"strings"
)

// PreflightScript performs read-only activation checks. It never adds or
// deletes endpoints, routes, rules, listeners, firewall state, or UCI config.
// A failed check leaves the ordinary direct-failover path untouched.
func (c *Config) PreflightScript() string {
	if c == nil || !c.Enabled {
		return ""
	}

	var b strings.Builder
	b.WriteString(applyPrologue)
	b.WriteString(`
# mptcp_bonding: read-only preflight
# No kernel or OpenWrt state is changed by these checks.
command -v ip >/dev/null 2>&1 || { echo "mptcp_bonding: preflight: ip not found" >&2; exit 1; }
if [ "$(cat /proc/sys/net/mptcp/enabled 2>/dev/null || echo 0)" != "1" ]; then
    echo "mptcp_bonding: preflight: kernel MPTCP is unavailable" >&2
    exit 1
fi
if ! ip mptcp limits >/dev/null 2>&1; then
    echo "mptcp_bonding: preflight: ip-full MPTCP support is unavailable" >&2
    exit 1
fi
`)
	for _, uplink := range c.Uplinks {
		iface := shellQuote(uplink.Interface)
		fmt.Fprintf(&b, `if ! ip link show dev %s >/dev/null 2>&1; then
    echo "mptcp_bonding: preflight: selected uplink is unavailable" >&2
    exit 1
fi
if ! ip -o addr show dev %s scope global 2>/dev/null | grep -Eq '^[0-9]+:.*[[:space:]]inet6?[[:space:]]'; then
    echo "mptcp_bonding: preflight: selected uplink has no usable global address" >&2
    exit 1
fi
`, iface, iface)
	}
	b.WriteString(`# A direct default route is the recovery path if the bond later fails.
if ! ip route show default 2>/dev/null | grep -q .; then
    echo "mptcp_bonding: preflight: direct failover route is unavailable" >&2
    exit 1
fi
echo "mptcp_bonding: preflight ready"
`)
	return b.String()
}

// shellQuote returns one POSIX-shell word. Interface names originate in
// operator configuration, so preflight must not interpolate them as code.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
