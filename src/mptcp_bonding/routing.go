package mptcp_bonding

import (
	"fmt"
	"strings"
)

// RoutingApplyScript reconciles only the policy routes and rules that TollGate
// created for configured tunnels. Durable identity records (table/gateway/dev
// for routes, mark/table for rules) prevent deletion or adoption of foreign
// routing state.
func (c *Config) RoutingApplyScript() string {
	if c == nil || !c.Enabled || len(c.Tunnels) == 0 {
		return ""
	}
	return applyPrologue + c.routingApplyBody()
}

func (c *Config) routingApplyBody() string {
	if c == nil || len(c.Tunnels) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`
# Owned tunnel policy routes/rules. Tunnel links themselves are not managed here.
state_dir=${TOLLGATE_MPTCP_STATE_DIR:-/var/lib/tollgate}
route_state="$state_dir/mptcp-bonding-owned-routing"
mkdir -p -m 0700 "$state_dir"
[ -e "$route_state" ] || : >"$route_state"
chmod 0600 "$route_state"
desired=$(mktemp "${route_state}.desired.XXXXXX")
next=$(mktemp "${route_state}.next.XXXXXX")
trap 'rm -f "$desired" "$next"' EXIT HUP INT TERM
`)
	for _, t := range c.Tunnels {
		mark := fmt.Sprintf("0x%x", t.FwMark)
		fmt.Fprintf(&b, "printf '%%s\\n' %q >>\"$desired\"\n", fmt.Sprintf("route|%d|%s|%s", t.Table, t.Gateway, t.Interface))
		fmt.Fprintf(&b, "printf '%%s\\n' %q >>\"$desired\"\n", fmt.Sprintf("rule|%s|%d", mark, t.Table))
	}
	b.WriteString(`
# Remove stale owned routes/rules first, so replacing one of our own routes in
# the same table is not blocked by the old route.
while IFS='|' read -r kind a b d; do
    [ "$kind" = route ] || continue
    grep -Fqx "route|$a|$b|$d" "$desired" && continue
    if ip route show table "$a" | awk -v g="$b" -v d="$d" '$1=="default" {for(i=2;i<=NF;i++){if($i=="via" && $(i+1)==g) v=1; if($i=="dev" && $(i+1)==d) d1=1}} END{exit !(v&&d1)}'; then
        ip route del default via "$b" dev "$d" table "$a"
    fi
done <"$route_state"
while IFS='|' read -r kind a b; do
    [ "$kind" = rule ] || continue
    grep -Fqx "rule|$a|$b" "$desired" && continue
    if ip rule show | awk -v m="$a" -v t="$b" '$0 ~ ("fwmark " m) && $0 ~ ("lookup " t) {found=1} END{exit !found}'; then
        ip rule del fwmark "$a" lookup "$b"
    fi
done <"$route_state"
FAILED=0
`)
	// Preflight every desired route/rule before mutating anything, so a foreign
	// conflict on a later tunnel cannot leave earlier additions behind.
	for _, t := range c.Tunnels {
		mark := fmt.Sprintf("0x%x", t.FwMark)
		routeIdentity := fmt.Sprintf("route|%d|%s|%s", t.Table, t.Gateway, t.Interface)
		ruleIdentity := fmt.Sprintf("rule|%s|%d", mark, t.Table)
		fmt.Fprintf(&b, `
if ! { grep -Fqx %s "$route_state" && ip route show table %d | awk -v g=%s -v d=%s '$1=="default" {for(i=2;i<=NF;i++){if($i=="via" && $(i+1)==g) v=1; if($i=="dev" && $(i+1)==d) d1=1}} END{exit !(v&&d1)}'; } && ip route show table %d | grep -q .; then
    echo "mptcp_bonding: refusing to alter foreign route in table %d" >&2
    FAILED=1
fi
if ! { grep -Fqx %s "$route_state" && ip rule show | awk -v m=%s -v t=%d '$0 ~ ("fwmark " m) && $0 ~ ("lookup " t) {found=1} END{exit !found}'; } && ip rule show | awk -v m=%s -v t=%d '$0 ~ ("fwmark " m) && $0 ~ ("lookup " t) {found=1} END{exit !found}'; then
    echo "mptcp_bonding: refusing to alter foreign rule for table %d" >&2
    FAILED=1
fi
`, shellQuote(routeIdentity), t.Table, shellQuote(t.Gateway), shellQuote(t.Interface), t.Table, t.Table,
			shellQuote(ruleIdentity), shellQuote(mark), t.Table, shellQuote(mark), t.Table, t.Table)
	}
	b.WriteString(`if [ "$FAILED" = 1 ]; then
    echo "mptcp_bonding: foreign route/rule conflict; no routing state changed" >&2
    exit 1
fi
`)
	for _, t := range c.Tunnels {
		mark := fmt.Sprintf("0x%x", t.FwMark)
		routeIdentity := fmt.Sprintf("route|%d|%s|%s", t.Table, t.Gateway, t.Interface)
		ruleIdentity := fmt.Sprintf("rule|%s|%d", mark, t.Table)
		fmt.Fprintf(&b, `
# %s -> uplink %s
if grep -Fqx %s "$route_state" && ip route show table %d | awk -v g=%s -v d=%s '$1=="default" {for(i=2;i<=NF;i++){if($i=="via" && $(i+1)==g) v=1; if($i=="dev" && $(i+1)==d) d1=1}} END{exit !(v&&d1)}'; then
    printf '%%s\n' %s >>"$next"
elif ip route show table %d | grep -q .; then
    echo "mptcp_bonding: refusing to alter foreign route in table %d" >&2
    FAILED=1
elif ip route add default via %s dev %s table %d; then
    printf '%%s\n' %s >>"$next"
else
    echo "mptcp_bonding: route add failed in table %d" >&2
    FAILED=1
fi
if grep -Fqx %s "$route_state" && ip rule show | awk -v m=%s -v t=%d '$0 ~ ("fwmark " m) && $0 ~ ("lookup " t) {found=1} END{exit !found}'; then
    printf '%%s\n' %s >>"$next"
elif ip rule show | awk -v m=%s -v t=%d '$0 ~ ("fwmark " m) && $0 ~ ("lookup " t) {found=1} END{exit !found}'; then
    echo "mptcp_bonding: refusing to alter foreign rule for table %d" >&2
    FAILED=1
elif ip rule add fwmark %s lookup %d; then
    printf '%%s\n' %s >>"$next"
else
    echo "mptcp_bonding: rule add failed for table %d" >&2
    FAILED=1
fi
`, t.Name, t.Interface,
			shellQuote(routeIdentity), t.Table, shellQuote(t.Gateway), shellQuote(t.Interface),
			shellQuote(routeIdentity), t.Table, t.Table, shellQuote(t.Gateway), shellQuote(t.Interface), t.Table,
			shellQuote(routeIdentity), t.Table, shellQuote(ruleIdentity), shellQuote(mark), t.Table,
			shellQuote(ruleIdentity), shellQuote(mark), t.Table, t.Table, mark, t.Table,
			shellQuote(ruleIdentity), t.Table)
	}
	b.WriteString(`
if [ "$FAILED" = 1 ]; then
    # Roll back only objects added in this failed pass; objects already in the
    # prior ownership file remain recorded and untouched.
    while IFS='|' read -r kind a b c; do
        [ -n "$kind" ] || continue
        grep -Fqx "$kind|$a|$b${c:+|$c}" "$route_state" && continue
        if [ "$kind" = route ]; then
            ip route del default via "$b" dev "$c" table "$a" 2>/dev/null || true
        elif [ "$kind" = rule ]; then
            ip rule del fwmark "$a" lookup "$b" 2>/dev/null || true
        fi
    done <"$next"
    echo "mptcp_bonding: route/rule reconciliation failed; retaining prior ownership state" >&2
    exit 1
fi
mv "$next" "$route_state"
`)
	return b.String()
}
