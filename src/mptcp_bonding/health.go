package mptcp_bonding

import (
	"fmt"
	"strings"
)

// PostReconcileHealthScript verifies structural health after an owned-endpoint
// reconcile: every desired endpoint is still represented by its durable owned
// identity and the direct failover route remains present. It performs no
// mutation. It does not claim throughput or prove that an idle MPTCP session
// is aggregating; those require separate live-session measurements.
func (c *Config) PostReconcileHealthScript() string {
	if c == nil || !c.Enabled {
		return ""
	}

	var b strings.Builder
	b.WriteString(applyPrologue)
	b.WriteString(`
# mptcp_bonding: read-only post-reconcile health verification
state_dir=${TOLLGATE_MPTCP_STATE_DIR:-/var/lib/tollgate}
state="$state_dir/mptcp-bonding-owned-endpoints"
if [ ! -r "$state" ]; then
    echo "mptcp_bonding: health: durable ownership state is unavailable" >&2
    exit 1
fi
command -v ip >/dev/null 2>&1 || { echo "mptcp_bonding: health: ip not found" >&2; exit 1; }
`)
	for _, cmd := range c.EndpointPlan() {
		addr, dev, ok := endpointParts(cmd)
		if !ok {
			continue
		}
		fmt.Fprintf(&b, `owned_id=$(awk -v a=%s -v d=%s '$2==a && $3==d {print $1; exit}' "$state")
if [ -z "$owned_id" ]; then
    echo "mptcp_bonding: health: desired endpoint has no owned identity" >&2
    exit 1
fi
if ! ip mptcp endpoint show | awk -v i="$owned_id" -v a=%s -v d=%s '$1==a && $2=="id" && $3==i {for(n=1;n<=NF;n++) if($n=="dev" && $(n+1)==d) found=1} END {exit !found}'; then
    echo "mptcp_bonding: health: owned endpoint identity is not live" >&2
    exit 1
fi
`, shellQuote(addr), shellQuote(dev), shellQuote(addr), shellQuote(dev))
	}
	for _, t := range c.Tunnels {
		mark := fmt.Sprintf("0x%x", t.FwMark)
		routeID := fmt.Sprintf("route|%d|%s|%s", t.Table, t.Gateway, t.Interface)
		ruleID := fmt.Sprintf("rule|%s|%d", mark, t.Table)
		fmt.Fprintf(&b, `route_state="$state_dir/mptcp-bonding-owned-routing"
if [ ! -r "$route_state" ] || ! grep -Fqx %s "$route_state"; then
    echo "mptcp_bonding: health: owned route identity is unavailable" >&2
    exit 1
fi
if ! ip route show table %d | awk -v g=%s -v d=%s '$1=="default" {for(i=2;i<=NF;i++){if($i=="via" && $(i+1)==g) v=1; if($i=="dev" && $(i+1)==d) d1=1}} END{exit !(v&&d1)}'; then
    echo "mptcp_bonding: health: owned route is not live" >&2
    exit 1
fi
if [ ! -r "$route_state" ] || ! grep -Fqx %s "$route_state"; then
    echo "mptcp_bonding: health: owned rule identity is unavailable" >&2
    exit 1
fi
if ! ip rule show | awk -v m=%s -v t=%d '$0 ~ ("fwmark " m) && $0 ~ ("lookup " t) {found=1} END{exit !found}'; then
    echo "mptcp_bonding: health: owned rule is not live" >&2
    exit 1
fi
`, shellQuote(routeID), t.Table, shellQuote(t.Gateway), shellQuote(t.Interface), shellQuote(ruleID), shellQuote(mark), t.Table)
	}
	if c.ProxyEnabled() {
		fmt.Fprintf(&b, "desired_proxy_fp=%s\n", shellQuote(c.ProxyFingerprint()))
		b.WriteString(`
if ! [ -r "$state_dir/mptcp-bonding-owned-proxy.pid" ] || ! [ -r "$state_dir/mptcp-bonding-owned-proxy.start" ]; then
    echo "mptcp_bonding: health: owned proxy state is unavailable" >&2
    exit 1
fi
proxy_pid=$(cat "$state_dir/mptcp-bonding-owned-proxy.pid" 2>/dev/null || true)
proxy_start=$(cat "$state_dir/mptcp-bonding-owned-proxy.start" 2>/dev/null || true)
proxy_current=$(awk '{print $22}' "/proc/$proxy_pid/stat" 2>/dev/null || true)
if [ -z "$proxy_pid" ] || [ "$proxy_current" != "$proxy_start" ]; then
    echo "mptcp_bonding: health: owned proxy is not live" >&2
    exit 1
fi
if ! [ -r "$state_dir/mptcp-bonding-owned-proxy.fp" ] || [ "$(cat "$state_dir/mptcp-bonding-owned-proxy.fp" 2>/dev/null)" != "$desired_proxy_fp" ]; then
    echo "mptcp_bonding: health: owned proxy identity drifted" >&2
    exit 1
fi
`)
	}
	b.WriteString(`if ! ip route show default 2>/dev/null | grep -q .; then
    echo "mptcp_bonding: health: direct failover route is unavailable" >&2
    exit 1
fi
echo "mptcp_bonding: owned endpoint health verified"
`)
	return b.String()
}
