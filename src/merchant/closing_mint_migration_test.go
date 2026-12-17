package merchant

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollwallet"
)

type fakeClosingToken struct {
	mint   string
	amount uint64
	serial string
}

func (t *fakeClosingToken) Mint() string               { return t.mint }
func (t *fakeClosingToken) Amount() uint64             { return t.amount }
func (t *fakeClosingToken) Unit() string               { return "sat" }
func (t *fakeClosingToken) Serialize() (string, error) { return t.serial, nil }
func (t *fakeClosingToken) Secrets() []string          { return nil }
func (t *fakeClosingToken) Close()                     {}

type fakeMeltWallet struct {
	tollwallet.WalletPort
	balances map[string]uint64
	token    string

	meltQuoteFn func(invoice, mint string) (*tollwallet.MeltQuote, error)
	meltFn      func(quoteID string) (*tollwallet.MeltResult, error)
	stateFn     func(quoteID string) (*tollwallet.MeltQuote, error)

	meltCalls      int
	meltQuoteCalls int
}

func (w *fakeMeltWallet) GetBalanceByMint(mintURL string) uint64 {
	return w.balances[tollwallet.NormalizeMintURL(mintURL)]
}

func (w *fakeMeltWallet) Drain(mintURL string) (tollwallet.Token, uint64, error) {
	key := tollwallet.NormalizeMintURL(mintURL)
	bal := w.balances[key]
	if bal == 0 {
		return nil, 0, errors.New("no balance")
	}
	w.balances[key] = 0
	tok := w.token
	if tok == "" {
		tok = "cashuAexported"
	}
	return &fakeClosingToken{mint: key, amount: bal, serial: tok}, bal, nil
}

func (w *fakeMeltWallet) RequestMeltQuote(invoice, mintURL string) (*tollwallet.MeltQuote, error) {
	w.meltQuoteCalls++
	if w.meltQuoteFn != nil {
		return w.meltQuoteFn(invoice, mintURL)
	}
	return &tollwallet.MeltQuote{QuoteID: "mq-1", Amount: 440, FeeReserve: 1, State: tollwallet.StateUnpaid}, nil
}

func (w *fakeMeltWallet) Melt(quoteID string) (*tollwallet.MeltResult, error) {
	w.meltCalls++
	if w.meltFn != nil {
		return w.meltFn(quoteID)
	}
	for k := range w.balances {
		w.balances[k] = 0
	}
	return &tollwallet.MeltResult{QuoteID: quoteID, Paid: true}, nil
}

func (w *fakeMeltWallet) CheckMeltQuoteState(quoteID string) (*tollwallet.MeltQuote, error) {
	if w.stateFn != nil {
		return w.stateFn(quoteID)
	}
	return &tollwallet.MeltQuote{QuoteID: quoteID, State: tollwallet.StatePaid}, nil
}

func newClosingMigrationTestMerchant(t *testing.T, mintURL, reason string, balance uint64, cfg *config_manager.Config) (*Merchant, *fakeMeltWallet, *MintHealthTracker) {
	t.Helper()
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", t.TempDir())
	if cfg == nil {
		cfg = &config_manager.Config{Metric: "milliseconds", StepSize: 60000}
	}
	cfg.AcceptedMints = []config_manager.MintConfig{{URL: mintURL, PricePerStep: 1, PriceUnit: "sat", MinPurchaseSteps: 1}}
	tracker := NewMintHealthTracker(&quoteFailureConfigProvider{cfg: cfg})
	tracker.RecordQuoteClosing(mintURL, reason)
	wallet := &fakeMeltWallet{balances: map[string]uint64{tollwallet.NormalizeMintURL(mintURL): balance}}
	m := &Merchant{
		config:            cfg,
		tollwallet:        wallet,
		mintHealthTracker: tracker,
		lightningQuotes:   map[string]*lightningQuoteRecord{},
	}
	return m, wallet, tracker
}

func TestClosingMigrationDryRunMovesNoFunds(t *testing.T) {
	const mint = "http://mint.test/closing"
	m, wallet, tracker := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{DryRun: true})
	if !report.Success {
		t.Fatalf("dry-run report success=false: %+v", report)
	}
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationDryRun {
		t.Fatalf("status=%q want dry_run", rec.Status)
	}
	if rec.Balance != 500 || rec.Destination != "owner@example.com" {
		t.Fatalf("record=%+v", rec)
	}
	if wallet.meltCalls != 0 || wallet.meltQuoteCalls != 0 {
		t.Fatalf("dry-run must not call melt (quote=%d melt=%d)", wallet.meltQuoteCalls, wallet.meltCalls)
	}
	if got := tracker.GetClosingMints()[mint]; got == "" {
		t.Fatal("dry-run must not clear closing state")
	}
	if wallet.balances[tollwallet.NormalizeMintURL(mint)] != 500 {
		t.Fatal("dry-run changed wallet balance")
	}
}

