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
state=/var/lib/tollgate/mptcp-bonding-owned-endpoints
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
	b.WriteString(`if ! ip route show default 2>/dev/null | grep -q .; then
    echo "mptcp_bonding: health: direct failover route is unavailable" >&2
    exit 1
fi
echo "mptcp_bonding: owned endpoint health verified"
`)
	return b.String()
}
