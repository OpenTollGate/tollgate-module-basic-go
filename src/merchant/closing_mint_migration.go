package merchant

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/lightning"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollwallet"
)

// Closing-mint migration statuses persisted in closing-mint-migrations.json.
const (
	ClosingMigrationAwaitingOperator = "awaiting_operator"
	ClosingMigrationDryRun           = "dry_run"
	ClosingMigrationMeltSubmitted    = "melt_submitted"
	ClosingMigrationPaid             = "paid"
	ClosingMigrationPaidResidual     = "paid_residual"
	ClosingMigrationBlocked          = "blocked"
	ClosingMigrationFailed           = "failed"
	ClosingMigrationExported         = "exported"
	ClosingMigrationRetired          = "retired"
)

// closingMintInvoiceFetcher is a seam for unit tests; production resolves the
// operator's Lightning address through the existing SSRF-guarded helper.
var closingMintInvoiceFetcher = lightning.GetInvoiceFromLightningAddress

// meltWallet is the optional wallet capability needed for guarded migration.
// Not every WalletPort backend supports low-level NUT-05 melt yet; callers
// degrade to a clear blocked warning instead of moving funds blindly.
type meltWallet interface {
	RequestMeltQuote(invoice string, mintURL string) (*tollwallet.MeltQuote, error)
	CheckMeltQuoteState(quoteID string) (*tollwallet.MeltQuote, error)
	Melt(quoteID string) (*tollwallet.MeltResult, error)
}

// ClosingMintMigrationOptions controls a migration/export pass.
type ClosingMintMigrationOptions struct {
	MintURL       string // empty = all closing mints
	DryRun        bool
	Export        bool
	ExportPath    string
	PayoutAddress string
	MaxFeeSats    uint64
	Auto          bool // called from the background payout routine
}

// ClosingMintMigrationRecord is one durable per-mint migration record. It
// never contains Cashu tokens, secrets, or preimages.
type ClosingMintMigrationRecord struct {
	MintURL     string    `json:"mint_url"`
	Status      string    `json:"status"`
	Balance     uint64    `json:"balance_sats"`
	Destination string    `json:"destination,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	QuoteID     string    `json:"quote_id,omitempty"`
	QuoteState  string    `json:"quote_state,omitempty"`
	Amount      uint64    `json:"amount_sats,omitempty"`
	FeeReserve  uint64    `json:"fee_reserve_sats,omitempty"`
	MaxFeeSats  uint64    `json:"max_fee_sats,omitempty"`
	Migrated    bool      `json:"migrated,omitempty"`
	Exported    bool      `json:"exported,omitempty"`
	ExportPath  string    `json:"export_path,omitempty"`
	Remediation string    `json:"remediation,omitempty"`
	Error       string    `json:"error,omitempty"`
	AttemptedAt time.Time `json:"attempted_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
	CompletedAt time.Time `json:"completed_at,omitempty"`
}

// ClosingMintMigrationReport is returned to CLI/health callers.
type ClosingMintMigrationReport struct {
	Success   bool                                  `json:"success"`
	Message   string                                `json:"message"`
	DryRun    bool                                  `json:"dry_run"`
	Records   map[string]ClosingMintMigrationRecord `json:"records"`
	Errors    []string                              `json:"errors,omitempty"`
	Timestamp time.Time                             `json:"timestamp"`
}

type closingMintMigrationStore struct {
	Version int                                    `json:"version"`
	Mints   map[string]*ClosingMintMigrationRecord `json:"mints"`
}

// closingMintMigrationPath keeps state next to config/wallet state. Tests use
// TOLLGATE_TEST_CONFIG_DIR, matching the rest of the module's durable files.
func closingMintMigrationPath() string {
	if dir := os.Getenv("TOLLGATE_TEST_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "closing-mint-migrations.json")
	}
	return "/etc/tollgate/closing-mint-migrations.json"
}

func (m *Merchant) migrationStorePath() string {
	if m != nil && m.closingMigrationPathOverride != "" {
		return m.closingMigrationPathOverride
	}
	return closingMintMigrationPath()
}

func loadClosingMintMigrationStore(path string) (*closingMintMigrationStore, error) {
	store := &closingMintMigrationStore{Version: 1, Mints: map[string]*ClosingMintMigrationRecord{}}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return store, nil
	}
	if err := json.Unmarshal(data, store); err != nil {
		return nil, fmt.Errorf("parse closing-mint migration state: %w", err)
	}
	if store.Mints == nil {
		store.Mints = map[string]*ClosingMintMigrationRecord{}
	}
	return store, nil
}

