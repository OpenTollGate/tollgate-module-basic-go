package config_manager

import (
	"errors"
	"strings"
	"testing"
)

type fipsProbeCall struct {
	name string
	args []string
}

func fipsProbeRun(responses map[string]struct {
	out string
	err error
}, calls *[]fipsProbeCall) FIPSProbeCommand {
	return func(name string, args ...string) (string, error) {
		*calls = append(*calls, fipsProbeCall{name: name, args: args})
		response, ok := responses[name+" "+strings.Join(args, " ")]
		if !ok {
			return "", errors.New("unexpected probe")
		}
		return response.out, response.err
	}
}

func TestFIPSDirectProbeReportsOnlyReadOnlyEvidence(t *testing.T) {
	responses := map[string]struct {
		out string
		err error
	}{
		`ubus call service list {"name":"fips"}`: {out: `{"fips":{"instances":{"main":{}}}}`},
		"ip link show dev fips0 up":                 {out: "7: fips0: <UP,LOWER_UP>"},
		"ip route show default":                     {out: "default via 192.0.2.1 dev wan\n"},
	}
	calls := []fipsProbeCall{}
	got := (FIPSDirectProbe{Run: fipsProbeRun(responses, &calls)}).TransportCapabilities()
	if !got.FIPSServiceReady || !got.FIPSInterfaceUp || !got.DirectPathReady {
		t.Fatalf("expected all direct FIPS capabilities, got %#v", got)
	}
	for _, call := range calls {
		for _, arg := range call.args {
			if arg == "add" || arg == "del" || arg == "delete" || arg == "replace" || arg == "set" || arg == "start" || arg == "stop" {
				t.Fatalf("probe must be read-only, got %s %v", call.name, call.args)
			}
		}
	}
}

func TestFIPSDirectProbeFailsClosedForMissingServiceOrInterface(t *testing.T) {
	responses := map[string]struct {
		out string
		err error
	}{
		`ubus call service list {"name":"fips"}`: {out: `{}`},
		"ip link show dev fips0 up":                 {err: errors.New("not found")},
		"ip route show default":                     {out: "default via 192.0.2.1 dev wan\n"},
	}
	got := (FIPSDirectProbe{Run: fipsProbeRun(responses, &[]fipsProbeCall{})}).TransportCapabilities()
	if got.FIPSServiceReady || got.FIPSInterfaceUp || !got.DirectPathReady {
		t.Fatalf("unavailable evidence must fail closed, got %#v", got)
	}
}

func TestFIPSDirectProbeRejectsFIPSOnlyDefaultRoute(t *testing.T) {
	responses := map[string]struct {
		out string
		err error
	}{
		`ubus call service list {"name":"fips"}`: {out: `{"fips":{"instances":{}}}`},
		"ip link show dev fips0 up":                 {out: "7: fips0: <UP>"},
		"ip route show default":                     {out: "default dev fips0 scope link\n"},
	}
	got := (FIPSDirectProbe{Run: fipsProbeRun(responses, &[]fipsProbeCall{})}).TransportCapabilities()
	if got.FIPSServiceReady || got.DirectPathReady {
		t.Fatalf("empty service or fips-only route is not ready: %#v", got)
	}
}

func TestFIPSDirectProbeRejectsMalformedServiceInventory(t *testing.T) {
	responses := map[string]struct {
		out string
		err error
	}{
		`ubus call service list {"name":"fips"}`: {out: "not-json"},
		"ip link show dev fips0 up":                 {out: "7: fips0: <UP>"},
		"ip route show default":                     {out: "default via 192.0.2.1 dev wan\n"},
	}
	got := (FIPSDirectProbe{Run: fipsProbeRun(responses, &[]fipsProbeCall{})}).TransportCapabilities()
	if got.FIPSServiceReady {
		t.Fatalf("malformed service inventory must fail closed: %#v", got)
	}
}
