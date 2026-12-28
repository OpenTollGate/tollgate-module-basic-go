package wireless_gateway_manager

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestVendorIEEmitterSchedulerValidation(t *testing.T) {
	f := &fakeUbus{listOut: "hostapd.phy0-ap0\n"}
	p := newTestProcessor(f)
	src := func() (TollGateAdvertisement, bool) { return TollGateAdvertisement{Version: 1}, true }
	for _, interval := range []time.Duration{0, MinVendorIEInterval / 2, MaxVendorIEInterval + time.Second} {
		if _, err := NewVendorIEEmitterScheduler(p, interval, src); err == nil {
			t.Fatalf("interval %s accepted", interval)
		}
	}
	if _, err := NewVendorIEEmitterScheduler(nil, time.Minute, src); err == nil {
		t.Fatal("nil processor accepted")
	}
	if _, err := NewVendorIEEmitterScheduler(p, time.Minute, nil); err == nil {
		t.Fatal("nil source accepted")
	}
}

func TestVendorIEEmitterSchedulerEmitsOnlyWhenSourceAllows(t *testing.T) {
	f := &fakeUbus{listOut: "hostapd.phy0-ap0\n"}
	p := newTestProcessor(f)
	enabled := false
	sched, err := NewVendorIEEmitterScheduler(p, time.Minute, func() (TollGateAdvertisement, bool) {
		if !enabled {
			return TollGateAdvertisement{}, false
		}
		return TollGateAdvertisement{Version: 1, PricePerStep: 7}, true
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sched.EmitOnce(); err != nil {
		t.Fatal(err)
	}
	if f.setCall() != "" {
		t.Fatalf("source false emitted: %s", f.setCall())
	}
	enabled = true
	if err := sched.EmitOnce(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.setCall(), "dd") || !strings.Contains(f.setCall(), "212121") {
		t.Fatalf("enabled source did not emit TollGate vendor IE: %s", f.setCall())
	}
}

func TestVendorIEEmitterSchedulerRunStopsOnCancel(t *testing.T) {
	f := &fakeUbus{listOut: "hostapd.phy0-ap0\n"}
	p := newTestProcessor(f)
	sched, err := NewVendorIEEmitterScheduler(p, MinVendorIEInterval, func() (TollGateAdvertisement, bool) {
		return TollGateAdvertisement{Version: 1}, true
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { sched.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop on cancel")
	}
}
