package upstream_detector

import "testing"

// The detector already tells the upstream session manager about interface
// events. The MPTCP bond needs the same events so it can add a subflow when an
// uplink appears and withdraw it when it goes away.
//
// The bond is wired in through a narrow local interface (InterfaceEventSink)
// rather than importing mptcp_bonding directly, so:
//   * upstream_detector keeps no dependency on the bonding module,
//   * the call-through is testable with a fake sink,
//   * a node without a bond passes no sink and nothing changes.

type fakeSink struct {
	ups     []string
	downs   []string
	addrs   []string
	deleted []string
}

func (f *fakeSink) HandleInterfaceUp(iface, addr string) error {
	f.ups = append(f.ups, iface+"|"+addr)
	return nil
}
func (f *fakeSink) HandleInterfaceDown(iface string) error {
	f.downs = append(f.downs, iface)
	return nil
}
func (f *fakeSink) HandleAddressAdded(iface, addr string) error {
	f.addrs = append(f.addrs, iface+"|"+addr)
	return nil
}
func (f *fakeSink) HandleAddressDeleted(iface, addr string) error {
	f.deleted = append(f.deleted, iface+"|"+addr)
	return nil
}

func newTestDetector(t *testing.T, sink InterfaceEventSink) *upstreamDetector {
	t.Helper()
	return &upstreamDetector{bondSink: sink}
}

func TestDetectorForwardsInterfaceUp(t *testing.T) {
	fs := &fakeSink{}
	d := newTestDetector(t, fs)
	d.handleInterfaceUp(NetworkEvent{
		InterfaceName: "lan1",
		Address:       "10.0.0.7",
		GatewayIP:     "10.0.0.1",
		InterfaceInfo: &InterfaceInfo{},
	})
	if len(fs.ups) != 1 || fs.ups[0] != "lan1|10.0.0.7" {
		t.Errorf("interface-up must reach the bond sink with its own address, not the gateway, got %v", fs.ups)
	}
}

func TestDetectorInterfaceUpWithoutAddressDoesNotWithdraw(t *testing.T) {
	fs := &fakeSink{}
	d := newTestDetector(t, fs)
	d.handleInterfaceUp(NetworkEvent{
		InterfaceName: "lan1",
		GatewayIP:     "10.0.0.1",
		InterfaceInfo: &InterfaceInfo{},
	})
	if len(fs.ups) != 0 {
		t.Errorf("an up event without an IPv4 address must not register an endpoint, got %v", fs.ups)
	}
}

func TestDetectorFallsBackToInterfaceInfoAddress(t *testing.T) {
	fs := &fakeSink{}
	d := newTestDetector(t, fs)
	d.handleAddressAdded(NetworkEvent{
		InterfaceName: "phy1-sta0",
		GatewayIP:     "10.32.64.1",
		InterfaceInfo: &InterfaceInfo{IPAddresses: []string{"10.32.76.220/20", "fe80::1/64"}},
	})
	if len(fs.addrs) != 1 || fs.addrs[0] != "phy1-sta0|10.32.76.220" {
		t.Errorf("address-added must use the interface address from InterfaceInfo, got %v", fs.addrs)
	}
}

func TestDetectorForwardsInterfaceDown(t *testing.T) {
	fs := &fakeSink{}
	d := newTestDetector(t, fs)
	d.handleInterfaceDown(NetworkEvent{InterfaceName: "phy0-sta0"})
	if len(fs.downs) != 1 || fs.downs[0] != "phy0-sta0" {
		t.Errorf("interface-down must reach the bond sink, got %v", fs.downs)
	}
}

func TestDetectorForwardsAddressAdded(t *testing.T) {
	fs := &fakeSink{}
	d := newTestDetector(t, fs)
	d.handleAddressAdded(NetworkEvent{
		InterfaceName: "phy0-sta0",
		Address:       "10.2.0.7",
		GatewayIP:     "10.2.0.1",
		InterfaceInfo: &InterfaceInfo{},
	})
	if len(fs.addrs) != 1 || fs.addrs[0] != "phy0-sta0|10.2.0.7" {
		t.Errorf("address-added must reach the bond sink with the interface address, not the gateway, got %v", fs.addrs)
	}
}

func TestDetectorForwardsAddressDeleted(t *testing.T) {
	fs := &fakeSink{}
	d := newTestDetector(t, fs)
	d.handleAddressDeleted(NetworkEvent{InterfaceName: "phy0-sta0", Address: "10.2.0.7"})
	if len(fs.deleted) != 1 || fs.deleted[0] != "phy0-sta0|10.2.0.7" {
		t.Errorf("address-deleted must reach the bond sink with the vanished address, got %v", fs.deleted)
	}
}

func TestDetectorWithoutSinkIsInert(t *testing.T) {
	// Every node that has not opted into a bond passes no sink. The detector
	// must behave exactly as before -- no nil panic on any event path.
	d := newTestDetector(t, nil)
	d.handleInterfaceUp(NetworkEvent{InterfaceName: "lan1", GatewayIP: "192.168.2.1", InterfaceInfo: &InterfaceInfo{}})
	d.handleInterfaceDown(NetworkEvent{InterfaceName: "lan1"})
	d.handleAddressAdded(NetworkEvent{InterfaceName: "lan1", GatewayIP: "192.168.2.1", InterfaceInfo: &InterfaceInfo{}})
	d.handleAddressDeleted(NetworkEvent{InterfaceName: "lan1"})
}

func TestSeedBondUplinksFeedsExistingUpInterfaces(t *testing.T) {
	fs := &fakeSink{}
	ud := &upstreamDetector{bondSink: fs}
	ud.seedBondUplinks([]*InterfaceInfo{
		{Name: "phy0-sta0", IsUp: true, IPAddresses: []string{"192.0.2.10/24", "fe80::1/64"}},
		{Name: "phy1-sta0", IsUp: true, IPAddresses: []string{"198.51.100.7/16"}},
		{Name: "phy2-ap0", IsUp: true, IsBridge: true, IPAddresses: []string{"192.168.99.1"}},
		{Name: "phy3-sta0", IsUp: false, IPAddresses: []string{"203.0.113.9"}},
		{Name: "phy4-sta0", IsUp: true, IPAddresses: []string{"fe80::2/64"}},
	})
	if len(fs.ups) != 2 {
		t.Fatalf("want the two up non-bridge IPv4 interfaces seeded, got %v", fs.ups)
	}
	if fs.ups[0] != "phy0-sta0|192.0.2.10" || fs.ups[1] != "phy1-sta0|198.51.100.7" {
		t.Errorf("seeded uplinks wrong: %v", fs.ups)
	}
}

func TestSetBondReconcilerIsExposed(t *testing.T) {
	// The interface must offer a setter, mirroring SetUpstreamSessionManager,
	// so main.go can wire the bond without a constructor change.
	var d UpstreamDetector
	d = &upstreamDetector{}
	d.SetBondReconciler(&fakeSink{})
}
