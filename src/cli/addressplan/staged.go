package addressplan

import (
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
)

const (
	MinStagedWindow = 5 * time.Second
	MaxStagedWindow = 5 * time.Minute
	rollbackToken   = "/etc/tollgate/address-plan-rollback.pending"
	rollbackBackup  = "/etc/tollgate/address-plan-backup.uci"
)

// DesiredReservations is the only address-plan state this staged applier owns.
// It never touches wireless, DHCP, private/guest bridges, or firewall config.
type DesiredReservations struct {
	ReservedCIDRs    []string `json:"reserved_cidr"`
	ReservedGateways []string `json:"reserved_gateway"`
}

type StagedApplyPlan struct {
	Changed        bool   `json:"changed"`
	WindowSeconds  int    `json:"window_seconds"`
	ApplyScript    string `json:"apply_script,omitempty"`
	RollbackScript string `json:"rollback_script,omitempty"`
	ConfirmScript  string `json:"confirm_script,omitempty"`
	Plan           Plan   `json:"plan"`
}

// StagedTimer is a pure bounded recovery deadline. Callers apply the staged
// change, arm the timer, then either Confirm it or run rollback on Expired.
type StagedTimer struct {
	deadline time.Time
	armed    bool
}

func NewStagedTimer(now time.Time, window time.Duration) (*StagedTimer, error) {
	if window < MinStagedWindow || window > MaxStagedWindow {
		return nil, fmt.Errorf("addressplan: staged window must be %s..%s", MinStagedWindow, MaxStagedWindow)
	}
	return &StagedTimer{deadline: now.Add(window), armed: true}, nil
}

func (t *StagedTimer) Armed() bool { return t != nil && t.armed }
func (t *StagedTimer) Expired(now time.Time) bool {
	return t != nil && t.armed && !now.Before(t.deadline)
}
func (t *StagedTimer) Confirm() {
	if t != nil {
		t.armed = false
	}
}

func normalizeReservations(desired DesiredReservations) (DesiredReservations, error) {
	var out DesiredReservations
	seenCIDR := map[string]bool{}
	for _, raw := range desired.ReservedCIDRs {
		raw = strings.TrimSpace(raw)
		if raw == "" || seenCIDR[raw] {
			continue
		}
		_, n, err := net.ParseCIDR(raw)
		if err != nil || n.IP.To4() == nil {
			return out, fmt.Errorf("addressplan: invalid reserved CIDR %q", raw)
		}
		seenCIDR[n.String()] = true
		out.ReservedCIDRs = append(out.ReservedCIDRs, n.String())
	}
	seenGW := map[string]bool{}
	for _, raw := range desired.ReservedGateways {
		raw = strings.TrimSpace(raw)
		if raw == "" || seenGW[raw] {
			continue
		}
		ip := net.ParseIP(raw)
		if ip == nil || ip.To4() == nil {
			return out, fmt.Errorf("addressplan: invalid reserved gateway %q", raw)
		}
		gw := ip.To4().String()
		seenGW[gw] = true
		out.ReservedGateways = append(out.ReservedGateways, gw)
	}
	sort.Strings(out.ReservedCIDRs)
	sort.Strings(out.ReservedGateways)
	return out, nil
}

func sameReservations(a, b DesiredReservations) bool {
	a, _ = normalizeReservations(a)
	b, _ = normalizeReservations(b)
	if len(a.ReservedCIDRs) != len(b.ReservedCIDRs) || len(a.ReservedGateways) != len(b.ReservedGateways) {
		return false
	}
	for i := range a.ReservedCIDRs {
		if a.ReservedCIDRs[i] != b.ReservedCIDRs[i] {
			return false
		}
	}
	for i := range a.ReservedGateways {
		if a.ReservedGateways[i] != b.ReservedGateways[i] {
			return false
		}
	}
	return true
}

func quotaUCI(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'"'"'`) + "'"
}

