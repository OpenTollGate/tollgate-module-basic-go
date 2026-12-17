package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/mptcp_bonding"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollgate_protocol"
	"github.com/nbd-wtf/go-nostr"
)

// peerFromAdvertisement maps a valid kind-10021 bonding advertisement to a
// bond peer. It fails closed on anything that is not an exact bonding advert:
// a missing capability tag is not "bonding with defaults".
func peerFromAdvertisement(ev *nostr.Event) (mptcp_bonding.Peer, error) {
	info, err := tollgate_protocol.ExtractAdvertisementInfo(ev)
	if err != nil {
		return mptcp_bonding.Peer{}, err
	}
	if !info.IsBonding() {
		return mptcp_bonding.Peer{}, fmt.Errorf("advertisement is not a bonding server")
	}
	var pricing *tollgate_protocol.PricingOption
	for i := range info.PricingOptions {
		if info.PricingOptions[i].AssetType == "cashu" {
			pricing = &info.PricingOptions[i]
			break
		}
	}
	if pricing == nil {
		return mptcp_bonding.Peer{}, fmt.Errorf("bonding advertisement has no cashu pricing")
	}
	id := ev.PubKey
	if id == "" {
		id = info.Endpoint
	}
	return mptcp_bonding.Peer{
		ID:              id,
		Endpoint:        info.Endpoint,
		Method:          mptcp_bonding.DefaultMethod,
		Mint:            pricing.MintURL,
		Metric:          info.Metric,
		PricePerStep:    pricing.PricePerStep,
		StepSize:        info.StepSize,
		MinSteps:        pricing.MinSteps,
		PaymentEndpoint: paymentEndpointFor(info.Endpoint),
		Transport:       mptcp_bonding.TransportProxyTerminated,
	}, nil
}

func paymentEndpointFor(bondEndpoint string) string {
	host, _, err := net.SplitHostPort(bondEndpoint)
	if err != nil || host == "" {
		return ""
	}
	return "http://" + net.JoinHostPort(host, "2121") + "/"
}

// httpAdvertFetcher fetches one peer's advert (GET :2121/) and validates the
// signature before returning it.
type httpAdvertFetcher struct {
	URL    string
	Client *http.Client
}

func (f httpAdvertFetcher) Fetch(ctx context.Context) (*nostr.Event, error) {
	client := f.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("advert endpoint %s returned %s", f.URL, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	ev, err := tollgate_protocol.ParseAdvertisementFromBytes(body)
	if err != nil {
		return nil, err
	}
	if err := tollgate_protocol.ValidateAdvertisement(ev); err != nil {
		return nil, err
	}
	return ev, nil
}

// startBondDiscovery polls direct advert URLs and subscribes to configured
// Nostr relays. Static peers remain the seed list; discoveries are added to the
// registry the rehomer reads.
func startBondDiscovery(ctx context.Context, cfg *mptcp_bonding.Config, reg *mptcp_bonding.Registry) {
	if cfg == nil || reg == nil {
		return
	}
	refresh := time.Duration(cfg.AdvertRefresh) * time.Second
	if refresh <= 0 {
		refresh = 5 * time.Minute
	}
	for _, raw := range cfg.AdvertURLs {
		raw := raw
		go pollAdvert(ctx, raw, refresh, reg)
	}
	for _, relayURL := range cfg.DiscoverRelays {
		relayURL := relayURL
		go subscribeRelay(ctx, relayURL, reg)
	}
}

func pollAdvert(ctx context.Context, rawURL string, refresh time.Duration, reg *mptcp_bonding.Registry) {
	fetcher := httpAdvertFetcher{URL: rawURL}
	tick := func() {
		ev, err := fetcher.Fetch(ctx)
		if err != nil {
			mainLogger.WithError(err).Warnf("bond discovery: advert %s failed", rawURL)
			return
		}
		peer, err := peerFromAdvertisement(ev)
		if err != nil {
			mainLogger.WithError(err).Warnf("bond discovery: advert %s rejected", rawURL)
			return
		}
		reg.Update(peer, rawURL)
	}
	tick()
	ticker := time.NewTicker(refresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}

func subscribeRelay(ctx context.Context, relayURL string, reg *mptcp_bonding.Registry) {
	const retry = 30 * time.Second
	for ctx.Err() == nil {
		relay, err := nostr.RelayConnect(ctx, relayURL)
		if err != nil {
			mainLogger.WithError(err).Warnf("bond discovery: relay %s connect failed", relayURL)
			sleepCtx(ctx, retry)
			continue
		}
		sub, err := relay.Subscribe(ctx, nostr.Filters{{
			Kinds: []int{tollgate_protocol.TollGateAdvertisementKind},
			Tags:  nostr.TagMap{"capability": []string{"bonding"}},
		}})
		if err != nil {
			mainLogger.WithError(err).Warnf("bond discovery: relay %s subscribe failed", relayURL)
			relay.Close()
			sleepCtx(ctx, retry)
			continue
		}
		for ev := range sub.Events {
			if err := tollgate_protocol.ValidateAdvertisement(ev); err != nil {
				continue
			}
			peer, err := peerFromAdvertisement(ev)
			if err != nil {
				continue
			}
			reg.Update(peer, relayURL)
		}
		relay.Close()
		sleepCtx(ctx, retry)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
