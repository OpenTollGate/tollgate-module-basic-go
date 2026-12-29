package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/radiusserver"
)

// fakeRadiusMerchant is a full-merchant stand-in: it satisfies
// merchant.MerchantInterface through the embedded interface and the RADIUS
// seam through its own two methods.
type fakeRadiusMerchant struct {
	merchant.MerchantInterface
	amount      uint64
	redeemErr   error
	redeemed    string
	grantResult *merchant.RadiusGrantResult
	grantErr    error
	grantMAC    string
	grantRef    string
	grantAmount uint64
}

func (f *fakeRadiusMerchant) RedeemRadiusToken(token string) (uint64, error) {
	f.redeemed = token
	if f.redeemErr != nil {
		return 0, f.redeemErr
	}
	return f.amount, nil
}

func (f *fakeRadiusMerchant) GrantRadiusCredit(macAddress, mintURL, tokenUnit, reference string, tokenAmount uint64) (*merchant.RadiusGrantResult, error) {
	f.grantMAC, f.grantRef, f.grantAmount = macAddress, reference, tokenAmount
	if f.grantErr != nil {
		return nil, f.grantErr
	}
	return f.grantResult, nil
}

func providerFor(m merchant.MerchantInterface) merchant.MerchantProvider {
	return merchant.NewMutexMerchantProvider(m)
}

func TestRadiusAuthSeamReceive(t *testing.T) {
	if _, err := (radiusAuthSeam{}).Receive("token"); err == nil {
		t.Fatal("a nil provider redeemed a token")
	}
	// The starting placeholder is a MerchantInterface but not a radiusMerchant:
	// it must not be able to settle a RADIUS session.
	if _, err := (radiusAuthSeam{provider: providerFor(startingMerchant{})}).Receive("token"); err == nil {
		t.Fatal("the starting merchant redeemed a RADIUS token")
	}

	fake := &fakeRadiusMerchant{amount: 21}
	amount, err := (radiusAuthSeam{provider: providerFor(fake)}).Receive("cashuBnote")
	if err != nil || amount != 21 {
		t.Fatalf("Receive = %d, %v; want 21, nil", amount, err)
	}
	if fake.redeemed != "cashuBnote" {
		t.Fatalf("the merchant received %q, want the presented token", fake.redeemed)
	}
}

func TestRadiusAuthSeamGrant(t *testing.T) {
	req := radiusGrantRequest()
	if _, err := (radiusAuthSeam{}).GrantRadiusCredit(req); err == nil {
		t.Fatal("a nil provider granted a session")
	}
	if _, err := (radiusAuthSeam{provider: providerFor(startingMerchant{})}).GrantRadiusCredit(req); err == nil {
		t.Fatal("the starting merchant granted a session")
	}
	if _, err := (radiusAuthSeam{provider: providerFor(&fakeRadiusMerchant{grantErr: errors.New("gate refused")})}).GrantRadiusCredit(req); err == nil {
		t.Fatal("a failed grant was reported as a success")
	}

	fake := &fakeRadiusMerchant{grantResult: &merchant.RadiusGrantResult{
		Session:         &merchant.CustomerSession{Metric: "milliseconds"},
		PaidThroughUnix: 1_700_000_600,
	}}
	got, err := (radiusAuthSeam{provider: providerFor(fake)}).GrantRadiusCredit(req)
	if err != nil {
		t.Fatalf("GrantRadiusCredit: %v", err)
	}
	if got.Metric != "milliseconds" || got.PaidThroughUnix != 1_700_000_600 {
		t.Fatalf("grant result = %+v, want the session metric and the watermark", got)
	}
	if fake.grantMAC != "aa:bb:cc:dd:ee:ff" || fake.grantAmount != 8 || fake.grantRef != "fingerprint" {
		t.Fatalf("the merchant saw MAC=%q amount=%d ref=%q, want the request's values", fake.grantMAC, fake.grantAmount, fake.grantRef)
	}

	// A grant with no session still carries the watermark, with no metric.
	noSession := &fakeRadiusMerchant{grantResult: &merchant.RadiusGrantResult{PaidThroughUnix: 42}}
	got, err = (radiusAuthSeam{provider: providerFor(noSession)}).GrantRadiusCredit(req)
	if err != nil || got.Metric != "" || got.PaidThroughUnix != 42 {
		t.Fatalf("sessionless grant = %+v, %v; want an empty metric and watermark 42", got, err)
	}
}

