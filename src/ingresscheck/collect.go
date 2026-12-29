package ingresscheck

import (
	"encoding/json"
	"fmt"
	"strings"
)

// The WAN interfaces this package reads. They are package variables rather
// than constants so the collector can be pointed elsewhere in tests — the same
// seam src/cmd/tollgate-cli/ssl.go uses for its init-script paths.
var (
	// WANInterface is the IPv4 uplink interface.
	WANInterface = "wan"
	// WAN6Interface is the IPv6 uplink interface.
	WAN6Interface = "wan6"
)

// ubusRunner runs one read-only command and returns its stdout. It is a
// package-level variable so the collector is unit-testable without a router:
// every test in this package supplies its own runner, and the production one
// is the only place a process is executed.
type ubusRunner func(name string, args ...string) (string, error)

// runner is the seam the CLI fills in. It is nil until the command package
// installs one, and a nil runner yields "nothing readable" rather than a panic.
var runner ubusRunner

// SetRunner installs the read-only command runner. The command layer passes
// its own exec-based reader; nothing in this package ever constructs one.
func SetRunner(r func(name string, args ...string) (string, error)) {
	runner = r
}

// interfaceStatus is the slice of `ubus call network.interface.<if> status`
// this package needs. Everything else the call returns is ignored: the
// addresses are the only facts that decide the verdict.
type interfaceStatus struct {
	Up   bool `json:"up"`
	IPv4 []struct {
		Address string `json:"address"`
	} `json:"ipv4-address"`
	IPv6 []struct {
		Address string `json:"address"`
	} `json:"ipv6-address"`
}

// Collect reads the WAN addresses through the installed runner. It performs
// exactly two read-only calls and nothing else; an interface that does not
// answer is named in Facts.Unreadable rather than silently dropped, so a
// router whose uplink could not be read is visibly that.
//
// The runner is passed explicitly by tests and taken from the package seam by
// the command layer; a nil runner is legal and yields no addresses.
func Collect(run func(name string, args ...string) (string, error)) Facts {
	if run == nil {
		run = runner
	}
	var facts Facts
	if run == nil {
		facts.Unreadable = []string{WANInterface, WAN6Interface}
		return facts
	}

	v4, err := readInterface(run, WANInterface)
	if err != nil {
		facts.Unreadable = append(facts.Unreadable, WANInterface)
	} else {
		facts.WAN4 = v4
	}

	v6, err := readInterface(run, WAN6Interface)
	if err != nil {
		facts.Unreadable = append(facts.Unreadable, WAN6Interface)
	} else {
		facts.WAN6 = v6
	}
	return facts
}

// readInterface reads one interface's status and returns every address it
// carries, IPv4 and IPv6 alike: an uplink that carries both families is read
// once, and the classifier decides which family matters.
func readInterface(run func(name string, args ...string) (string, error), iface string) ([]string, error) {
	out, err := run("ubus", "call", "network.interface."+iface, "status")
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", iface, err)
	}
	var status interfaceStatus
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		return nil, fmt.Errorf("read %s: %w", iface, err)
	}
	var addrs []string
	for _, a := range status.IPv4 {
		if strings.TrimSpace(a.Address) != "" {
			addrs = append(addrs, strings.TrimSpace(a.Address))
		}
	}
	for _, a := range status.IPv6 {
		if strings.TrimSpace(a.Address) != "" {
			addrs = append(addrs, strings.TrimSpace(a.Address))
		}
	}
	return addrs, nil
}
