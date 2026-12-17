package reserve

import (
	"testing"
	"time"
)

func newReserve(floors map[string]uint64) *Reserve {
	return New(Policy{
		Floors: floors,
		Now:    func() time.Time { return time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC) },
	})
}

// The policy rule this package exists for: a low balance is reported, and nothing about
// a balance becomes a sale decision.
func TestLowBalanceRaisesAnAlarm(t *testing.T) {
	r := newReserve(map[string]uint64{"https://mint.a": 500})
	r.Observe("https://mint.a", 100)

	alarms := r.Alarms()
	if len(alarms) != 1 {
		t.Fatalf("alarms = %d want 1", len(alarms))
	}
	if alarms[0].Level != LevelWarn || alarms[0].Mint != "https://mint.a" {
		t.Fatalf("unexpected alarm: %+v", alarms[0])
	}
	if alarms[0].Balance != 100 || alarms[0].Floor != 500 {
		t.Fatalf("alarm carries the wrong numbers: %+v", alarms[0])
	}
}

func TestHealthyBalanceRaisesNothing(t *testing.T) {
	r := newReserve(map[string]uint64{"https://mint.a": 500})
	r.Observe("https://mint.a", 10_000)
	if n := len(r.Alarms()); n != 0 {
		t.Fatalf("a healthy balance raised %d alarms", n)
	}
}

func TestEmptyBalanceIsItsOwnLevel(t *testing.T) {
	r := newReserve(map[string]uint64{"https://mint.a": 500})
	r.Observe("https://mint.a", 0)
	alarms := r.Alarms()
	if len(alarms) != 1 || alarms[0].Level != LevelEmpty {
		t.Fatalf("zero balance: %+v", alarms)
	}
}

// An unobserved mint must not alarm. Reporting zero would raise an "empty" alarm about a
// mint nobody asked, and an operator learns to ignore alarms that fire about the unknown.
func TestUnobservedMintRaisesNoAlarm(t *testing.T) {
	r := newReserve(map[string]uint64{"https://mint.a": 500, "https://mint.b": 500})
	r.Observe("https://mint.a", 10_000)
	if n := len(r.Alarms()); n != 0 {
		t.Fatalf("%d alarms from an unobserved mint", n)
	}
	if _, observed := r.Balance("https://mint.b"); observed {
		t.Fatal("an unobserved mint reported a balance")
	}
}

func TestMintWithoutFloorNeverWarns(t *testing.T) {
	r := newReserve(map[string]uint64{})
	r.Observe("https://mint.a", 0)
	if n := len(r.Alarms()); n != 0 {
		t.Fatalf("a mint with no floor raised %d alarms", n)
	}
}

// The zero-float case: nothing held anywhere, and this is a FACT, not a refusal. Nothing
// in this package returns a sale decision, and `Funded` is a question, not permission.
func TestZeroFloatIsAFactNotARefusal(t *testing.T) {
	r := newReserve(map[string]uint64{"https://mint.a": 500})
	if r.Funded() {
		t.Fatal("an empty reserve reported funded")
	}
	r.Observe("https://mint.a", 0)
	if r.Funded() {
		t.Fatal("a zero balance reported funded")
	}
	// And a zero balance is still observable and alarming — the bootstrap does not become
	// invisible just because it holds nothing.
	if n := len(r.Alarms()); n != 1 {
		t.Fatalf("the bootstrap state raised %d alarms, want 1", n)
	}
}

func TestFundedWithSumsAcrossMints(t *testing.T) {
	r := newReserve(nil)
	r.Observe("https://mint.a", 100)
	r.Observe("https://mint.b", 250)
	if r.FundedWith(400) {
		t.Fatal("reported 400 funded with 350")
	}
	if !r.FundedWith(350) {
		t.Fatal("reported 350 unfunded with 350")
	}
}

// Alarms are sorted so a log diff between two runs is readable.
func TestAlarmsAreSortedByMint(t *testing.T) {
	r := newReserve(map[string]uint64{
		"https://mint.c": 100, "https://mint.a": 100, "https://mint.b": 100,
	})
	r.Observe("https://mint.c", 0)
	r.Observe("https://mint.a", 0)
	r.Observe("https://mint.b", 0)
	alarms := r.Alarms()
	if len(alarms) != 3 {
		t.Fatalf("alarms = %d", len(alarms))
	}
	for i := 1; i < len(alarms); i++ {
		if alarms[i-1].Mint >= alarms[i].Mint {
			t.Fatalf("alarms not sorted: %v", alarms)
		}
	}
}

// A stale balance is a stale alarm, never a wrong sale: Age reports how old the belief
// is so an operator can discount it.
func TestAgeReportsHowStaleTheBeliefIs(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	r := New(Policy{Floors: map[string]uint64{"https://mint.a": 500}, Now: func() time.Time { return now }})
	if _, ok := r.Age("https://mint.a"); ok {
		t.Fatal("an unobserved mint reported an age")
	}
	r.Observe("https://mint.a", 1000)
	now = now.Add(90 * time.Second)
	age, ok := r.Age("https://mint.a")
	if !ok || age != 90*time.Second {
		t.Fatalf("age = %v ok=%v", age, ok)
	}
	// The balance itself does not drift: it is what we last observed.
	if b, _ := r.Balance("https://mint.a"); b != 1000 {
		t.Fatalf("balance changed without an observation: %d", b)
	}
}

func TestAlarmStringIsReadable(t *testing.T) {
	a := Alarm{Mint: "https://mint.a", Level: LevelWarn, Balance: 100, Floor: 500}
	got := a.String()
	if got == "" || !contains(got, "warn") || !contains(got, "100") {
		t.Fatalf("unreadable alarm: %q", got)
	}
}

func contains(h, n string) bool {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return true
		}
	}
	return false
}