func saveClosingMintMigrationStore(path string, store *closingMintMigrationStore) error {
	store.Version = 1
	if store.Mints == nil {
		store.Mints = map[string]*ClosingMintMigrationRecord{}
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".closing-mint-migrations-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// lockedMigrationStore is a small helper that serializes load/mutate/save via
// the merchant's closingMigrationMu. Callers hold no lock across network calls
// except the per-pass mutex in MigrateClosingMints.
func (m *Merchant) loadMigrationStore() (*closingMintMigrationStore, error) {
	return loadClosingMintMigrationStore(m.migrationStorePath())
}

func (m *Merchant) saveMigrationStore(store *closingMintMigrationStore) error {
	return saveClosingMintMigrationStore(m.migrationStorePath(), store)
}

func (m *Merchant) closingMigrationDestination(opts ClosingMintMigrationOptions) string {
	if d := strings.TrimSpace(opts.PayoutAddress); d != "" {
		return d
	}
	if m.config != nil {
		if d := strings.TrimSpace(m.config.ClosingMintMigration.PayoutLightningAddress); d != "" {
			return d
		}
	}
	if m.configManager != nil {
		if ids := m.configManager.GetIdentities(); ids != nil {
			if owner, err := ids.GetPublicIdentity("owner"); err == nil && owner != nil {
				return strings.TrimSpace(owner.LightningAddress)
			}
		}
	}
	return ""
}

func (m *Merchant) closingMigrationMaxFee(opts ClosingMintMigrationOptions, amount uint64) uint64 {
	if opts.MaxFeeSats > 0 {
		return opts.MaxFeeSats
	}
	if m.config != nil && m.config.ClosingMintMigration.MaxFeeSats > 0 {
		return m.config.ClosingMintMigration.MaxFeeSats
	}
	// Default guard: 10% of the amount plus a small fixed margin, capped at
	// the amount itself so a fee can never exceed the migrated value.
	guard := amount/10 + 10
	if guard > amount && amount > 0 {
		guard = amount
	}
	return guard
}

func closingRemediation(mintURL string) string {
	return fmt.Sprintf("Withdrawals are unavailable or blocked. Do NOT delete the mint or wallet record. Export the ecash token manually with `tollgate wallet migrate-closing --export --mint %s` (writes a 0600 file; keep it private), or contact the mint's support team and send the ecash token plus your Lightning address before the shutdown deadline. Wallet balance is unchanged; migration was NOT completed.", mintURL)
}

func recordClosingWarn(rec *ClosingMintMigrationRecord) {
	if rec == nil {
		return
	}
	switch rec.Status {
	case ClosingMigrationBlocked, ClosingMigrationFailed:
		log.Printf("CLOSING MINT FUNDS AT RISK: mint=%s balance=%d sats could not be migrated (status=%s reason=%q error=%q). %s",
			rec.MintURL, rec.Balance, rec.Status, rec.Reason, rec.Error, rec.Remediation)
	case ClosingMigrationDryRun:
		log.Printf("CLOSING MINT DRY-RUN: mint=%s balance=%d sats would be migrated to %s (reason=%q, quote_id=%q, amount=%d fee_reserve=%d). No funds moved.",
			rec.MintURL, rec.Balance, rec.Destination, rec.Reason, rec.QuoteID, rec.Amount, rec.FeeReserve)
	case ClosingMigrationAwaitingOperator:
		log.Printf("CLOSING MINT OPERATOR ACTION NEEDED: mint=%s holds %d sats (reason=%q). Automatic migration is disabled. %s",
			rec.MintURL, rec.Balance, rec.Reason, rec.Remediation)
	case ClosingMigrationPaidResidual:
		log.Printf("CLOSING MINT PARTIALLY MIGRATED: mint=%s melt paid but wallet still reports %d sats remaining (amount=%d fee_reserve=%d quote=%s). Not marked migrated; retry manually or export remaining balance. %s",
			rec.MintURL, rec.Balance, rec.Amount, rec.FeeReserve, rec.QuoteID, rec.Remediation)
	case ClosingMigrationPaid:
		log.Printf("CLOSING MINT MIGRATED: mint=%s moved %d sats to %s (fee_reserve=%d, quote=%s); wallet balance for this mint is now %d sats.",
			rec.MintURL, rec.Amount, rec.Destination, rec.FeeReserve, rec.QuoteID, rec.Balance)
	case ClosingMigrationExported:
		log.Printf("CLOSING MINT EXPORTED: mint=%s balance=%d sats exported to %s (file mode 0600). Migration to Lightning did NOT occur; store the token securely.",
			rec.MintURL, rec.Balance, rec.ExportPath)
	case ClosingMigrationRetired:
		log.Printf("CLOSING MINT RETIRED: mint=%s has zero wallet balance; mint record preserved, no funds to migrate.", rec.MintURL)
	}
}

// MigrateClosingMints runs one guarded migration/export pass for closing
// mints. Export is an explicit operator action; DryRun never moves funds.
func (m *Merchant) MigrateClosingMints(opts ClosingMintMigrationOptions) ClosingMintMigrationReport {
	report := ClosingMintMigrationReport{
		Success: true, DryRun: opts.DryRun, Records: map[string]ClosingMintMigrationRecord{}, Timestamp: time.Now(),
	}
	if m == nil || m.tollwallet == nil {
		report.Success = false
		report.Message = "merchant or wallet not available"
		report.Errors = append(report.Errors, report.Message)
		return report
	}

	m.closingMigrationMu.Lock()
	defer m.closingMigrationMu.Unlock()

	store, err := m.loadMigrationStore()
	if err != nil {
		report.Success = false
		report.Message = err.Error()
		report.Errors = append(report.Errors, err.Error())
		return report
	}

	if opts.Export {
		if strings.TrimSpace(opts.MintURL) == "" {
			report.Success = false
			report.Message = "export requires --mint <url>"
			report.Errors = append(report.Errors, report.Message)
			return report
		}
		rec := m.migrateOneClosingMint(opts.MintURL, store, opts, false)
		store.Mints[rec.MintURL] = &rec
		report.Records[rec.MintURL] = rec
		if rec.Status != ClosingMigrationExported {
			report.Success = false
			if rec.Error != "" {
				report.Errors = append(report.Errors, rec.Error)
			} else if rec.Remediation != "" {
				report.Errors = append(report.Errors, rec.Remediation)
			}
		}
		if err := m.saveMigrationStore(store); err != nil {
			report.Success = false
			report.Errors = append(report.Errors, "persist migration state: "+err.Error())
		}
		report.Message = fmt.Sprintf("export finished for %s (status=%s)", rec.MintURL, rec.Status)
		return report
	}

	var targets []string
	if strings.TrimSpace(opts.MintURL) != "" {
		targets = []string{opts.MintURL}
	} else {
		closing := map[string]string{}
		if m.mintHealthTracker != nil {
			closing = m.mintHealthTracker.GetClosingMints()
		}
		for url := range closing {
			targets = append(targets, url)
		}
		// Also include persisted closing records that still hold a balance
		// (e.g. after restart or if the tracker currently has another set).
		for url, rec := range store.Mints {
			if rec == nil || rec.Migrated || rec.Exported {
				continue
			}
			if m.tollwallet.GetBalanceByMint(url) > 0 {
				found := false
				for _, t := range targets {
					if t == url {
						found = true
						break
					}
				}
				if !found {
					targets = append(targets, url)
				}
			}
		}
		sort.Strings(targets)
	}

	if len(targets) == 0 {
		report.Message = "no closing mints with balance to migrate"
		return report
	}

	for _, mintURL := range targets {
		rec := m.migrateOneClosingMint(mintURL, store, opts, opts.Auto)
		store.Mints[rec.MintURL] = &rec
		report.Records[rec.MintURL] = rec
		if rec.Status == ClosingMigrationBlocked || rec.Status == ClosingMigrationFailed || (rec.Status == ClosingMigrationDryRun && rec.Error != "") {
			if rec.Error != "" {
				report.Errors = append(report.Errors, fmt.Sprintf("%s: %s", rec.MintURL, rec.Error))
			}
		}
	}
	if err := m.saveMigrationStore(store); err != nil {
		report.Success = false
		report.Errors = append(report.Errors, "persist migration state: "+err.Error())
	}
	report.Message = fmt.Sprintf("processed %d closing mint(s)", len(targets))
	if len(report.Errors) > 0 {
		report.Success = false
	}
	return report
}

// migrateOneClosingMint performs the guarded state machine for one mint.
// Caller holds closingMigrationMu.
func (m *Merchant) migrateOneClosingMint(mintURL string, store *closingMintMigrationStore, opts ClosingMintMigrationOptions, auto bool) ClosingMintMigrationRecord {
	now := time.Now().UTC()
	existing := store.Mints[mintURL]
	rec := ClosingMintMigrationRecord{MintURL: mintURL}
	if existing != nil {
		rec = *existing
	}
	rec.MintURL = mintURL
	rec.UpdatedAt = now
	balance := m.tollwallet.GetBalanceByMint(mintURL)
	rec.Balance = balance
	if m.mintHealthTracker != nil {
		if _, reason := m.mintHealthTracker.IsClosing(mintURL); reason != "" {
			rec.Reason = reason
		}
	}

	if opts.Export {
		if balance == 0 {
			rec.Status = ClosingMigrationFailed
			rec.Error = "no balance available to export"
			rec.Remediation = "nothing to export for this mint"
			recordClosingWarn(&rec)
			return rec
		}
		return m.exportClosingMint(rec, opts)
	}

	// Already finished successfully; keep the record and re-verify balance.
	if rec.Status == ClosingMigrationPaid && rec.Migrated && balance == 0 {
		return rec
	}
	if rec.Status == ClosingMigrationExported && rec.Exported && balance == 0 {
		return rec
	}

	// Reconcile an in-flight/ambiguous melt quote BEFORE any new attempt.
	if rec.QuoteID != "" && (rec.Status == ClosingMigrationMeltSubmitted || rec.QuoteState == "PENDING" || rec.QuoteState == "unknown") {
		if mw, ok := m.tollwallet.(meltWallet); ok {
			state, err := mw.CheckMeltQuoteState(rec.QuoteID)
			if err != nil {
				rec.Error = fmt.Sprintf("reconcile melt quote %s: %v", rec.QuoteID, err)
				rec.QuoteState = "unknown"
				rec.Status = ClosingMigrationMeltSubmitted
				rec.Remediation = fmt.Sprintf("Melt outcome for quote %s is unresolved; check the mint/melt quote state before any retry. Do NOT submit a second melt blindly. Export fallback: `tollgate wallet migrate-closing --export --mint %s`.", rec.QuoteID, mintURL)
				recordClosingWarn(&rec)
				return rec
			}
			rec.QuoteState = state.State.String()
			if state.State == tollwallet.StatePaid {
				rec.Balance = m.tollwallet.GetBalanceByMint(mintURL)
				rec.QuoteState = tollwallet.StatePaid.String()
				if rec.Balance == 0 {
					rec.Status = ClosingMigrationPaid
					rec.Migrated = true
					rec.Error = ""
					rec.Remediation = ""
					rec.CompletedAt = now
				} else {
					rec.Status = ClosingMigrationPaidResidual
					rec.Migrated = false
					rec.Error = fmt.Sprintf("melt confirmed paid but %d sats remain at mint", rec.Balance)
					rec.Remediation = fmt.Sprintf("Melt was confirmed paid; the remaining %d sats could not be moved in this pass (fee guard leaves a small residual). Retry `tollgate wallet migrate-closing --mint %s` or export with `--export`. Not marked migrated/retired.", rec.Balance, mintURL)
				}
				recordClosingWarn(&rec)
				return rec
			}
			if state.State == tollwallet.StatePending {
				rec.Status = ClosingMigrationMeltSubmitted
				rec.Error = "melt quote still pending at mint; will reconcile again"
				rec.Remediation = fmt.Sprintf("Wait for melt quote %s to settle; do NOT submit a second melt. Export fallback: `tollgate wallet migrate-closing --export --mint %s`.", rec.QuoteID, mintURL)
				recordClosingWarn(&rec)
				return rec
			}
			if state.State == tollwallet.StateUnpaid {
				// Confirmed unpaid: the mint did not pay, so a new operator
				// retry is safe. Clear the quote; do not auto-retry in a loop.
				rec.QuoteID = ""
				rec.QuoteState = "UNPAID"
				rec.Status = ClosingMigrationFailed
				rec.Error = "melt quote confirmed unpaid at mint; safe to retry after fixing the cause"
				rec.Remediation = fmt.Sprintf("Retry manually with `tollgate wallet migrate-closing --mint %s` or export with `--export`.", mintURL)
				recordClosingWarn(&rec)
				return rec
			}
		}
	}

	if balance == 0 {
		rec.Status = ClosingMigrationRetired
		rec.Balance = 0
		rec.Remediation = ""
		rec.Error = ""
		rec.CompletedAt = now
		recordClosingWarn(&rec)
		return rec
	}

	// Hard terminal states are not retried repeatedly.
	if rec.Status == ClosingMigrationBlocked || rec.Status == ClosingMigrationFailed {
		if !opts.DryRun && !opts.Export {
			// A manual invocation retries; an automatic tick does not hammer a
			// hard refusal.
			if auto {
				recordClosingWarn(&rec)
				return rec
			}
		}
	}

	destination := m.closingMigrationDestination(opts)

	if auto {
		autoEnabled := m.config != nil && m.config.ClosingMintMigration.AutoMigrate
		dry := m.config != nil && m.config.ClosingMintMigration.DryRun
		if !autoEnabled && !dry {
			rec.Status = ClosingMigrationAwaitingOperator
			rec.Destination = destination
			rec.Remediation = fmt.Sprintf("Automatic migration is disabled. Run `tollgate wallet migrate-closing --dry-run` to simulate, then `tollgate wallet migrate-closing --yes` to attempt melt to %s, or `--export` to extract raw ecash.", destination)
			rec.Error = ""
			recordClosingWarn(&rec)
			return rec
		}
		if dry {
			opts.DryRun = true
		}
	}

	if opts.DryRun {
		rec.Status = ClosingMigrationDryRun
		rec.Destination = destination
		rec.Remediation = ""
		if destination == "" {
			rec.Error = "no payout destination configured"
			rec.Remediation = "Configure closing_mint_migration.payout_lightning_address or identities.json owner.lightning_address; funds are unchanged."
		} else {
			rec.Error = ""
			rec.MaxFeeSats = m.closingMigrationMaxFee(opts, balance)
		}
		recordClosingWarn(&rec)
		return rec
	}

	if destination == "" {
		rec.Status = ClosingMigrationBlocked
		rec.Reason = firstNonEmpty(rec.Reason, "closing mint")
		rec.Error = "no payout destination configured (closing_mint_migration.payout_lightning_address / owner identity lightning_address)"
		rec.Remediation = "Configure a payout Lightning address or export manually with `tollgate wallet migrate-closing --export --mint " + mintURL + "`. Wallet balance is unchanged; migration NOT completed."
		recordClosingWarn(&rec)
		return rec
	}
	rec.Destination = destination

	// Pre-flight: the closing reason may already prove NUT-05 withdrawals are
	// disabled (e.g. /v1/info disabled or a quote refusal saying withdrawals
	// are off). Do not pretend to migrate or fetch an invoice in that case.
	lowerReason := strings.ToLower(rec.Reason)
	if strings.Contains(lowerReason, "nut-05") || strings.Contains(lowerReason, "withdrawals are off") || strings.Contains(lowerReason, "withdrawal disabled") {
		rec.Status = ClosingMigrationBlocked
		rec.Error = "mint reports Lightning withdrawals disabled/closing: " + rec.Reason
		rec.Remediation = closingRemediation(mintURL)
		recordClosingWarn(&rec)
		return rec
	}

	mw, ok := m.tollwallet.(meltWallet)
	if !ok {
		rec.Status = ClosingMigrationBlocked
		rec.Error = "wallet backend does not support NUT-05 melt quotes/melt"
		rec.Remediation = closingRemediation(mintURL)
		recordClosingWarn(&rec)
		return rec
	}

	maxFee := m.closingMigrationMaxFee(opts, balance)
	// The mint requires input proofs to cover invoice amount + fee reserve,
	// and the invoice amount is fixed when the LNURL invoice is fetched.
	// Leave the fee guard as headroom so the quote can actually fit inside the
	// mint balance; any unused headroom stays at the mint and is reported as a
	// residual instead of being silently declared migrated.
	if maxFee >= balance {
		maxFee = balance / 2
	}
	invoiceAmount := balance - maxFee
	if invoiceAmount == 0 {
		rec.Status = ClosingMigrationBlocked
		rec.Error = fmt.Sprintf("balance %d sats is too small to migrate with fee headroom (max_fee=%d)", balance, maxFee)
		rec.Remediation = closingRemediation(mintURL)
		recordClosingWarn(&rec)
		return rec
	}
	rec.MaxFeeSats = maxFee
	invoice, err := closingMintInvoiceFetcher(destination, invoiceAmount)
	if err != nil {
		rec.Status = ClosingMigrationFailed
		rec.Error = fmt.Sprintf("fetch payout invoice for %s: %v", destination, err)
		rec.Remediation = fmt.Sprintf("Payout destination unreachable; funds unchanged. Retry `tollgate wallet migrate-closing --mint %s` or export with `--export`.", mintURL)
		recordClosingWarn(&rec)
		return rec
	}
	quote, err := mw.RequestMeltQuote(invoice, mintURL)
	if err != nil {
		if isMintClosingError(err) || strings.Contains(strings.ToLower(err.Error()), "withdrawal") {
			// Hard refusal: classify the mint closing (sticky) and stop.
			if m.mintHealthTracker != nil {
				m.mintHealthTracker.RecordQuoteClosing(mintURL, err.Error())
				rec.Reason = err.Error()
			}
			rec.Status = ClosingMigrationBlocked
			rec.Error = "mint refused melt quote: " + err.Error()
			rec.Remediation = closingRemediation(mintURL)
			recordClosingWarn(&rec)
			return rec
		}
		rec.Status = ClosingMigrationFailed
		rec.Error = "request melt quote: " + err.Error()
		rec.Remediation = fmt.Sprintf("Melt quote failed; funds unchanged. Retry manually or export with `--export --mint %s`.", mintURL)
		recordClosingWarn(&rec)
		return rec
	}
	if quote == nil || quote.QuoteID == "" {
		rec.Status = ClosingMigrationFailed
		rec.Error = "mint returned empty melt quote"
		rec.Remediation = closingRemediation(mintURL)
		recordClosingWarn(&rec)
		return rec
	}
	if quote.Amount == 0 || quote.Amount > balance {
		rec.Status = ClosingMigrationBlocked
		rec.Error = fmt.Sprintf("melt quote amount %d outside wallet balance %d", quote.Amount, balance)
		rec.Remediation = fmt.Sprintf("Amount guard tripped; no melt submitted. Export with `tollgate wallet migrate-closing --export --mint %s`.", mintURL)
		recordClosingWarn(&rec)
		return rec
	}
	if quote.FeeReserve > maxFee {
		rec.Status = ClosingMigrationBlocked
		rec.Error = fmt.Sprintf("melt fee reserve %d exceeds max fee guard %d", quote.FeeReserve, maxFee)
		rec.Remediation = fmt.Sprintf("Fee guard tripped; no melt submitted. Raise the limit deliberately or export with `tollgate wallet migrate-closing --export --mint %s`.", mintURL)
		recordClosingWarn(&rec)
		return rec
	}
	if quote.Amount+quote.FeeReserve > balance {
		rec.Status = ClosingMigrationBlocked
		rec.Error = fmt.Sprintf("melt amount %d + fee reserve %d exceeds balance %d", quote.Amount, quote.FeeReserve, balance)
		rec.Remediation = fmt.Sprintf("Amount/fee guard tripped; no melt submitted. Export with `tollgate wallet migrate-closing --export --mint %s`.", mintURL)
		recordClosingWarn(&rec)
		return rec
	}

	// Persist intent BEFORE the irreversible Melt call. A crash after this
	// point is reconciled via CheckMeltQuoteState on the next pass/restart.
	rec.Status = ClosingMigrationMeltSubmitted
	rec.QuoteID = quote.QuoteID
	rec.QuoteState = quote.State.String()
	rec.Amount = quote.Amount
	rec.FeeReserve = quote.FeeReserve
	rec.AttemptedAt = now
	rec.Error = ""
	rec.Remediation = ""
	store.Mints[mintURL] = &rec
	if err := m.saveMigrationStore(store); err != nil {
		// If we cannot persist the intent, do NOT perform the irreversible melt.
		rec.Status = ClosingMigrationFailed
		rec.Error = "could not persist melt intent before melt; no melt submitted: " + err.Error()
		rec.QuoteID = ""
		rec.Remediation = fmt.Sprintf("Disk write failed; funds unchanged. Export/manual recovery: `tollgate wallet migrate-closing --export --mint %s`.", mintURL)
		recordClosingWarn(&rec)
		return rec
	}

	log.Printf("CLOSING MINT MIGRATION: submitting melt quote=%s mint=%s amount=%d fee_reserve=%d max_fee=%d destination=%s",
		quote.QuoteID, mintURL, quote.Amount, quote.FeeReserve, maxFee, destination)

	result, meltErr := mw.Melt(quote.QuoteID)
	if meltErr != nil {
		// Ambiguous outcome: never auto-retry Melt. Reconcile via quote state.
		rec.Error = "melt request error (outcome ambiguous; reconcile before retrying): " + meltErr.Error()
		rec.QuoteState = "unknown"
		if state, stateErr := mw.CheckMeltQuoteState(quote.QuoteID); stateErr == nil && state != nil {
			rec.QuoteState = state.State.String()
			if state.State == tollwallet.StatePaid {
				rec.Balance = m.tollwallet.GetBalanceByMint(mintURL)
				if rec.Balance == 0 {
					rec.Status = ClosingMigrationPaid
					rec.Migrated = true
					rec.Error = ""
					rec.Remediation = ""
					rec.CompletedAt = time.Now().UTC()
				} else {
					rec.Status = ClosingMigrationPaidResidual
					rec.Migrated = false
					rec.Error = fmt.Sprintf("melt confirmed paid but %d sats remain at mint", rec.Balance)
					rec.Remediation = fmt.Sprintf("Melt was confirmed paid; the remaining %d sats could not be moved in this pass. Retry `tollgate wallet migrate-closing --mint %s` or export with `--export`. Not marked migrated/retired.", rec.Balance, mintURL)
				}
				recordClosingWarn(&rec)
				return rec
			}
		}
		rec.Status = ClosingMigrationMeltSubmitted
		rec.Remediation = fmt.Sprintf("Melt outcome unknown; do NOT submit a second melt. Next pass reconciles quote %s. Export fallback: `tollgate wallet migrate-closing --export --mint %s`.", quote.QuoteID, mintURL)
		recordClosingWarn(&rec)
		return rec
	}
	if result != nil && result.Paid {
		rec.QuoteState = tollwallet.StatePaid.String()
		rec.Balance = m.tollwallet.GetBalanceByMint(mintURL)
		if rec.Balance == 0 {
			rec.Status = ClosingMigrationPaid
			rec.Migrated = true
			rec.Error = ""
			rec.Remediation = ""
			rec.CompletedAt = time.Now().UTC()
		} else {
			rec.Status = ClosingMigrationPaidResidual
			rec.Migrated = false
			rec.Error = fmt.Sprintf("melt confirmed paid but %d sats remain at mint", rec.Balance)
			rec.Remediation = fmt.Sprintf("Melt was confirmed paid; the remaining %d sats could not be moved in this pass (fee guard leaves a small residual). Retry `tollgate wallet migrate-closing --mint %s` or export with `--export`. Not marked migrated/retired.", rec.Balance, mintURL)
		}
		recordClosingWarn(&rec)
		return rec
	}
	// Mint returned a non-paid result (e.g. PENDING/UNPAID). Persist and let
	// reconciliation decide; never resubmit Melt automatically.
	rec.Status = ClosingMigrationMeltSubmitted
	rec.QuoteState = "PENDING"
	rec.Error = "melt returned without confirmed PAID state"
	rec.Remediation = fmt.Sprintf("Reconcile quote %s before any retry; do NOT submit a second melt. Export fallback: `tollgate wallet migrate-closing --export --mint %s`.", quote.QuoteID, mintURL)
	recordClosingWarn(&rec)
	return rec
}

func (m *Merchant) exportClosingMint(rec ClosingMintMigrationRecord, opts ClosingMintMigrationOptions) ClosingMintMigrationRecord {
	// Pre-create the 0600 destination BEFORE draining the mint. Drain is
	// irreversible: an unwritable path / existing file must fail while the
	// funds are still in the wallet, never after the proofs were removed.
	outPath := strings.TrimSpace(opts.ExportPath)
	var (
		f   *os.File
		err error
	)
	if outPath != "" {
		outPath, err = filepath.Abs(outPath)
		if err != nil {
			rec.Status = ClosingMigrationFailed
			rec.Error = "resolve export path: " + err.Error()
			rec.Remediation = "No drain was attempted; wallet balance is unchanged."
			recordClosingWarn(&rec)
			return rec
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0700); err != nil {
			rec.Status = ClosingMigrationFailed
			rec.Error = "prepare export directory: " + err.Error()
			rec.Remediation = "No drain was attempted; wallet balance is unchanged."
			recordClosingWarn(&rec)
			return rec
		}
		f, err = os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			rec.Status = ClosingMigrationFailed
			rec.Error = "create 0600 export file before drain: " + err.Error()
			rec.Remediation = "No drain was attempted; wallet balance is unchanged. Choose a new --output path."
			recordClosingWarn(&rec)
			return rec
		}
	} else {
		dir := filepath.Dir(closingMintMigrationPath())
		if err := os.MkdirAll(dir, 0700); err != nil {
			rec.Status = ClosingMigrationFailed
			rec.Error = "prepare export directory: " + err.Error()
			rec.Remediation = "No drain was attempted; wallet balance is unchanged."
			recordClosingWarn(&rec)
			return rec
		}
		safe := strings.NewReplacer("https://", "", "http://", "", "/", "_", ":", "_").Replace(rec.MintURL)
		f, err = os.CreateTemp(dir, fmt.Sprintf("closing-mint-export-%s-%s-*.txt", safe, time.Now().UTC().Format("20060102T150405Z")))
		if err != nil {
			rec.Status = ClosingMigrationFailed
			rec.Error = "create 0600 export file before drain: " + err.Error()
			rec.Remediation = "No drain was attempted; wallet balance is unchanged."
			recordClosingWarn(&rec)
			return rec
		}
		outPath = f.Name()
		if err := f.Chmod(0600); err != nil {
			_ = f.Close()
			_ = os.Remove(outPath)
			rec.Status = ClosingMigrationFailed
			rec.Error = "chmod 0600 export file before drain: " + err.Error()
			rec.Remediation = "No drain was attempted; wallet balance is unchanged."
			recordClosingWarn(&rec)
			return rec
		}
	}
	rec.ExportPath = outPath

	token, amount, drainErr := m.DrainMint(rec.MintURL)
	if drainErr != nil {
		_ = f.Close()
		_ = os.Remove(outPath)
		rec.Status = ClosingMigrationFailed
		rec.Error = "export drain failed: " + drainErr.Error()
		rec.Remediation = fmt.Sprintf("Export failed; no token was written and the empty placeholder file was removed. Check mint reachability and retry `tollgate wallet migrate-closing --export --mint %s`.", rec.MintURL)
		recordClosingWarn(&rec)
		return rec
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		_ = f.Close()
		rec.Status = ClosingMigrationFailed
		rec.Error = "drain succeeded but writing the export token failed: " + err.Error()
		rec.Remediation = "A drain token was produced but the export file could not be completed. Do NOT repeat the drain; check the mint/wallet state and recover manually. No Lightning migration occurred."
		recordClosingWarn(&rec)
		return rec
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		rec.Status = ClosingMigrationFailed
		rec.Error = "drain succeeded but syncing the export token file failed: " + err.Error()
		rec.Remediation = "Inspect the export file before any retry; do NOT repeat the drain. No Lightning migration occurred."
		recordClosingWarn(&rec)
		return rec
	}
	if err := f.Close(); err != nil {
		rec.Status = ClosingMigrationFailed
		rec.Error = "drain succeeded but closing the export token file failed: " + err.Error()
		rec.Remediation = "Inspect the export file before any retry; do NOT repeat the drain. No Lightning migration occurred."
		recordClosingWarn(&rec)
		return rec
	}
	rec.Status = ClosingMigrationExported
	rec.Exported = true
	rec.Migrated = false
	rec.Amount = amount
	rec.Balance = m.tollwallet.GetBalanceByMint(rec.MintURL)
	rec.Error = ""
	rec.Remediation = fmt.Sprintf("Raw ecash token saved to %s (mode 0600). Keep it secret; this is NOT a Lightning migration - redeem it at another mint or follow the mint's support instructions before shutdown.", rec.ExportPath)
	rec.CompletedAt = time.Now().UTC()
	recordClosingWarn(&rec)
	return rec
}

func writeSecretFile0600(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	if _, err := f.WriteString(content + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// GetClosingMintMigrations returns persisted migration records for health/CLI
// diagnostics (without any tokens or secrets).
func (m *Merchant) GetClosingMintMigrations() map[string]ClosingMintMigrationRecord {
	out := map[string]ClosingMintMigrationRecord{}
	if m == nil {
		return out
	}
	m.closingMigrationMu.Lock()
	defer m.closingMigrationMu.Unlock()
	store, err := m.loadMigrationStore()
	if err != nil {
		return out
	}
	for k, rec := range store.Mints {
		if rec != nil {
			out[k] = *rec
		}
	}
	return out
}

// autoHandleClosingMint is called periodically by the payout routine (and
// immediately after a closing quote refusal). It only performs a melt when
// the operator explicitly enabled closing_mint_migration.auto_migrate (or
// dry_run is configured); otherwise it records and logs an actionable warning.
func (m *Merchant) autoHandleClosingMint(mintURL string) {
	if m == nil || m.mintHealthTracker == nil {
		return
	}
	if isClosing, _ := m.mintHealthTracker.IsClosing(mintURL); !isClosing {
		return
	}
	if m.tollwallet == nil {
		return
	}
	if m.tollwallet.GetBalanceByMint(mintURL) == 0 {
		// Record retired once if not already.
		m.closingMigrationMu.Lock()
		store, err := m.loadMigrationStore()
		if err == nil {
			if rec, ok := store.Mints[mintURL]; !ok || rec == nil || rec.Status != ClosingMigrationRetired {
				now := time.Now().UTC()
				if rec == nil {
					rec = &ClosingMintMigrationRecord{MintURL: mintURL, Reason: "closing mint"}
				}
				rec.Status = ClosingMigrationRetired
				rec.Balance = 0
				rec.UpdatedAt = now
				rec.CompletedAt = now
				store.Mints[mintURL] = rec
				_ = m.saveMigrationStore(store)
				recordClosingWarn(rec)
			}
		}
		m.closingMigrationMu.Unlock()
		return
	}

	// If a record already exists in a terminal/no-retry state and auto-migrate
	// is disabled, avoid rewriting the same warning every tick.
	m.closingMigrationMu.Lock()
	store, err := m.loadMigrationStore()
	if err != nil {
		m.closingMigrationMu.Unlock()
		return
	}
	existing := store.Mints[mintURL]
	autoEnabled := m.config != nil && m.config.ClosingMintMigration.AutoMigrate
	dry := m.config != nil && m.config.ClosingMintMigration.DryRun
	if existing != nil && dry && existing.Status == ClosingMigrationDryRun {
		m.closingMigrationMu.Unlock()
		return
	}
	if existing != nil && !autoEnabled && !dry {
		switch existing.Status {
		case ClosingMigrationAwaitingOperator, ClosingMigrationBlocked, ClosingMigrationFailed, ClosingMigrationExported, ClosingMigrationPaidResidual:
			m.closingMigrationMu.Unlock()
			return
		}
	}
	if existing != nil && autoEnabled {
		switch existing.Status {
		case ClosingMigrationBlocked, ClosingMigrationExported, ClosingMigrationPaidResidual:
			m.closingMigrationMu.Unlock()
			return
		}
	}
	m.closingMigrationMu.Unlock()

	_ = m.MigrateClosingMints(ClosingMintMigrationOptions{Auto: true})
}