func TestClosingMigrationWithdrawalsDisabledBlocksWithExportGuidance(t *testing.T) {
	const mint = "http://mint.test/closing"
	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing: Lightning withdrawals disabled (NUT-05)", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	if report.Success {
		t.Fatalf("blocked migration must report success=false: %+v", report)
	}
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationBlocked {
		t.Fatalf("status=%q want blocked", rec.Status)
	}
	if !strings.Contains(rec.Remediation, "--export") || !strings.Contains(rec.Remediation, "NOT completed") {
		t.Fatalf("remediation missing export/not-migrated guidance: %q", rec.Remediation)
	}
	if wallet.meltCalls != 0 || wallet.meltQuoteCalls != 0 {
		t.Fatalf("withdrawals-disabled preflight must not hit melt endpoints: quote=%d melt=%d", wallet.meltQuoteCalls, wallet.meltCalls)
	}
	if wallet.balances[tollwallet.NormalizeMintURL(mint)] != 500 {
		t.Fatal("balance must be untouched")
	}
	if mg := m.GetClosingMintMigrations(); mg[mint].Status != ClosingMigrationBlocked {
		t.Fatalf("persisted record missing/wrong: %+v", mg)
	}
}

func TestClosingMigrationMissingDestinationBlocks(t *testing.T) {
	const mint = "http://mint.test/closing"
	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, nil)
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	if report.Success {
		t.Fatalf("expected failure without destination: %+v", report)
	}
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationBlocked || !strings.Contains(rec.Error, "destination") {
		t.Fatalf("record=%+v", rec)
	}
	if wallet.meltCalls != 0 {
		t.Fatal("no melt allowed without destination")
	}
}

func TestClosingMigrationFeeGuardAbortsBeforeMelt(t *testing.T) {
	const mint = "http://mint.test/closing"
	origFetch := closingMintInvoiceFetcher
	defer func() { closingMintInvoiceFetcher = origFetch }()
	closingMintInvoiceFetcher = func(addr string, amount uint64) (string, error) { return "lnbcstubinvoice", nil }

	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com", MaxFeeSats: 5},
	})
	wallet.meltQuoteFn = func(invoice, mintURL string) (*tollwallet.MeltQuote, error) {
		return &tollwallet.MeltQuote{QuoteID: "mq-fee", Amount: 440, FeeReserve: 50, State: tollwallet.StateUnpaid}, nil
	}
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationBlocked || !strings.Contains(rec.Error, "fee reserve") {
		t.Fatalf("fee guard not applied: %+v", rec)
	}
	if wallet.meltCalls != 0 {
		t.Fatalf("melt called despite fee guard: %d", wallet.meltCalls)
	}
}

func TestClosingMigrationQuoteRefusalBlocksAndClassifiesClosing(t *testing.T) {
	const mint = "http://mint.test/closingquote"
	origFetch := closingMintInvoiceFetcher
	defer func() { closingMintInvoiceFetcher = origFetch }()
	closingMintInvoiceFetcher = func(addr string, amount uint64) (string, error) { return "lnbcstubinvoice", nil }

	m, wallet, tracker := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	wallet.meltQuoteFn = func(invoice, mintURL string) (*tollwallet.MeltQuote, error) {
		return nil, errors.New("400: This mint is closing. Deposits and Lightning withdrawals are off.")
	}
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationBlocked {
		t.Fatalf("status=%q want blocked: %+v", rec.Status, rec)
	}
	if !strings.Contains(rec.Remediation, "--export") {
		t.Fatalf("missing export remediation: %q", rec.Remediation)
	}
	if wallet.meltCalls != 0 {
		t.Fatal("melt must not be called after quote refusal")
	}
	if ok, reason := tracker.IsClosing(mint); !ok || !strings.Contains(strings.ToLower(reason), "closing") {
		t.Fatalf("tracker closing state: ok=%v reason=%q", ok, reason)
	}
	if wallet.balances[tollwallet.NormalizeMintURL(mint)] != 500 {
		t.Fatal("balance must remain")
	}
}

