package config_manager

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The venue preset composes the two opt-in planes the deployment matrix marks
// as proven in-repo: the RADIUS responder (Mode A, loopback) and an MPTCP bond
// uplink. These tests pin the two invariants that make the composition safe
// (loopback-only auth, guest-only bond) and the purity of the renderer.

func validVenueInputs() VenueProfileInputs {
	return VenueProfileInputs{
		RadiusSecretsFile: "/etc/tollgate/radius-clients.conf",
		BondServer:        "203.0.113.10:65101",
		BondMethod:        "chacha20-ietf-poly1305",
		BondPassword:      "fixture-value-not-a-secret",
		BondUplinks: []MPTCPUplinkConfig{
			{Interface: "lan1", Address: "192.168.2.15"},
			{Interface: "br-private", Address: "10.63.101.1"},
		},
		SteeringCIDR: "10.115.249.0/24",
	}
}

func TestVenueProfileRendersRadiusAndBond(t *testing.T) {
	base := *NewDefaultConfig()
	before := base

	out, err := ApplyVenueProfile(base, validVenueInputs())
	if err != nil {
		t.Fatalf("ApplyVenueProfile: %v", err)
	}

	// RADIUS: enabled, loopback (Mode A), pap/time, pointing at the secrets
	// file the operator supplied.
	if !out.Radius.Enabled {
		t.Fatal("venue preset left the responder disabled")
	}
	if out.Radius.Listen != "127.0.0.1:1812" {
		t.Fatalf("radius listen = %q, want loopback 127.0.0.1:1812", out.Radius.Listen)
	}
	if out.Radius.SecretsFile != "/etc/tollgate/radius-clients.conf" {
		t.Fatalf("radius secrets_file = %q", out.Radius.SecretsFile)
	}
	if out.Radius.Mode != "pap" || out.Radius.SessionUnit != "time" {
		t.Fatalf("radius mode/unit = %q/%q, want pap/time", out.Radius.Mode, out.Radius.SessionUnit)
	}

	// Bond: enabled, guest-only (D5), carrying the operator's uplinks and the
	// schema defaults for the tuning fields.
	bond := out.MPTCPBonding
	if !bond.Enabled {
		t.Fatal("venue preset left the bond disabled")
	}
	if bond.Policy != "guest_only" {
		t.Fatalf("bond policy = %q, want guest_only (management access must survive a broken bond)", bond.Policy)
	}
	if bond.Server != "203.0.113.10:65101" || bond.Method != "chacha20-ietf-poly1305" {
		t.Fatalf("bond server/method = %q/%q", bond.Server, bond.Method)
	}
	if len(bond.Uplinks) != 2 || bond.Uplinks[0].Interface != "lan1" {
		t.Fatalf("bond uplinks = %+v", bond.Uplinks)
	}
	if bond.SteeringCIDR != "10.115.249.0/24" {
		t.Fatalf("bond steering_cidr = %q", bond.SteeringCIDR)
	}
	// The shipped defaults already carry 8 subflows; the preset must keep
	// them, not overwrite them with the uplink count.
	if bond.Subflows != 8 || bond.SocksPort != 1081 || bond.TproxyPort != 1082 {
		t.Fatalf("bond defaults = subflows %d, socks %d, tproxy %d", bond.Subflows, bond.SocksPort, bond.TproxyPort)
	}
	if bond.FwMark != "0x1" || bond.FwMarkTable != 100 {
		t.Fatalf("bond fwmark = %q table %d", bond.FwMark, bond.FwMarkTable)
	}
	if bond.Transport != "advertised-address" {
		t.Fatalf("bond transport = %q, want the historic default", bond.Transport)
	}

	// Purity: the renderer must not touch the caller's config.
	if !reflect.DeepEqual(base, before) {
		t.Fatal("ApplyVenueProfile mutated the base config")
	}
	if base.Radius.Enabled {
		t.Fatal("the base config's responder was enabled in place")
	}
}

func TestVenueProfileFillsBondDefaultsFromZeroBase(t *testing.T) {
	// A zero base exercises every default-filling branch (empty listen,
	// zero ports/marks/subflows) rather than reading them off the shipped
	// defaults.
	var base Config
	out, err := ApplyVenueProfile(base, validVenueInputs())
	if err != nil {
		t.Fatalf("ApplyVenueProfile(zero base): %v", err)
	}
	if out.Radius.Listen != "127.0.0.1:1812" {
		t.Fatalf("default listen = %q, want 127.0.0.1:1812", out.Radius.Listen)
	}
	bond := out.MPTCPBonding
	if bond.Subflows != 2 || bond.SocksPort != 1081 || bond.TproxyPort != 1082 ||
		bond.FwMark != "0x1" || bond.FwMarkTable != 100 || bond.Transport != "advertised-address" {
		t.Fatalf("defaults not filled on a zero base: %+v", bond)
	}
}

func TestVenueProfilePreservesExplicitLoopbackListen(t *testing.T) {
	base := *NewDefaultConfig()
	base.Radius.Listen = "127.0.0.1:11812"
	out, err := ApplyVenueProfile(base, validVenueInputs())
	if err != nil {
		t.Fatalf("ApplyVenueProfile: %v", err)
	}
	if out.Radius.Listen != "127.0.0.1:11812" {
		t.Fatalf("listen = %q, want the operator's explicit loopback port preserved", out.Radius.Listen)
	}
}

