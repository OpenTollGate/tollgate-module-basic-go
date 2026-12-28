package mptcp_bonding

import (
	"fmt"
	"strings"
	"time"
)

const (
	MinRollbackWindow = time.Second
	MaxRollbackWindow = 10 * time.Minute
)

// RollbackTimer is a bounded failure deadline for staged activation. It has no
// goroutine and no side effect: callers explicitly arm, cancel, and check it.
type RollbackTimer struct {
	deadline time.Time
	armed    bool
}

func NewRollbackTimer(now time.Time, window time.Duration) (*RollbackTimer, error) {
	if window < MinRollbackWindow || window > MaxRollbackWindow {
		return nil, fmt.Errorf("mptcp_bonding: rollback window must be %s..%s", MinRollbackWindow, MaxRollbackWindow)
	}
	return &RollbackTimer{deadline: now.Add(window), armed: true}, nil
}

// Expired reports whether an armed timer has reached its deadline.
func (t *RollbackTimer) Expired(now time.Time) bool {
	return t != nil && t.armed && !now.Before(t.deadline)
}

// Cancel disarms the timer after health verification succeeds.
func (t *RollbackTimer) Cancel() {
	if t != nil {
		t.armed = false
	}
}

func (t *RollbackTimer) Armed() bool { return t != nil && t.armed }

// RollbackToDirectScript removes only TollGate-owned endpoints, routes, and
// rules, returning the router to its ordinary direct failover path. Foreign
// endpoint/route/rule identities are preserved.
func (c *Config) RollbackToDirectScript() string {
	if c == nil || !c.Enabled {
		return ""
	}
	var b strings.Builder
	b.WriteString(applyPrologue)
	b.WriteString(`
# Roll back TollGate-owned MPTCP state to ordinary direct failover. Never flush
# foreign endpoints, routes, or rules.
state_dir=${TOLLGATE_MPTCP_STATE_DIR:-/var/lib/tollgate}
endpoint_state="$state_dir/mptcp-bonding-owned-endpoints"
if [ -r "$endpoint_state" ]; then
    while IFS=' ' read -r owned_id owned_addr owned_dev; do
        [ -n "$owned_id" ] || continue
        if ip mptcp endpoint show | awk -v i="$owned_id" -v a="$owned_addr" -v d="$owned_dev" '$1==a && $2=="id" && $3==i {for(n=1;n<=NF;n++) if($n=="dev" && $(n+1)==d) found=1} END {exit !found}'; then
            ip mptcp endpoint delete id "$owned_id" "$owned_addr"
        fi
    done <"$endpoint_state"
    rm -f "$endpoint_state"
fi
route_state="$state_dir/mptcp-bonding-owned-routing"
if [ -r "$route_state" ]; then
    while IFS='|' read -r kind a b d; do
        [ "$kind" = route ] || continue
        if ip route show table "$a" | awk -v g="$b" -v d="$d" '$1=="default" {for(i=2;i<=NF;i++){if($i=="via" && $(i+1)==g) v=1; if($i=="dev" && $(i+1)==d) d1=1}} END{exit !(v&&d1)}'; then
            ip route del default via "$b" dev "$d" table "$a"
        fi
    done <"$route_state"
    while IFS='|' read -r kind a b; do
        [ "$kind" = rule ] || continue
        if ip rule show | awk -v m="$a" -v t="$b" '$0 ~ ("fwmark " m) && $0 ~ ("lookup " t) {found=1} END{exit !found}'; then
            ip rule del fwmark "$a" lookup "$b"
        fi
    done <"$route_state"
    rm -f "$route_state"
fi
echo "mptcp_bonding: owned state rolled back; direct failover retained"
`)
	b.WriteString(c.proxyFlushBody())
	return b.String()
}