func TestClosingMigrationMeltSuccessIsPersistedAndIdempotent(t *testing.T) {
	const mint = "http://mint.test/closing"
	origFetch := closingMintInvoiceFetcher
	defer func() { closingMintInvoiceFetcher = origFetch }()
	closingMintInvoiceFetcher = func(addr string, amount uint64) (string, error) {
		if addr != "owner@example.com" || amount != 440 {
			t.Fatalf("unexpected invoice fetch addr=%s amount=%d", addr, amount)
		}
		return "lnbcstubinvoice", nil
	}

	cfg := &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com", AutoMigrate: true},
	}
	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, cfg)
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	if !report.Success {
		t.Fatalf("melt report failed: %+v", report)
	}
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationPaid || !rec.Migrated || rec.QuoteID != "mq-1" {
		t.Fatalf("record=%+v", rec)
	}
	if wallet.meltCalls != 1 || wallet.meltQuoteCalls != 1 {
		t.Fatalf("calls quote=%d melt=%d", wallet.meltQuoteCalls, wallet.meltCalls)
	}
	// Persisted across restart: a fresh merchant reading same state dir must
	// not melt again.
	m2 := &Merchant{config: cfg, tollwallet: wallet, mintHealthTracker: m.mintHealthTracker, lightningQuotes: map[string]*lightningQuoteRecord{}}
	report2 := m2.MigrateClosingMints(ClosingMintMigrationOptions{})
	if wallet.meltCalls != 1 {
		t.Fatalf("second pass double-melted: %d", wallet.meltCalls)
	}
	rec2 := report2.Records[mint]
	if rec2.Status != ClosingMigrationPaid || !rec2.Migrated {
		t.Fatalf("second pass record=%+v", rec2)
	}
}

func TestClosingMigrationAmbiguousMeltReconcilesWithoutDoubleMelt(t *testing.T) {
	const mint = "http://mint.test/closing"
	origFetch := closingMintInvoiceFetcher
	defer func() { closingMintInvoiceFetcher = origFetch }()
	closingMintInvoiceFetcher = func(addr string, amount uint64) (string, error) { return "lnbcstubinvoice", nil }

	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	quoteState := tollwallet.StatePending
	wallet.meltFn = func(quoteID string) (*tollwallet.MeltResult, error) {
		return nil, errors.New("connection cut mid-response")
	}
	wallet.stateFn = func(quoteID string) (*tollwallet.MeltQuote, error) {
		return &tollwallet.MeltQuote{QuoteID: quoteID, State: quoteState}, nil
	}
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationMeltSubmitted || rec.QuoteID != "mq-1" {
		t.Fatalf("ambiguous outcome should persist melt_submitted, got %+v", rec)
	}
	if wallet.meltCalls != 1 {
		t.Fatalf("melt calls=%d want 1", wallet.meltCalls)
	}
	if rec.Migrated {
		t.Fatal("ambiguous outcome must not be marked migrated")
	}

	// Simulate restart + quote now PAID at mint. Next pass reconciles and marks
	// paid without issuing another Melt.
	quoteState = tollwallet.StatePaid
	wallet.balances[tollwallet.NormalizeMintURL(mint)] = 0
	cfg := &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	}
	m2 := &Merchant{config: cfg, tollwallet: wallet, mintHealthTracker: m.mintHealthTracker, lightningQuotes: map[string]*lightningQuoteRecord{}}
	report2 := m2.MigrateClosingMints(ClosingMintMigrationOptions{})
	rec2 := report2.Records[mint]
	if rec2.Status != ClosingMigrationPaid || !rec2.Migrated {
		t.Fatalf("reconciled record=%+v", rec2)
	}
	if wallet.meltCalls != 1 {
		t.Fatalf("reconcile attempted second melt: %d", wallet.meltCalls)
	}
}

func TestClosingMigrationExportWrites0600TokenNotMigrated(t *testing.T) {
	const mint = "http://mint.test/closing"
	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing: Lightning withdrawals disabled (NUT-05)", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	wallet.token = "cashuBsecret-export-token"
	out := filepath.Join(t.TempDir(), "out", "closing-token.txt")
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{MintURL: mint, Export: true, ExportPath: out})
	if !report.Success {
		t.Fatalf("export failed: %+v", report)
	}
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationExported || !rec.Exported || rec.Migrated {
		t.Fatalf("record=%+v", rec)
	}
	if rec.ExportPath != out {
		t.Fatalf("export path=%q want %q", rec.ExportPath, out)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatalf("export file missing: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("export file mode=%o want 600", perm)
	}
	data, _ := os.ReadFile(out)
	if strings.TrimSpace(string(data)) != "cashuBsecret-export-token" {
		t.Fatalf("export file content=%q", string(data))
	}
	if strings.Contains(string(mustJSON(t, m.GetClosingMintMigrations())), "cashuBsecret-export-token") {
		t.Fatal("migration state must never contain the raw token")
	}
	if wallet.meltCalls != 0 {
		t.Fatal("export must not call melt")
	}
}

