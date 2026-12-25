package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/brag"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// publishRelayFn is the delivery seam; tests replace it and never touch a relay.
var publishRelayFn = brag.PublishToRelays

func (s *CLIServer) publisherForConfig(cfg *config_manager.Config) (*brag.Publisher, error) {
	ids := s.configManager.GetIdentities()
	if ids == nil {
		return nil, fmt.Errorf("identities are unavailable; cannot sign brag/wifistr events")
	}
	sk := ""
	if owned, err := ids.GetOwnedIdentity("merchant"); err == nil && owned != nil {
		sk = owned.PrivateKey
	} else {
		for _, o := range ids.OwnedIdentities {
			if strings.TrimSpace(o.PrivateKey) != "" {
				sk = o.PrivateKey
				break
			}
		}
	}
	if len(sk) != 64 {
		return nil, fmt.Errorf("no valid merchant signing identity is available")
	}
	key := fmt.Sprintf("%t|%s|%v|%v|%s", cfg.BragEnabled, cfg.BragGeohash, cfg.BragRelays, cfg.WifistrRelays, sk[:8])
	if s.bragPublisher != nil && s.bragKey == key {
		return s.bragPublisher, nil
	}
	p := brag.NewPublisher(brag.Config{
		Enabled:       cfg.BragEnabled,
		Geohash:       cfg.BragGeohash,
		Relays:        cfg.BragRelays,
		WifistrRelays: cfg.WifistrRelays,
	}, sk, publishRelayFn)
	s.bragPublisher = p
	s.bragKey = key
	return p, nil
}

func parseAggregates(args []string) (map[string]uint64, error) {
	out := map[string]uint64{}
	for _, arg := range args {
		kv := strings.SplitN(arg, "=", 2)
		if len(kv) != 2 {
			return nil, fmt.Errorf("aggregate %q must be key=value", arg)
		}
		n, err := strconv.ParseUint(kv[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("aggregate %q value must be a non-negative whole number", kv[0])
		}
		out[kv[0]] = n
	}
	return out, nil
}

// handlePublishCommand is the owner-only brag/wifistr admin surface. Every
// publish action requires brag_enabled=true, a coarse geohash, relays and the
// publisher's rate limit. `status` is read-only and carries no key material.
func (s *CLIServer) handlePublishCommand(args []string) CLIResponse {
	if s.configManager == nil {
		return CLIResponse{Success: false, Error: "Config manager not available", Timestamp: time.Now()}
	}
	if len(args) == 0 {
		return CLIResponse{Success: false, Error: "publish command requires an action (status, profile, milestone, heartbeat, wifistr)", Timestamp: time.Now()}
	}
	cfg := s.configManager.GetConfig()
	if cfg == nil {
		return CLIResponse{Success: false, Error: "No configuration available", Timestamp: time.Now()}
	}
	action := args[0]
	if action == "status" {
		return CLIResponse{
			Success: true,
			Message: "Brag/wifistr publishing status (opt-in; no secrets)",
			Data: map[string]interface{}{
				"enabled":        cfg.BragEnabled,
				"geohash":        cfg.BragGeohash,
				"geohash_coarse": cfg.BragGeohash != "" && len(cfg.BragGeohash) <= brag.MaxGeohashLen,
				"brag_relays":    len(cfg.BragRelays),
				"wifistr_relays": len(cfg.WifistrRelays),
				"actions":        []string{"profile", "milestone", "heartbeat", "wifistr"},
			},
			Timestamp: time.Now(),
		}
	}

	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	pub, err := s.publisherForConfig(cfg)
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	switch action {
	case "profile":
		if len(args) < 2 {
			return CLIResponse{Success: false, Error: "publish profile requires <name> [about...]", Timestamp: time.Now()}
		}
		about := strings.Join(args[2:], " ")
		if err := pub.PublishProfile(ctx, args[1], about); err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		return CLIResponse{Success: true, Message: "kind-0 profile published (coarse geohash only)", Timestamp: time.Now()}
	case "milestone":
		if len(args) < 2 {
			return CLIResponse{Success: false, Error: "publish milestone requires <summary> [key=value ...]", Timestamp: time.Now()}
		}
		aggs, err := parseAggregates(args[2:])
		if err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		if err := pub.PublishMilestone(ctx, args[1], aggs); err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		return CLIResponse{Success: true, Message: "kind-1 aggregate milestone published", Timestamp: time.Now()}
	case "heartbeat":
		aggs, err := parseAggregates(args[1:])
		if err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		if err := pub.PublishStatus(ctx, aggs); err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		return CLIResponse{Success: true, Message: "kind-30078 aggregate status published", Timestamp: time.Now()}
	case "wifistr":
		if len(args) < 2 {
			return CLIResponse{Success: false, Error: "publish wifistr requires an explicit guest <ssid> [captive|open]", Timestamp: time.Now()}
		}
		captive := true
		if len(args) > 2 {
			captive = strings.ToLower(args[2]) != "open"
		}
		if err := pub.PublishWifistr(ctx, args[1], captive); err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		return CLIResponse{Success: true, Message: "kind-38787 wifistr event published (security None, no credentials)", Timestamp: time.Now()}
	default:
		return CLIResponse{Success: false, Error: fmt.Sprintf("Unknown publish action %q (supported: status, profile, milestone, heartbeat, wifistr)", action), Timestamp: time.Now()}
	}
}