// BuildStagedApply validates the desired reservations against a read-only plan
// and returns apply/rollback/confirm scripts plus a bounded recovery window.
// Any collision refuses the stage before any script is produced.
func BuildStagedApply(raw RawData, desired DesiredReservations, window time.Duration) (StagedApplyPlan, error) {
	if window < MinStagedWindow || window > MaxStagedWindow {
		return StagedApplyPlan{}, fmt.Errorf("addressplan: staged window must be %s..%s", MinStagedWindow, MaxStagedWindow)
	}
	norm, err := normalizeReservations(desired)
	if err != nil {
		return StagedApplyPlan{}, err
	}
	base := Build(raw)
	if sameReservations(DesiredReservations{ReservedCIDRs: reservationValues(base.Reservations, "cidr"), ReservedGateways: reservationValues(base.Reservations, "gateway")}, norm) {
		return StagedApplyPlan{Changed: false, WindowSeconds: int(window.Seconds()), Plan: base}, nil
	}

	prospectiveRaw := raw
	var lines []string
	lines = append(lines, "tollgate.address_plan='address_plan'")
	if len(norm.ReservedCIDRs) > 0 {
		for _, value := range norm.ReservedCIDRs {
			lines = append(lines, "tollgate.address_plan.reserved_cidr="+quotaUCI(value))
		}
	}
	for _, value := range norm.ReservedGateways {
		lines = append(lines, "tollgate.address_plan.reserved_gateway="+quotaUCI(value))
	}
	prospectiveRaw.UCITollgate = strings.Join(lines, "\n")
	prospective := Build(prospectiveRaw)
	if !prospective.Clear {
		return StagedApplyPlan{Plan: prospective}, fmt.Errorf("addressplan: refusing staged apply: %d unmanaged collision(s)", len(prospective.Conflicts))
	}

	var apply strings.Builder
	apply.WriteString("#!/bin/sh\nset -e\n")
	apply.WriteString("# Staged address-plan reservations only; backed up for bounded rollback.\n")
	apply.WriteString("state_dir=${TOLLGATE_ADDRESS_PLAN_STATE_DIR:-/etc/tollgate}\n")
	apply.WriteString("backup=\"$state_dir/address-plan-backup.uci\"\n")
	apply.WriteString("token=\"$state_dir/address-plan-rollback.pending\"\n")
	apply.WriteString("mkdir -p \"$state_dir\"\n")
	apply.WriteString("uci -q export tollgate > \"$backup\"\n")
	apply.WriteString("uci -q delete tollgate.address_plan || true\n")
	apply.WriteString("uci set tollgate.address_plan=address_plan\n")
	for _, value := range norm.ReservedCIDRs {
		fmt.Fprintf(&apply, "uci add_list tollgate.address_plan.reserved_cidr=%s\n", quotaUCI(value))
	}
	for _, value := range norm.ReservedGateways {
		fmt.Fprintf(&apply, "uci add_list tollgate.address_plan.reserved_gateway=%s\n", quotaUCI(value))
	}
	apply.WriteString("uci commit tollgate\n")
	fmt.Fprintf(&apply, "printf 'window_seconds=%d\\n' %d > \"$token\"\n", int(window.Seconds()), int(window.Seconds()))

	var rollback strings.Builder
	rollback.WriteString("#!/bin/sh\nset -e\n")
	rollback.WriteString("state_dir=${TOLLGATE_ADDRESS_PLAN_STATE_DIR:-/etc/tollgate}\n")
	rollback.WriteString("backup=\"$state_dir/address-plan-backup.uci\"\n")
	rollback.WriteString("token=\"$state_dir/address-plan-rollback.pending\"\n")
	rollback.WriteString("[ -e \"$token\" ] || exit 0\n")
	rollback.WriteString("[ -r \"$backup\" ] || { echo 'addressplan: rollback backup missing' >&2; exit 1; }\n")
	rollback.WriteString("uci -q import tollgate < \"$backup\"\n")
	rollback.WriteString("uci commit tollgate\n")
	rollback.WriteString("rm -f \"$token\"\n")

	confirm := "#!/bin/sh\nset -e\nstate_dir=${TOLLGATE_ADDRESS_PLAN_STATE_DIR:-/etc/tollgate}\nrm -f \"$state_dir/address-plan-rollback.pending\" \"$state_dir/address-plan-backup.uci\"\n"
	return StagedApplyPlan{
		Changed:        true,
		WindowSeconds:  int(window.Seconds()),
		ApplyScript:    apply.String(),
		RollbackScript: rollback.String(),
		ConfirmScript:  confirm,
		Plan:           prospective,
	}, nil
}

func reservationValues(rs []Reservation, kind string) []string {
	var out []string
	for _, r := range rs {
		if r.Kind == kind {
			out = append(out, r.Value)
		}
	}
	return out
}
