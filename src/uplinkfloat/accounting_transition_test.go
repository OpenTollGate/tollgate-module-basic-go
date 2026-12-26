package uplinkfloat

import "testing"

func TestAssetTransferPreservesLiabilities(t *testing.T) {
	// Moving assets must not recreate customer debt.
	before := Ledger{Liabilities: 40, Holdings: 60}
	after := before
	after.Holdings, after.ProviderBalance = 0, 60
	for _, l := range []Ledger{before, after} {
		if amount, err := l.TopUpNeededChecked(0, 0); err != nil || amount != 0 {
			t.Errorf("transfer requires no funding: amount=%d error=%v", amount, err)
		}
		if l.Outstanding() != 40 || l.Required() != 40 || l.Coverage() != 60 || !l.Solvent() {
			t.Errorf("asset transfer changed obligations: %+v outstanding=%d", l, l.Outstanding())
		}
	}
}

func TestStaleProofBackingUnknown(t *testing.T) {
	// Supplied holdings could be stale proofs spent elsewhere: no live query occurs.
	l := Ledger{Liabilities: 40, Holdings: 60}
	plain, err := l.Report()
	if err != nil {
		t.Fatal(err)
	}
	if plain.LowerBound || plain.Observed || !plain.Solvent {
		t.Errorf("plain backing must be unknown: %+v", plain)
	}
	for _, observed := range []uint64{0, 60, 70} {
		report, err := l.ReportAgainst(observed)
		if err != nil {
			t.Fatal(err)
		}
		if report.LowerBound || !report.Observed {
			t.Errorf("numeric observation cannot establish backing: %+v", report)
		}
	}
}
