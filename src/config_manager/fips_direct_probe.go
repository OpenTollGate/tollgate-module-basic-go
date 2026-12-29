package config_manager

import (
	"encoding/json"
	"os/exec"
	"strings"
)

// Command runs one read-only probe. It is injected in tests so probe decisions
// can be verified without a router.
type FIPSProbeCommand func(name string, args ...string) (string, error)

// FIPSDirectProbe observes only the prerequisites for FIPS over a direct IP
// underlay. It does not start FIPS, bring fips0 up, select peers, or change
// overlay routing: those remain owned by FIPS.
type FIPSDirectProbe struct {
	Run FIPSProbeCommand
}

// DirectFIPSCapabilities is the production read-only probe used by the runtime
// status provider. Observing missing evidence never persists operator intent.
func DirectFIPSCapabilities() TransportCapabilities {
	return (FIPSDirectProbe{}).TransportCapabilities()
}

// TransportCapabilities returns only evidence this probe can establish. Every
// unavailable command or malformed response leaves its capability false.
func (p FIPSDirectProbe) TransportCapabilities() TransportCapabilities {
	run := p.Run
	if run == nil {
		run = runFIPSProbeCommand
	}

	return TransportCapabilities{
		FIPSServiceReady: fipsServiceReady(run),
		FIPSInterfaceUp:  commandOK(run, "ip", "link", "show", "dev", "fips0", "up"),
		DirectPathReady:  directDefaultRouteReady(run),
	}
}

func runFIPSProbeCommand(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

func commandOK(run FIPSProbeCommand, name string, args ...string) bool {
	_, err := run(name, args...)
	return err == nil
}

// fipsServiceReady uses OpenWrt's read-only procd/ubus service inventory.
func fipsServiceReady(run FIPSProbeCommand) bool {
	out, err := run("ubus", "call", "service", "list", `{"name":"fips"}`)
	if err != nil {
		return false
	}
	var services map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &services); err != nil {
		return false
	}
	entry, found := services["fips"]
	if !found || len(entry) == 0 || string(entry) == "null" {
		return false
	}
	var service struct {
		Instances map[string]json.RawMessage `json:"instances"`
	}
	return json.Unmarshal(entry, &service) == nil && len(service.Instances) > 0
}

// directDefaultRouteReady requires a default route that does not egress fips0.
// This proves a recovery underlay is visible without claiming remote reachability.
func directDefaultRouteReady(run FIPSProbeCommand) bool {
	out, err := run("ip", "route", "show", "default")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.Contains(line, "dev fips0") {
			return true
		}
	}
	return false
}