func TestVenueProfileRequiresSecretsFile(t *testing.T) {
	base := *NewDefaultConfig()
	in := validVenueInputs()
	in.RadiusSecretsFile = "   "
	out, err := ApplyVenueProfile(base, in)
	if err == nil {
		t.Fatal("a venue preset without a secrets file rendered")
	}
	if !reflect.DeepEqual(out, base) {
		t.Fatal("a refused render returned a changed config")
	}
}

func TestVenueProfileRefusesNonLoopbackOrMalformedListen(t *testing.T) {
	for _, listen := range []string{
		"10.0.0.1:1812",  // LAN: a deliberate Mode B decision, not Mode A
		"127.0.0.1",      // not host:port
		"localhost:1812", // hostname, not a loopback IP literal
		"0.0.0.0:1812",   // wildcard
		"[::1]:1812",     // IPv6 loopback is fine... checked below
	} {
		if listen == "[::1]:1812" {
			continue // loopback, asserted in the positive case below
		}
		base := *NewDefaultConfig()
		base.Radius.Listen = listen
		if _, err := ApplyVenueProfile(base, validVenueInputs()); err == nil {
			t.Errorf("listen %q was accepted; Mode A must refuse a non-loopback address", listen)
		}
	}

	// IPv6 loopback is a loopback address and must be accepted.
	base := *NewDefaultConfig()
	base.Radius.Listen = "[::1]:1812"
	if _, err := ApplyVenueProfile(base, validVenueInputs()); err != nil {
		t.Fatalf("IPv6 loopback listen was refused: %v", err)
	}
}

func TestVenueProfileRefusesInvalidBond(t *testing.T) {
	for name, mutate := range map[string]func(*VenueProfileInputs){
		"single uplink":     func(in *VenueProfileInputs) { in.BondUplinks = in.BondUplinks[:1] },
		"empty server":      func(in *VenueProfileInputs) { in.BondServer = "" },
		"server no port":    func(in *VenueProfileInputs) { in.BondServer = "203.0.113.10" },
		"empty method":      func(in *VenueProfileInputs) { in.BondMethod = "" },
		"empty password":    func(in *VenueProfileInputs) { in.BondPassword = "" },
		"empty steering":    func(in *VenueProfileInputs) { in.SteeringCIDR = "" },
		"steering not cidr": func(in *VenueProfileInputs) { in.SteeringCIDR = "not-a-cidr" },
		"duplicate uplink": func(in *VenueProfileInputs) {
			in.BondUplinks[1].Interface = in.BondUplinks[0].Interface
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := *NewDefaultConfig()
			in := validVenueInputs()
			mutate(&in)
			out, err := ApplyVenueProfile(base, in)
			if err == nil {
				t.Fatal("an invalid bond rendered successfully")
			}
			if !reflect.DeepEqual(out, base) {
				t.Fatal("a refused render returned a changed config")
			}
		})
	}
}

func TestVenueProfileDoesNotAliasCallerUplinks(t *testing.T) {
	in := validVenueInputs()
	out, err := ApplyVenueProfile(*NewDefaultConfig(), in)
	if err != nil {
		t.Fatalf("ApplyVenueProfile: %v", err)
	}
	in.BondUplinks[0].Interface = "mutated-after-render"
	if out.MPTCPBonding.Uplinks[0].Interface != "lan1" {
		t.Fatalf("rendered config aliases the caller's uplink slice: %q", out.MPTCPBonding.Uplinks[0].Interface)
	}
}

func TestRenderProfileVenueJSON(t *testing.T) {
	data, err := RenderProfile(ProfileVenue, *NewDefaultConfig(), validVenueInputs())
	if err != nil {
		t.Fatalf("RenderProfile(venue): %v", err)
	}
	for _, want := range []string{`"radius"`, `"mptcp_bonding"`, `"enabled": true`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("rendered JSON is missing %s:\n%s", want, data)
		}
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("rendered JSON does not round-trip: %v", err)
	}
	if !cfg.Radius.Enabled || !cfg.MPTCPBonding.Enabled {
		t.Fatalf("rendered JSON did not enable both planes: %+v", cfg)
	}
}

func TestRenderProfileRejectsUnimplementedProfiles(t *testing.T) {
	for _, profile := range []Profile{ProfileVenueRoaming, ProfileHeadend, Profile("nonsense")} {
		_, err := RenderProfile(profile, *NewDefaultConfig(), validVenueInputs())
		if err == nil || !strings.Contains(err.Error(), "not implemented") {
			t.Errorf("RenderProfile(%q) error = %v, want an explicit not-implemented refusal", profile, err)
		}
	}
}

func TestRenderProfilePropagatesVenueError(t *testing.T) {
	in := validVenueInputs()
	in.RadiusSecretsFile = ""
	if _, err := RenderProfile(ProfileVenue, *NewDefaultConfig(), in); err == nil {
		t.Fatal("RenderProfile(venue) swallowed an invalid input")
	}
}

func TestRenderProfileJSONErrorBranch(t *testing.T) {
	// A Config always marshals; a channel never does. Exercising the helper
	// directly keeps its error branch reachable rather than dead code.
	if _, err := renderProfileJSON(make(chan int)); err == nil {
		t.Fatal("renderProfileJSON marshalled an unmarshalable value")
	}
}
