package mptcp_bonding

import (
	"net"
	"strings"
	"testing"
)

func validPeersConfig() *Config {
	return &Config{
		Enabled: true,
		Policy:  PolicyAll,
		Peers: []Peer{
			{ID: "ams", Endpoint: "203.0.113.10:65101", Method: "chacha20-ietf-poly1305",
				Credential: "seed-a", Metric: "bytes", PricePerStep: 1, StepSize: 1 << 20},
			{ID: "fra", Endpoint: "203.0.113.11:65101", Method: "chacha20-ietf-poly1305",
				Credential: "seed-b", Metric: "bytes", PricePerStep: 2, StepSize: 1 << 20},
		},
		Uplinks:     []Uplink{{Interface: "eth1"}, {Interface: "phy1-sta0"}},
		FwMark:      "0x1",
		FwMarkTable: 100,
	}
}

func TestEffectivePeersSynthesisesLegacyServer(t *testing.T) {
	c := validConfig()
	peers := c.EffectivePeers()
	if len(peers) != 1 {
		t.Fatalf("got %d peers, want 1", len(peers))
	}
	p := peers[0]
	if p.ID != c.Server || p.Endpoint != c.Server {
		t.Errorf("legacy peer = %+v, want endpoint %q", p, c.Server)
	}
	if p.Method != c.Method {
		t.Errorf("method = %q, want %q", p.Method, c.Method)
	}
	if p.Credential != c.Password {
		t.Errorf("credential was not carried over")
	}
	if p.Transport != c.EffectiveTransport() {
		t.Errorf("transport = %q, want %q", p.Transport, c.EffectiveTransport())
	}
}

func TestEffectivePeersDefaultsIDMethodTransport(t *testing.T) {
	c := &Config{Enabled: true, Peers: []Peer{{Endpoint: "198.51.100.7:65101"}}}
	peers := c.EffectivePeers()
	if len(peers) != 1 {
		t.Fatalf("got %d peers", len(peers))
	}
	if peers[0].ID != peers[0].Endpoint {
		t.Errorf("ID = %q, want endpoint", peers[0].ID)
	}
	if peers[0].Method != DefaultMethod {
		t.Errorf("method = %q, want %q", peers[0].Method, DefaultMethod)
	}
	if peers[0].Transport != TransportAdvertisedAddress {
		t.Errorf("transport = %q, want default", peers[0].Transport)
	}
}

func TestPeersConfigValidatesWithoutLegacyFields(t *testing.T) {
	c := validPeersConfig()
	if err := c.Validate(); err != nil {
		t.Fatalf("peers config must validate: %v", err)
	}
}

func TestPeersConfigRejectsDuplicatesAndBadEndpoints(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantSub string
	}{
		{"duplicate id", func(c *Config) { c.Peers[1].ID = c.Peers[0].ID }, "listed twice"},
		{"duplicate endpoint", func(c *Config) { c.Peers[1].Endpoint = c.Peers[0].Endpoint }, "listed twice"},
		{"missing endpoint", func(c *Config) { c.Peers[0].Endpoint = "" }, "endpoint is required"},
		{"endpoint without port", func(c *Config) { c.Peers[0].Endpoint = "203.0.113.10" }, "host:port"},
		{"bad port", func(c *Config) { c.Peers[0].Endpoint = "203.0.113.10:0" }, "not a valid port"},
		{"unknown transport", func(c *Config) { c.Peers[0].Transport = "carrier-pigeon" }, "transport"},
		{"unknown metric", func(c *Config) { c.Peers[0].Metric = "furlongs" }, "metric"},
		{"price without step", func(c *Config) { c.Peers[0].StepSize = 0 }, "both price_per_step and step_size"},
		{"step without price", func(c *Config) { c.Peers[0].PricePerStep = 0 }, "both price_per_step and step_size"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := validPeersConfig()
			tc.mutate(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("got %v, want error containing %q", err, tc.wantSub)
			}
		})
	}
}

func TestPeersAreNeverSteeredIntoSelf(t *testing.T) {
	c := validPeersConfig()
	for _, p := range c.EffectivePeers() {
		host, _, _ := net.SplitHostPort(p.Endpoint)
		if c.ShouldSteer(net.ParseIP("10.1.2.3"), net.ParseIP(host)) {
			t.Errorf("traffic to peer %q must not be steered into the bond", p.ID)
		}
	}
}

func TestLocalDontSteerAddrsIncludesEveryPeer(t *testing.T) {
	c := validPeersConfig()
	addrs := c.LocalDontSteerAddrs()
	for _, want := range []string{"203.0.113.10", "203.0.113.11"} {
		found := false
		for _, a := range addrs {
			if a == want {
				found = true
			}
		}
		if !found {
			t.Errorf("LocalDontSteerAddrs = %v, missing %s", addrs, want)
		}
	}
}

func TestPricePerGiB(t *testing.T) {
	p := Peer{Metric: "bytes", PricePerStep: 1, StepSize: 1 << 20}
	got, ok := p.PricePerGiB()
	if !ok || got != 1024 {
		t.Errorf("PricePerGiB = %v, %v; want 1024, true", got, ok)
	}
	if _, ok := (Peer{PricePerStep: 1, StepSize: 1}).PricePerGiB(); ok {
		t.Error("a peer without a byte metric must not claim a GiB price")
	}
	if _, ok := (Peer{Metric: "milliseconds", PricePerStep: 1, StepSize: 1000}).PricePerGiB(); ok {
		t.Error("a millisecond peer must not be compared as bytes")
	}
}
