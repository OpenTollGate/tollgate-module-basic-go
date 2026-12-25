package fipsmetrics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func healthyResources() ResourceState {
	return ResourceState{
		Load1: 0.2, CPUCount: 4, MemAvailablePct: 60, ThermalC: 45,
		BatteryPct: 80, MPTCPEnabled: true, FIPSInterface: true, TUN: true,
		FIPSDemandMbps: 10, DirectFallback: true, OperatorCostAllowed: true,
	}
}

func healthyLinks() []LinkMetrics {
	return []LinkMetrics{
		{ID: "eth0", Endpoints: []string{"a", "b"}, RTTMs: 20, JitterMs: 4, LossPct: 0.2, GoodputMbps: 20, CapacityMbps: 100, MTUSafe: true, CostSatsPerGiB: 1},
		{ID: "wlan0", Endpoints: []string{"a", "c"}, RTTMs: 30, JitterMs: 6, LossPct: 0.5, GoodputMbps: 15, CapacityMbps: 60, MTUSafe: true, CostSatsPerGiB: 2},
	}
}

func TestEvaluateEnablesOnlyWhenAllGatesPass(t *testing.T) {
	th := DefaultThresholds()
	d := Evaluate(healthyLinks(), []Flow{{Src: "a", Dst: "b", DemandMbps: 10, LinkIDs: []string{"eth0"}}}, healthyResources(), th)
	if !d.EnableUDPOverBond || d.PreferFIPSNative {
		t.Fatalf("healthy disjoint paths should pass: %+v", d)
	}
	if d.DisjointPaths != 2 {
		t.Fatalf("disjoint = %d", d.DisjointPaths)
	}
}

func TestEvaluateRefusesSharedBottleneckControlCase(t *testing.T) {
	links := healthyLinks()
	links[1].SharedWith = []string{"eth0"}
	d := Evaluate(links, nil, healthyResources(), DefaultThresholds())
	if d.EnableUDPOverBond {
		t.Fatalf("shared radio/upstream must not enable carrier: %+v", d)
	}
	if !strings.Contains(strings.Join(d.Reasons, " "), "disjoint") {
		t.Fatalf("reasons = %v", d.Reasons)
	}
	links = healthyLinks()
	links[1].SharedBottleneck = true
	d = Evaluate(links, nil, healthyResources(), DefaultThresholds())
	if d.EnableUDPOverBond || len(d.BottleneckLinks) == 0 {
		t.Fatalf("explicit shared bottleneck must be refused and reported: %+v", d)
	}
}

func TestEvaluateResourceChipKernelGates(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ResourceState)
		want   string
	}{
		{"cpu", func(r *ResourceState) { r.Load1 = 10 }, "CPU load"},
		{"memory", func(r *ResourceState) { r.MemAvailablePct = 5 }, "memory"},
		{"thermal", func(r *ResourceState) { r.ThermalC = 90 }, "thermal"},
		{"battery", func(r *ResourceState) { r.OnBattery = true; r.BatteryPct = 10 }, "battery"},
		{"kernel", func(r *ResourceState) { r.MPTCPEnabled = false }, "kernel MPTCP"},
		{"fips", func(r *ResourceState) { r.FIPSInterface = false }, "fips0"},
		{"tun", func(r *ResourceState) { r.TUN = false }, "TUN"},
		{"fallback", func(r *ResourceState) { r.DirectFallback = false }, "direct fallback"},
		{"cost", func(r *ResourceState) { r.OperatorCostAllowed = false }, "cost/cap"},
		{"demand", func(r *ResourceState) { r.FIPSDemandMbps = 0.5 }, "demand"},
	}
	for _, tc := range cases {
		r := healthyResources()
		tc.mutate(&r)
		d := Evaluate(healthyLinks(), nil, r, DefaultThresholds())
		if d.EnableUDPOverBond || !strings.Contains(strings.Join(d.Reasons, " "), tc.want) {
			t.Errorf("%s gate: decision=%+v want reason %q", tc.name, d, tc.want)
		}
	}
}

func TestMTUAndCapacityAndLossPerPath(t *testing.T) {
	links := healthyLinks()
	links[1].MTUSafe = false
	if d := Evaluate(links, nil, healthyResources(), DefaultThresholds()); d.EnableUDPOverBond {
		t.Fatalf("one unsafe MTU path should not qualify: %+v", d)
	}
	links = healthyLinks()
	links[1].LossPct = 10
	if d := Evaluate(links, nil, healthyResources(), DefaultThresholds()); d.EnableUDPOverBond {
		t.Fatalf("lossy second path should not qualify: %+v", d)
	}
	links = healthyLinks()
	links[0].CapacityMbps = links[0].GoodputMbps
	links[1].CapacityMbps = links[1].GoodputMbps
	if d := Evaluate(links, nil, healthyResources(), DefaultThresholds()); d.EnableUDPOverBond {
		t.Fatalf("no spare capacity: %+v", d)
	}
}

func TestDetectBottlenecksExactDemandAndSpanningTree(t *testing.T) {
	links := healthyLinks()
	flows := []Flow{
		{Src: "a", Dst: "b", DemandMbps: 95, LinkIDs: []string{"eth0"}},
		{Src: "a", Dst: "c", DemandMbps: 10, LinkIDs: []string{"wlan0"}},
	}
	got := DetectBottlenecks(links, flows, DefaultThresholds())
	if len(got) != 1 || got[0] != "eth0" {
		t.Fatalf("bottlenecks = %v", got)
	}
	tree, err := BuildSpanningTree([]string{"a", "b", "c"}, links)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree) != 2 {
		t.Fatalf("tree = %+v", tree)
	}
}

func TestResourceSnapshotFromFilesAndPublicAggregate(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("proc/loadavg", "0.50 0.40 0.30 1/100 1\n")
	write("proc/cpuinfo", "processor\t: 0\nmodel name\t: ARMv8\nprocessor\t: 1\nmodel name\t: ARMv8\n")
	write("proc/meminfo", "MemTotal: 1000 kB\nMemAvailable: 250 kB\n")
	write("proc/sys/net/mptcp/enabled", "1\n")
	r := ResourceSnapshotFromFiles(root)
	if r.Load1 != 0.5 || r.CPUCount != 2 || r.MemAvailablePct != 25 || !r.MPTCPEnabled || !strings.Contains(r.CPUModel, "ARMv8") {
		t.Fatalf("snapshot = %+v", r)
	}
	pub := AggregateForPublic(healthyLinks(), []string{"eth0"})
	if pub.UserData || pub.ProviderRole != "infrastructure_provider" || pub.Links != 2 {
		t.Fatalf("public aggregate = %+v", pub)
	}
}