func TestAutoHandleClosingMintWarnOnlyUnlessOptIn(t *testing.T) {
	const mint = "http://mint.test/closing"
	origFetch := closingMintInvoiceFetcher
	defer func() { closingMintInvoiceFetcher = origFetch }()
	closingMintInvoiceFetcher = func(addr string, amount uint64) (string, error) { return "lnbcstubinvoice", nil }

	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	m.autoHandleClosingMint(mint)
	if wallet.meltCalls != 0 {
		t.Fatal("auto-migrate disabled must not melt")
	}
	rec := m.GetClosingMintMigrations()[mint]
	if rec.Status != ClosingMigrationAwaitingOperator {
		t.Fatalf("auto warn-only status=%q want awaiting_operator", rec.Status)
	}
	if rec.Balance != 500 {
		t.Fatalf("balance=%d want 500", rec.Balance)
	}
}

func mustJSON(t *testing.T, v interface{}) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestClosingMigrationExportPreflightsPathBeforeDrain(t *testing.T) {
	const mint = "http://mint.test/closing"
	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing: withdrawals off", 500, nil)
	existing := filepath.Join(t.TempDir(), "already-there.txt")
	if err := os.WriteFile(existing, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{MintURL: mint, Export: true, ExportPath: existing})
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationFailed || !strings.Contains(rec.Error, "before drain") {
		t.Fatalf("expected pre-drain failure, got %+v", rec)
	}
	if wallet.balances[tollwallet.NormalizeMintURL(mint)] != 500 {
		t.Fatal("balance must be untouched when export path is unusable")
	}
	data, _ := os.ReadFile(existing)
	if string(data) != "keep" {
		t.Fatal("existing file must not be overwritten")
	}
}

func TestClosingMigrationPaidResidualNotMarkedMigrated(t *testing.T) {
	const mint = "http://mint.test/closing"
	origFetch := closingMintInvoiceFetcher
	defer func() { closingMintInvoiceFetcher = origFetch }()
	closingMintInvoiceFetcher = func(addr string, amount uint64) (string, error) { return "lnbcstubinvoice", nil }

	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	wallet.meltFn = func(quoteID string) (*tollwallet.MeltResult, error) {
		// Simulate fee headroom retained as residual at the mint.
		wallet.balances[tollwallet.NormalizeMintURL(mint)] = 10
		return &tollwallet.MeltResult{QuoteID: quoteID, Paid: true}, nil
	}
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationPaidResidual || rec.Migrated {
		t.Fatalf("residual balance must not be marked migrated: %+v", rec)
	}
	if rec.Balance != 10 || !strings.Contains(rec.Remediation, "remaining 10 sats") {
		t.Fatalf("record should report exact residual: %+v", rec)
	}
}

func TestClosingMigrationQuoteAmountExceedsBalanceBlocksBeforeMelt(t *testing.T) {
	const mint = "http://mint.test/closing"
	origFetch := closingMintInvoiceFetcher
	defer func() { closingMintInvoiceFetcher = origFetch }()
	closingMintInvoiceFetcher = func(addr string, amount uint64) (string, error) { return "lnbcstubinvoice", nil }

	m, wallet, _ := newClosingMigrationTestMerchant(t, mint, "mint is closing", 500, &config_manager.Config{
		Metric: "milliseconds", StepSize: 60000,
		ClosingMintMigration: config_manager.ClosingMintMigrationConfig{PayoutLightningAddress: "owner@example.com"},
	})
	wallet.meltQuoteFn = func(invoice, mintURL string) (*tollwallet.MeltQuote, error) {
		return &tollwallet.MeltQuote{QuoteID: "mq-big", Amount: 600, FeeReserve: 1, State: tollwallet.StateUnpaid}, nil
	}
	report := m.MigrateClosingMints(ClosingMintMigrationOptions{})
	rec := report.Records[mint]
	if rec.Status != ClosingMigrationBlocked || !strings.Contains(rec.Error, "amount") {
		t.Fatalf("amount guard not applied: %+v", rec)
	}
	if wallet.meltCalls != 0 {
		t.Fatalf("melt called despite amount guard: %d", wallet.meltCalls)
	}
}
