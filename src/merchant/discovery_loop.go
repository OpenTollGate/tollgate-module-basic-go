package merchant

import (
	"context"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"github.com/sirupsen/logrus"
)

// startDiscoveryPublisher runs the republish loop for the lifetime of ctx.
// It is the only place a gate decides to announce itself, and it is
// deliberately dull: build the advert from config, publish it, wait, repeat.
//
// Nothing here invents a value. The advert comes from CreateAdvertisement,
// which reads config; the country comes from config; the relays come from
// config. If the operator turned publishing off, this returns immediately and
// the gate never opens a socket.
//
// Failure is logged and the loop continues rather than exiting. A gate whose
// relays are all unreachable is still serving the customers it has; taking the
// process down over a discovery failure would be a worse outcome than an
// undiscoverable gate that says so in the log.
func (m *Merchant) startDiscoveryPublisher(ctx context.Context, st DiscoveryState, interval time.Duration, pub relayPublisher, log logrus.FieldLogger) {
	m.startDiscoveryPublisherWith(ctx, st, interval, pub, func() (nostr.Event, error) {
		return m.advertForPublish(st.Country)
	}, log)
}

// startDiscoveryPublisherWith is the same loop with the advert source injected,
// so the CADENCE can be tested without a fully constructed Merchant. The
// production path above is a two-line wrapper; nothing else differs.
func (m *Merchant) startDiscoveryPublisherWith(ctx context.Context, st DiscoveryState, interval time.Duration, pub relayPublisher, build func() (nostr.Event, error), log logrus.FieldLogger) {
	if !st.Enabled {
		return
	}
	if log == nil {
		log = logrus.New()
	}
	publishOnce := func() {
		ev, err := build()
		if err != nil {
			log.WithError(err).Warn("discovery: could not build the advert; nothing published")
			return
		}
		if err := PublishIfEnabled(ctx, pub, st, ev); err != nil {
			log.WithError(err).Warn("discovery: advert not published")
			return
		}
		log.WithField("relays", len(st.Relays)).Info("discovery: advert published")
	}

	// Publish immediately, then on the interval. Waiting one full interval
	// before the first publish would leave a freshly started gate invisible for
	// twenty minutes, which is the opposite of what an operator who just turned
	// discovery on expects.
	publishOnce()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			publishOnce()
		}
	}
}
