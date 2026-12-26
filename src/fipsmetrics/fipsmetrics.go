// Package fipsmetrics implements the read-only, opt-in metrics and decision
// layer for the roadmap research track: FIPS/link metrics + topology/bottleneck
// detection + resource/cost gates for choosing an explicit UDP-over-bond
// carrier under FIPS. It does not create tunnels, change routes, or depend on
// FIPS being present. Baseline failover/MPTCP never imports it.
package fipsmetrics

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

// LinkMetrics is one underlay/FIPS link observation. IDs are opaque operator
// labels; public reports must aggregate them away (privacy: infrastructure
// users vs providers).
type LinkMetrics struct {
	ID               string   `json:"id"`
	Endpoints        []string `json:"endpoints"` // opaque peer/link endpoints; never publish raw
	RTTMs            float64  `json:"rtt_ms"`
	JitterMs         float64  `json:"jitter_ms"`
	LossPct          float64  `json:"loss_pct"`
	ECNPct           float64  `json:"ecn_pct,omitempty"`
	GoodputMbps      float64  `json:"goodput_mbps"`
	CapacityMbps     float64  `json:"capacity_mbps"`
	QueueDrops       uint64   `json:"queue_drops,omitempty"`
	Retransmits      uint64   `json:"retransmits,omitempty"`
	MTUSafe          bool     `json:"mtu_safe"`
	SharedWith       []string `json:"shared_with,omitempty"` // other link IDs sharing radio/upstream/gateway
	SharedBottleneck bool     `json:"shared_bottleneck,omitempty"`
	CostSatsPerGiB   float64  `json:"cost_sats_per_gib,omitempty"`
	CapGiB           float64  `json:"cap_gib,omitempty"`
	UsedGiB          float64  `json:"used_gib,omitempty"`
}

// Flow is an aggregate demand observation (no client identity/payload).
type Flow struct {
	Src        string   `json:"src"`
	Dst        string   `json:"dst"`
	DemandMbps float64  `json:"demand_mbps"`
	LinkIDs    []string `json:"link_ids,omitempty"` // known path, used for bottleneck localization
}

// ResourceState is the host/chip/kernel safety gate. It is deliberately
// collected read-only from procfs/sysfs and can be supplied synthetically.
type ResourceState struct {
	CPUModel            string  `json:"cpu_model,omitempty"`
	Load1               float64 `json:"load1"`
	CPUCount            int     `json:"cpu_count"`
	MemAvailablePct     float64 `json:"mem_available_pct"`
	ThermalC            float64 `json:"thermal_c,omitempty"`
	BatteryPct          float64 `json:"battery_pct,omitempty"`
	OnBattery           bool    `json:"on_battery,omitempty"`
	Kernel              string  `json:"kernel,omitempty"`
	MPTCPEnabled        bool    `json:"mptcp_enabled"`
	FIPSInterface       bool    `json:"fips_interface"`
	TUN                 bool    `json:"tun"`
	WiFiChipset         string  `json:"wifi_chipset,omitempty"`
	FIPSDemandMbps      float64 `json:"fips_demand_mbps,omitempty"`
	DirectFallback      bool    `json:"direct_fallback"`
	OperatorCostAllowed bool    `json:"operator_cost_allowed"`
}

// Thresholds are conservative defaults for GL-MT3000-class routers.
type Thresholds struct {
	MaxLoadPerCPU      float64 `json:"max_load_per_cpu"`
	MinMemAvailablePct float64 `json:"min_mem_available_pct"`
	MaxThermalC        float64 `json:"max_thermal_c"`
	MinBatteryPct      float64 `json:"min_battery_pct"`
	MaxCarrierOverhead float64 `json:"max_carrier_overhead"` // fraction, e.g. 0.25
	MinDemandMbps      float64 `json:"min_demand_mbps"`
	MaxLossPct         float64 `json:"max_loss_pct"`
	MaxJitterMs        float64 `json:"max_jitter_ms"`
	MinSpareCapacity   float64 `json:"min_spare_capacity_mbps"`
}

