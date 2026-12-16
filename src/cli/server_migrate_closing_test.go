package cli

import (
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
)

type migrateClosingMockMerchant struct {
	merchant.MerchantInterface
	lastOpts merchant.ClosingMintMigrationOptions
	report   merchant.ClosingMintMigrationReport
}

func (m *migrateClosingMockMerchant) MigrateClosingMints(opts merchant.ClosingMintMigrationOptions) merchant.ClosingMintMigrationReport {
	m.lastOpts = opts
	return m.report
}

func (m *migrateClosingMockMerchant) GetClosingMintMigrations() map[string]merchant.ClosingMintMigrationRecord {
	return map[string]merchant.ClosingMintMigrationRecord{}
}

func TestHandleWalletMigrateClosingParsesFlagsAndReturnsReport(t *testing.T) {
	mock := &migrateClosingMockMerchant{
		report: merchant.ClosingMintMigrationReport{
			Success: true,
			DryRun:  true,
			Message: "processed 1 closing mint(s)",
			Records: map[string]merchant.ClosingMintMigrationRecord{
				"http://mint.test/closing": {MintURL: "http://mint.test/closing", Status: merchant.ClosingMigrationDryRun, Balance: 500},
			},
		},
	}
	srv := newDrainTestServer(t, mock)
	resp := srv.handleWalletCommand([]string{"migrate-closing"}, map[string]string{
		"dry_run": "true",
		"mint":    "http://mint.test/closing",
		"max_fee": "25",
		"payout":  "owner@example.com",
	})
	if !resp.Success {
		t.Fatalf("expected success, got %+v", resp)
	}
	if !mock.lastOpts.DryRun || mock.lastOpts.MintURL != "http://mint.test/closing" || mock.lastOpts.MaxFeeSats != 25 || mock.lastOpts.PayoutAddress != "owner@example.com" {
		t.Fatalf("flags not parsed into options: %+v", mock.lastOpts)
	}
	report, ok := resp.Data.(merchant.ClosingMintMigrationReport)
	if !ok || report.Records["http://mint.test/closing"].Status != merchant.ClosingMigrationDryRun {
		t.Fatalf("unexpected response data: %#v", resp.Data)
	}
}

func TestHandleWalletMigrateClosingFailureSurfacesError(t *testing.T) {
	mock := &migrateClosingMockMerchant{
		report: merchant.ClosingMintMigrationReport{
			Success: false,
			Message: "processed 1 closing mint(s)",
			Errors:  []string{"http://mint.test/closing: melt fee reserve 50 exceeds max fee guard 5"},
			Records: map[string]merchant.ClosingMintMigrationRecord{},
		},
	}
	srv := newDrainTestServer(t, mock)
	resp := srv.handleWalletCommand([]string{"migrate-closing"}, map[string]string{"export": "1", "output": "/tmp/out.txt"})
	if resp.Success {
		t.Fatalf("expected failure, got %+v", resp)
	}
	if !mock.lastOpts.Export || mock.lastOpts.ExportPath != "/tmp/out.txt" {
		t.Fatalf("export flags not parsed: %+v", mock.lastOpts)
	}
	if resp.Error == "" {
		t.Fatal("expected error text in response")
	}
}