func radiusGrantRequest() radiusserver.GrantRequest {
	return radiusserver.GrantRequest{
		MAC:       "aa:bb:cc:dd:ee:ff",
		MintURL:   "https://testnut.cashu.space",
		Unit:      "sat",
		Amount:    8,
		Reference: "fingerprint",
	}
}

// writeRadiusSecrets writes a 0600 per-NAS secrets file for loopback.
func writeRadiusSecrets(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "radius.secrets")
	if err := os.WriteFile(path, []byte("127.0.0.1/32 nas-secret\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func TestStartRadiusServerDisabledOpensNothing(t *testing.T) {
	srv, err := startRadiusServer(config_manager.DefaultRadiusConfig(), nil, "", "")
	if err != nil || srv != nil {
		t.Fatalf("disabled start = (%v, %v), want (nil, nil)", srv, err)
	}
}

func TestStartRadiusServerRefusals(t *testing.T) {
	enabled := config_manager.DefaultRadiusConfig()
	enabled.Enabled = true
	enabled.Listen = "127.0.0.1:0"

	withSecrets := enabled
	withSecrets.SecretsFile = writeRadiusSecrets(t)

	for _, tt := range []struct {
		name        string
		cfg         config_manager.RadiusConfig
		ledgerPath  string
		mintPattern string
	}{
		{"missing secrets file", enabled, filepath.Join(t.TempDir(), "ledger.jsonl"), ""},
		{"invalid mint pattern", withSecrets, filepath.Join(t.TempDir(), "ledger.jsonl"), "["},
		{"unwritable ledger path", withSecrets, t.TempDir(), ""},
		{"unsupported mode", func() config_manager.RadiusConfig {
			c := withSecrets
			c.Mode = "radsec"
			return c
		}(), filepath.Join(t.TempDir(), "ledger.jsonl"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, err := startRadiusServer(tt.cfg, providerFor(&fakeRadiusMerchant{}), tt.ledgerPath, tt.mintPattern)
			if err == nil {
				if srv != nil {
					srv.Close()
				}
				t.Fatal("expected the responder to refuse to start")
			}
			if srv != nil {
				t.Fatal("a refused start still returned a server")
			}
		})
	}
}

func TestStartRadiusServerBindsLoopback(t *testing.T) {
	cfg := config_manager.DefaultRadiusConfig()
	cfg.Enabled = true
	cfg.Listen = "127.0.0.1:0"
	cfg.SecretsFile = writeRadiusSecrets(t)
	srv, err := startRadiusServer(cfg, providerFor(&fakeRadiusMerchant{}), filepath.Join(t.TempDir(), "ledger.jsonl"), "")
	if err != nil {
		t.Fatalf("startRadiusServer: %v", err)
	}
	defer srv.Close()
	if srv.Addr() == nil {
		t.Fatal("no bound address")
	}
}

func TestMaybeStartRadiusServerGating(t *testing.T) {
	// Default (disabled): no listener, and the global stays nil.
	radiusServer = nil
	maybeStartRadiusServer(config_manager.DefaultRadiusConfig())
	if radiusServer != nil {
		t.Fatal("a disabled config started a listener")
	}

	// Enabled but misconfigured: logged, not fatal, and still no listener.
	bad := config_manager.DefaultRadiusConfig()
	bad.Enabled = true
	bad.SecretsFile = filepath.Join(t.TempDir(), "does-not-exist")
	maybeStartRadiusServer(bad)
	if radiusServer != nil {
		t.Fatal("a failed start left a listener installed")
	}

	// Enabled and configured: the listener binds and is shut down cleanly.
	good := config_manager.DefaultRadiusConfig()
	good.Enabled = true
	good.Listen = "127.0.0.1:0"
	good.SecretsFile = writeRadiusSecrets(t)
	previousLedger := radiusLedgerPath
	radiusLedgerPath = filepath.Join(t.TempDir(), "ledger.jsonl")
	t.Cleanup(func() { radiusLedgerPath = previousLedger })

	maybeStartRadiusServer(good)
	if radiusServer == nil {
		t.Fatal("an enabled, configured RADIUS section did not start a listener")
	}
	if err := radiusServer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	radiusServer = nil
}