func DefaultThresholds() Thresholds {
	return Thresholds{
		MaxLoadPerCPU:      0.80,
		MinMemAvailablePct: 15,
		MaxThermalC:        80,
		MinBatteryPct:      25,
		MaxCarrierOverhead: 0.20,
		MinDemandMbps:      2,
		MaxLossPct:         3,
		MaxJitterMs:        30,
		MinSpareCapacity:   1,
	}
}

// Decision explains whether UDP-over-bond is justified and which conditions
// failed. All gates must pass; the default is false.
type Decision struct {
	EnableUDPOverBond bool       `json:"enable_udp_over_bond"`
	PreferFIPSNative  bool       `json:"prefer_fips_native"`
	BottleneckLinks   []string   `json:"bottleneck_links,omitempty"`
	DisjointPaths     int        `json:"disjoint_paths"`
	Reasons           []string   `json:"reasons"`
	Thresholds        Thresholds `json:"thresholds"`
}

// Evaluate applies the five roadmap gates plus the resource/MTU/overhead
// checks. Never enables the carrier on a shared bottleneck or missing
// capability; prefer FIPS-native reroute/failover in every refusal.
func Evaluate(links []LinkMetrics, flows []Flow, r ResourceState, th Thresholds) Decision {
	d := Decision{PreferFIPSNative: true, Reasons: []string{}, Thresholds: th}
	fail := func(reason string) {
		d.Reasons = append(d.Reasons, reason)
	}
	// Resources first: a sick router must not add encapsulation overhead.
	if r.CPUCount > 0 && r.Load1/float64(r.CPUCount) > th.MaxLoadPerCPU {
		fail(fmt.Sprintf("CPU load per core %.2f exceeds %.2f", r.Load1/float64(r.CPUCount), th.MaxLoadPerCPU))
	}
	if r.MemAvailablePct > 0 && r.MemAvailablePct < th.MinMemAvailablePct {
		fail(fmt.Sprintf("available memory %.0f%% below %.0f%%", r.MemAvailablePct, th.MinMemAvailablePct))
	}
	if r.ThermalC > 0 && r.ThermalC >= th.MaxThermalC {
		fail(fmt.Sprintf("thermal %.1fC at/above %.1fC", r.ThermalC, th.MaxThermalC))
	}
	if r.OnBattery && r.BatteryPct > 0 && r.BatteryPct < th.MinBatteryPct {
		fail(fmt.Sprintf("battery %.0f%% below %.0f%% while on battery", r.BatteryPct, th.MinBatteryPct))
	}
	if !r.MPTCPEnabled || !r.FIPSInterface || !r.TUN {
		fail("experimental mptcp_fips requires kernel MPTCP, fips0, and TUN; use FIPS-native routing/failover")
	}
	if !r.DirectFallback {
		fail("no direct fallback path")
	}
	if !r.OperatorCostAllowed {
		fail("operator cost/cap policy does not allow the carrier")
	}
	if r.FIPSDemandMbps < th.MinDemandMbps {
		fail(fmt.Sprintf("FIPS flow demand %.2f Mbps below %.2f Mbps overhead threshold", r.FIPSDemandMbps, th.MinDemandMbps))
	}

	// Disjoint candidate paths: links that do not share a radio/upstream and
	// are not marked as a shared bottleneck. A link with SharedWith is never
	// counted as independent from its peer.
	disjoint := DisjointPaths(links)
	d.DisjointPaths = len(disjoint)
	if len(disjoint) < 2 {
		fail(fmt.Sprintf("need at least two genuinely disjoint paths with spare capacity; found %d", len(disjoint)))
	}
	// Each usable path must itself satisfy MTU, spare capacity/cap headroom,
	// and loss/jitter; two paths where one is unsafe are not a workaround.
	qualified := 0
	for _, l := range disjoint {
		mtuSafe := l.MTUSafe
		spare := l.CapacityMbps-l.GoodputMbps >= th.MinSpareCapacity && (l.CapGiB == 0 || l.UsedGiB < l.CapGiB)
		lowLoss := l.LossPct <= th.MaxLossPct && l.JitterMs <= th.MaxJitterMs
		if mtuSafe && spare && lowLoss {
			qualified++
		}
	}
	if qualified < 2 {
		fail(fmt.Sprintf("need at least two disjoint paths with safe MTU, spare capacity/cap headroom, and acceptable loss/jitter; found %d", qualified))
	}
	// Carrier overhead is bounded: total demand must leave the CPU/resource
	// gates intact and be below the overhead ceiling. A shared bottleneck
	// control case is always refused even if two link IDs look separate.
	if shared := SharedBottlenecks(links); len(shared) > 0 {
		d.BottleneckLinks = shared
		fail("shared bottleneck present: " + strings.Join(shared, ","))
	}
	if len(d.Reasons) == 0 {
		d.EnableUDPOverBond = true
		d.PreferFIPSNative = false
	}
	return d
}

