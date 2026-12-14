package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/nbd-wtf/go-nostr"
)

// reputationSellerView is the public view of the seller's keys; never a
// private key.
type reputationSellerView struct {
	Period   uint64 `json:"period"`
	KeySet   string `json:"key_set"`
	Keys     int    `json:"keys"`
	NextStep string `json:"next_step,omitempty"`
}

// handleReputationCommand is the seller-side surface: the current key set and
// the period certificate. Publishing is explicit; a systemd timer can run
// `tollgate reputation certificate --publish` hourly.
func (s *CLIServer) handleReputationCommand(args []string, flags map[string]string) CLIResponse {
	if s.seller == nil {
		return CLIResponse{Success: false, Error: "reputation seller is not enabled", Timestamp: time.Now()}
	}
	sub := "keys"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "keys":
		period := s.seller.CurrentPeriod()
		set, err := s.seller.EnsurePeriod(period)
		if err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		return CLIResponse{
			Success:   true,
			Message:   "seller token keys",
			Data:      reputationSellerView{Period: period, KeySet: set.KeySetID(), Keys: len(set.Keys)},
			Timestamp: time.Now(),
		}
	case "certificate":
		return s.handleReputationCertificate(flags)
	default:
		return CLIResponse{Success: false, Error: fmt.Sprintf("unknown reputation subcommand %q (supported: keys, certificate)", sub), Timestamp: time.Now()}
	}
}

func (s *CLIServer) handleReputationCertificate(flags map[string]string) CLIResponse {
	period := s.seller.CurrentPeriod()
	if raw := flags["period"]; raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return CLIResponse{Success: false, Error: "invalid period", Timestamp: time.Now()}
		}
		period = n
	}
	tags, err := s.seller.CertificateTags(period)
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}
	identities := s.configManager.GetIdentities()
	if identities == nil {
		return CLIResponse{Success: false, Error: "identities config is nil", Timestamp: time.Now()}
	}
	merchant, err := identities.GetOwnedIdentity("merchant")
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}
	ev := &nostr.Event{
		Kind:      30078,
		CreatedAt: nostr.Timestamp(exitproto.Made(period)),
		Tags:      toNostrTags(tags),
		Content:   "",
	}
	if err := ev.Sign(merchant.PrivateKey); err != nil {
		return CLIResponse{Success: false, Error: fmt.Sprintf("sign certificate: %v", err), Timestamp: time.Now()}
	}
	published, failures := publishCertificate(flags["relays"], ev)
	return CLIResponse{
		Success: true,
		Message: fmt.Sprintf("certificate for period %d signed; %d relay(s) accepted it", period, published),
		Data: map[string]any{
			"event":     ev,
			"published": published,
			"failures":  failures,
		},
		Timestamp: time.Now(),
	}
}

func publishCertificate(relays string, ev *nostr.Event) (int, []string) {
	var failures []string
	accepted := 0
	for _, raw := range strings.Split(relays, ",") {
		url := strings.TrimSpace(raw)
		if url == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		relay, err := nostr.RelayConnect(ctx, url)
		if err != nil {
			failures = append(failures, url+": "+err.Error())
			cancel()
			continue
		}
		err = relay.Publish(ctx, *ev)
		relay.Close()
		cancel()
		if err != nil {
			failures = append(failures, url+": "+err.Error())
			continue
		}
		accepted++
	}
	return accepted, failures
}

func toNostrTags(tags [][]string) nostr.Tags {
	out := make(nostr.Tags, 0, len(tags))
	for _, tag := range tags {
		out = append(out, nostr.Tag(tag))
	}
	return out
}
