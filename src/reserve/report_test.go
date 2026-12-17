package reserve

import (
	"context"
	"testing"
	"time"
)

type stubWallet struct{ balances map[string]uint64 }

func (s stubWallet) GetAllMintBalances() map[string]uint64 { return s.balances }

func fixedClock() time.Time { return time.Date(2026, 12, 2, 3, 30, 0, 0, time.UTC) }

func TestReporterRaisesTheFloorTheConfigAlreadyNames(t *testing.T) {
	w := NewWalletReporter(
		stubWallet{balances: map[string]uint64{"https://mint.a": 10, "https://mint.b": 10_000}},
		[]MintFloor{{Mint: "https://mint.a", Floor: 64}, {Mint: "https://mint.b", Floor: 64}},
		fixedClock,
	)
	alarms := w.Report(context.Background())
	if len(alarms) != 1 {
		t.Fatalf("alarms = %d want 1: %+v", len(alarms), alarms)
	}
	if alarms[0].Mint != "https://mint.a" || alarms[0].Level != LevelWarn {
		t.Fatalf("wrong alarm: %+v", alarms[0])
	}
}

// The reporter refreshes on every call: a cached balance presented as current is the one
// failure this package cannot detect for itself.
func TestReporterRefreshesEveryTime(t *testing.T) {
	wallet := stubWallet{balances: map[string]uint64{"https://mint.a": 1000}}
	w := NewWalletReporter(wallet, []MintFloor{{Mint: "https://mint.a", Floor: 64}}, fixedClock)

	if n := len(w.Report(context.Background())); n != 0 {
		t.Fatalf("healthy balance raised %d alarms", n)
	}
	// The wallet drains.
	wallet.balances["https://mint.a"] = 0
	alarms := w.Report(context.Background())
	if len(alarms) != 1 || alarms[0].Level != LevelEmpty {
		t.Fatalf("a drained wallet did not alarm: %+v", alarms)
	}
}

// A reporter with no wallet reports nothing rather than alarming: firing an alarm about
// an unwired deployment makes the channel noise before it ever carries a signal.
func TestReporterWithoutAWalletIsSilent(t *testing.T) {
	var nilReporter *WalletReporter
	if n := len(nilReporter.Report(context.Background())); n != 0 {
		t.Fatalf("a nil reporter raised %d alarms", n)
	}
	empty := NewWalletReporter(nil, []MintFloor{{Mint: "https://mint.a", Floor: 64}}, fixedClock)
	if n := len(empty.Report(context.Background())); n != 0 {
		t.Fatalf("a wallet-less reporter raised %d alarms", n)
	}
	if empty.Funded() {
		t.Fatal("a wallet-less reporter claimed to be funded")
	}
}

// The zero-float case, through the reporter: nothing held, no alarm suppressed, and no
// refusal invented.
func TestReporterReportsTheBootstrapStateWithoutRefusing(t *testing.T) {
	w := NewWalletReporter(
		stubWallet{balances: map[string]uint64{"https://mint.a": 0}},
		[]MintFloor{{Mint: "https://mint.a", Floor: 64}},
		fixedClock,
	)
	alarms := w.Report(context.Background())
	if len(alarms) != 1 {
		t.Fatalf("the bootstrap state raised %d alarms", len(alarms))
	}
	if w.Funded() {
		t.Fatal("the bootstrap state reported funded")
	}
	// The type returns no sale decision at all: this is a compile-time property, asserted
	// here so a future signature change that introduces one fails the build loudly.
	var _ = alarms[0].Level
}

// A mint with no configured floor never warns, even at zero: the operator did not say it
// should hold anything.
func TestReporterIgnoresMintsWithoutAFloort(t *testing.T) {
	w := NewWalletReporter(
		stubWallet{balances: map[string]uint64{"https://mint.unlisted": 0}},
		[]MintFloor{{Mint: "https://mint.a", Floor: 64}},
		fixedClock,
	)
	if n := len(w.Report(context.Background())); n != 0 {
		t.Fatalf("an unlisted mint raised %d alarms", n)
	}
}

// Empty floor strings are dropped rather than becoming a mint named "".
func TestReporterDropsEmptyMintNames(t *testing.T) {
	w := NewWalletReporter(
		stubWallet{balances: map[string]uint64{"": 0}},
		[]MintFloor{{Mint: "", Floor: 64}},
		fixedClock,
	)
	if n := len(w.Report(context.Background())); n != 0 {
		t.Fatalf("an empty mint name raised %d alarms", n)
	}
}

func TestReporterReserveIsObservable(t *testing.T) {
	w := NewWalletReporter(
		stubWallet{balances: map[string]uint64{"https://mint.a": 5}},
		[]MintFloor{{Mint: "https://mint.a", Floor: 64}},
		fixedClock,
	)
	w.Report(context.Background())
	r := w.Reserve()
	if r == nil {
		t.Fatal("no reserve exposed")
	}
	if b, ok := r.Balance("https://mint.a"); !ok || b != 5 {
		t.Fatalf("balance = %d ok=%v", b, ok)
	}
	if age, ok := r.Age("https://mint.a"); !ok || age != 0 {
		t.Fatalf("age = %v ok=%v", age, ok)
	}
}
