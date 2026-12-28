package wireless_gateway_manager

import (
	"context"
	"fmt"
	"time"
)

const (
	MinVendorIEInterval = time.Second
	MaxVendorIEInterval = time.Hour
)

// VendorIEAdvertisementSource supplies the current unsigned discovery hint.
// Returning false means "do not emit now" (for example config disabled).
type VendorIEAdvertisementSource func() (TollGateAdvertisement, bool)

// VendorIEEmitterScheduler periodically emits the guest-only vendor IE hint.
// Emission remains gated by the processor's enabled flag and by the guest-only
// hostapd targeting inside EmitTollGateVendorIE.
type VendorIEEmitterScheduler struct {
	processor *VendorElementProcessor
	interval  time.Duration
	source    VendorIEAdvertisementSource
}

func NewVendorIEEmitterScheduler(processor *VendorElementProcessor, interval time.Duration, source VendorIEAdvertisementSource) (*VendorIEEmitterScheduler, error) {
	if interval < MinVendorIEInterval || interval > MaxVendorIEInterval {
		return nil, fmt.Errorf("wireless: vendor IE emit interval must be %s..%s", MinVendorIEInterval, MaxVendorIEInterval)
	}
	if processor == nil {
		return nil, fmt.Errorf("wireless: vendor IE processor is required")
	}
	if source == nil {
		return nil, fmt.Errorf("wireless: vendor IE advertisement source is required")
	}
	return &VendorIEEmitterScheduler{processor: processor, interval: interval, source: source}, nil
}

func (s *VendorIEEmitterScheduler) EmitOnce() error {
	if s == nil || s.processor == nil || s.source == nil {
		return nil
	}
	adv, ok := s.source()
	if !ok {
		return nil
	}
	return EmitTollGateVendorIE(s.processor, adv)
}

// Run emits once at start (capability-gated/no-op if disabled or no guest AP)
// and then at the configured interval until ctx is cancelled.
func (s *VendorIEEmitterScheduler) Run(ctx context.Context) {
	if s == nil {
		return
	}
	_ = s.EmitOnce()
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.EmitOnce()
		}
	}
}
