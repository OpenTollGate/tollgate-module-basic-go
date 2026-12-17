package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/OpenTollGate/tollgate-module-basic-go/mining"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/sirupsen/logrus"
)

// The mining routes: GET /mining/job and POST /mining/share, the two endpoints an
// ESP32 miner on this LAN uses to buy access with hashes (see main/tollgate_api.c
// in the firmware repository, which serves the identical contract).
//
// Everything policy-shaped lives in the mining package; this file is the wiring:
// where the job comes from (a stratum pool, when the operator configured one),
// which identity is credited (the socket-resolved client, like every other
// money route here), and what the gate charges (the same price_per_step the advert
// publishes).

// miningRuntime is the process-wide mining service, built once at boot when
// config enables it. Nil means "not enabled": the routes are never registered.
var miningRuntime *miningRuntimeState

type miningRuntimeState struct {
	service *mining.Service
	store   *mining.Store
	stats   *mining.MemoryStats
	cancel  context.CancelFunc

	mu     sync.Mutex
	client *mining.StratumClient
}

// settings reads the live config on every request, like every other route: a
// price change through `tollgate config` takes effect without a restart.
func (s *miningRuntimeState) settings() mining.Settings {
	out := mining.Settings{}
	cfg := configManager.GetConfig()
	if cfg == nil {
		return out
	}
	// The gate's price per step is the first accepted mint's price_per_step —
	// the number the kind-10021 advert publishes — so a mining share buys time
	// at exactly the rate a Cashu payment does.
	if len(cfg.AcceptedMints) > 0 {
		out.PricePerStep = cfg.AcceptedMints[0].PricePerStep
	}
	out.StepMs = cfg.Mining.StepMs
	if out.StepMs == 0 {
		out.StepMs = mining.DefaultStepMs
	}
	out.ShareDifficulty = cfg.Mining.ShareDifficulty
	if out.ShareDifficulty <= 0 {
		out.ShareDifficulty = 1
	}
	out.HashpriceSatsPerGhsDay = cfg.Mining.HashpriceSatsPerGhsDay
	return out
}

// identify is the module's one identity rule: the client at the other end of
// the socket, resolved through the DHCP lease then ARP/neighbour tables, and
// canonicalised the way every session key is. A `mac` in the body is never read.
func miningIdentify(r *http.Request) (string, error) {
	return clientMACFromSocket(r)
}

// miningCreditor grants a mining share's allotment through the merchant's own
// AddAllotment, which is create-or-extend with the same anchor rule the firmware
// applies (a live session's start time never moves). It reads the provider per
// call because the boot sequence swaps the placeholder for the real merchant.
func miningCreditor() mining.Creditor {
	return mining.CreditorFunc(func(client, metric string, amount uint64) error {
		m, ok := merchantProvider.inner.GetMerchant().(merchant.MerchantInterface)
		if !ok {
			return errMerchantStarting
		}
		_, err := m.AddAllotment(client, metric, amount)
		return err
	})
}

// initMining builds the service and starts the job source when the operator has
// opted in. It is called from registerAPIHandlers so the routes and the service
// exist before the first request can arrive.
//
// A mining section that is enabled but has no stratum_url logs one warning and
// serves 503 {"error":"no job"} — the honest answer, and the one the firmware
// itself gives when its upstream has not delivered a job yet.
func initMining(cfg *config_manager.Config) (*miningRuntimeState, error) {
	if cfg == nil || !cfg.Mining.Enabled {
		return nil, nil
	}

	store := mining.NewStore()
	// Keep the concrete ledger so /mining/stats can report gateway-wide totals;
	// the Service only sees it through the StatsSource interface.
	stats := mining.NewMemoryStats()
	svc, err := mining.NewService(store, stats, miningCreditor(), func() mining.Settings {
		if miningRuntime == nil {
			return mining.Settings{}
		}
		return miningRuntime.settings()
	}, miningIdentify)
	if err != nil {
		return nil, err
	}

	rt := &miningRuntimeState{service: svc, store: store, stats: stats}

	if cfg.Mining.StratumURL == "" {
		mainLogger.Warn("Mining is enabled without mining.stratum_url: GET /mining/job will answer 503 no job " +
			"(there is no synthetic job; crediting hashes no pool asked for is not an option)")
		return rt, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	rt.cancel = cancel
	client := mining.NewStratumClient(mining.StratumConfig{
		Address:  cfg.Mining.StratumURL,
		Worker:   cfg.Mining.StratumWorker,
		Password: cfg.Mining.StratumPassword,
	}, store)
	rt.client = client
	go func() {
		if err := client.Start(ctx); err != nil {
			mainLogger.WithError(err).Warn("Mining stratum client stopped")
		}
	}()
	mainHelper := logrus.Fields{"pool": cfg.Mining.StratumURL, "worker": cfg.Mining.StratumWorker}
	mainLogger.WithFields(mainHelper).Info("Mining enabled: jobs will be served from the configured stratum pool")
	return rt, nil
}

// stopMining tears the job source down (shutdown, tests).
func stopMining() {
	if miningRuntime == nil {
		return
	}
	if miningRuntime.cancel != nil {
		miningRuntime.cancel()
	}
	if miningRuntime.client != nil {
		_ = miningRuntime.client.Close()
	}
}

// registerMiningRoutes wires the two handlers into the API mux. Only called when
// initMining returned a runtime, so a gateway that has not opted in 404s these
// paths instead of answering them.
func registerMiningRoutes(mux *http.ServeMux, rt *miningRuntimeState) {
	mux.HandleFunc("/mining/job", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /mining/job endpoint")
		CorsMiddleware(requireStarted(rt.service.HandleJob))(w, r)
	})
	mux.HandleFunc("/mining/share", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /mining/share endpoint")
		CorsMiddleware(requireStarted(rt.service.HandleShare))(w, r)
	})
	// The firmware serves /mining/stats, and the interop suite reads
	// proxy.total_accepted from it to decide whether a replayed share was
	// credited twice. Without this route that check cannot be made at all - a
	// single client's hashrate looks identical whether it mined twice or was
	// paid twice - so the suite skips and says so. Serving it closes the gap.
	mux.HandleFunc("/mining/stats", func(w http.ResponseWriter, r *http.Request) {
		CorsMiddleware(func(w http.ResponseWriter, r *http.Request) {
			totals := rt.stats.Totals()
			// Same key names the firmware's api_get_mining_stats emits, so the
			// interop suite reads one shape from either implementation.
			proxy := map[string]any{
				"total_shares":   totals.TotalShares,
				"total_accepted": totals.TotalAccepted,
				"total_rejected": totals.TotalRejected,
				"active_miners":  totals.ActiveMiners,
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{"proxy": proxy}); err != nil {
				mainLogger.WithError(err).Warn("Failed to write /mining/stats")
			}
		})(w, r)
	})
}