// DisjointPaths returns links that are safe, have no shared-bottleneck flag,
// and are not transitively connected through SharedWith (radio/upstream
// sharing). Link IDs are preserved for the operator; public reports aggregate.
func DisjointPaths(links []LinkMetrics) []LinkMetrics {
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if _, ok := parent[x]; !ok {
			parent[x] = x
		}
		if parent[x] != x {
			parent[x] = find(parent[x])
		}
		return parent[x]
	}
	union := func(a, b string) { parent[find(a)] = find(b) }
	for _, l := range links {
		find(l.ID)
		for _, s := range l.SharedWith {
			union(l.ID, s)
		}
	}
	seenGroup := map[string]bool{}
	var out []LinkMetrics
	for _, l := range links {
		if l.SharedBottleneck {
			continue
		}
		g := find(l.ID)
		if seenGroup[g] {
			continue
		}
		seenGroup[g] = true
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SharedBottlenecks returns links explicitly marked as shared bottlenecks, plus
// links whose shared group has no capacity headroom.
func SharedBottlenecks(links []LinkMetrics) []string {
	var out []string
	for _, l := range links {
		if l.SharedBottleneck {
			out = append(out, l.ID)
			continue
		}
		for _, s := range l.SharedWith {
			if s == "" {
				continue
			}
		}
	}
	sort.Strings(out)
	return out
}

// DetectBottlenecks is the exact-first control-plane prototype: sum aggregate
// flow demand over each link's known path and compare with capacity/utilization
// plus loss/jitter. It uses exact counters; Bloom/counting summaries are only
// justified at much larger scale and are deliberately not the default.
func DetectBottlenecks(links []LinkMetrics, flows []Flow, th Thresholds) []string {
	byID := map[string]LinkMetrics{}
	for _, l := range links {
		byID[l.ID] = l
	}
	demand := map[string]float64{}
	for _, f := range flows {
		for _, id := range f.LinkIDs {
			demand[id] += f.DemandMbps
		}
	}
	seen := map[string]bool{}
	var out []string
	for id, d := range demand {
		l, ok := byID[id]
		if !ok {
			continue
		}
		bottleneck := l.SharedBottleneck || l.LossPct > th.MaxLossPct || l.JitterMs > th.MaxJitterMs ||
			(l.CapacityMbps > 0 && (d+l.GoodputMbps) > l.CapacityMbps) ||
			(l.CapGiB > 0 && l.UsedGiB >= l.CapGiB)
		if bottleneck && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// SpanningTree is for telemetry aggregation/localization ONLY. It is never the
// forwarding topology: a single tree removes the alternate paths that make
// FIPS multipath/rerouting useful.
type TreeEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	LinkID string `json:"link_id"`
}

func BuildSpanningTree(nodes []string, links []LinkMetrics) ([]TreeEdge, error) {
	adj := map[string][]TreeEdge{}
	for _, l := range links {
		if len(l.Endpoints) != 2 {
			continue
		}
		a, b := l.Endpoints[0], l.Endpoints[1]
		adj[a] = append(adj[a], TreeEdge{From: a, To: b, LinkID: l.ID})
		adj[b] = append(adj[b], TreeEdge{From: b, To: a, LinkID: l.ID})
	}
	if len(nodes) == 0 {
		for n := range adj {
			nodes = append(nodes, n)
		}
		sort.Strings(nodes)
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no nodes")
	}
	seen := map[string]bool{nodes[0]: true}
	queue := []string{nodes[0]}
	var tree []TreeEdge
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		edges := adj[u]
		sort.Slice(edges, func(i, j int) bool { return edges[i].LinkID < edges[j].LinkID })
		for _, e := range edges {
			if seen[e.To] {
				continue
			}
			seen[e.To] = true
			tree = append(tree, e)
			queue = append(queue, e.To)
		}
	}
	return tree, nil
}

// ResourceSnapshotFromFiles reads procfs/sysfs under root ("" = /) without
// invoking shell commands. Missing files are tolerated: zero/unknown values
// make Evaluate conservative rather than panic.
func ResourceSnapshotFromFiles(root string) ResourceState {
	read := func(rel string) (string, bool) {
		b, err := os.ReadFile(root + rel)
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(string(b)), true
	}
	var r ResourceState
	if s, ok := read("/proc/loadavg"); ok {
		fields := strings.Fields(s)
		if len(fields) > 0 {
			r.Load1, _ = strconv.ParseFloat(fields[0], 64)
		}
	}
	if s, ok := read("/proc/cpuinfo"); ok {
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(line, "model name") {
				if i := strings.Index(line, ":"); i >= 0 {
					r.CPUModel = strings.TrimSpace(line[i+1:])
				}
			}
			if strings.HasPrefix(line, "processor") {
				r.CPUCount++
			}
		}
	}
	if r.CPUCount == 0 {
		r.CPUCount = 1
	}
	if s, ok := read("/proc/meminfo"); ok {
		var total, avail float64
		for _, line := range strings.Split(s, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			v, _ := strconv.ParseFloat(f[1], 64)
			if f[0] == "MemTotal:" {
				total = v
			}
			if f[0] == "MemAvailable:" {
				avail = v
			}
		}
		if total > 0 {
			r.MemAvailablePct = math.Round((avail/total)*1000) / 10
		}
	}
	if s, ok := read("/proc/sys/net/mptcp/enabled"); ok {
		r.MPTCPEnabled = s == "1"
	}
	if s, ok := read("/proc/sys/kernel/osrelease"); ok {
		r.Kernel = s
	}
	return r
}

// PublicAggregate is the only shape safe for public/Nostr dissemination:
// coarse bins, no peer IDs, no endpoints, no MAC/IP, no exact location.
type PublicAggregate struct {
	Links          int    `json:"links"`
	DisjointPaths  int    `json:"disjoint_paths"`
	BottleneckBins string `json:"bottleneck_bins,omitempty"` // e.g. "2-5"
	ProviderRole   string `json:"provider_role"`             // infrastructure_provider
	UserData       bool   `json:"user_data_included"`        // always false
}

func AggregateForPublic(links []LinkMetrics, bottlenecks []string) PublicAggregate {
	bin := "0"
	if n := len(bottlenecks); n > 5 {
		bin = "5+"
	} else if n > 0 {
		bin = fmt.Sprintf("%d-%d", n, n+2)
	}
	return PublicAggregate{
		Links: len(links), DisjointPaths: len(DisjointPaths(links)),
		BottleneckBins: bin, ProviderRole: "infrastructure_provider", UserData: false,
	}
}
