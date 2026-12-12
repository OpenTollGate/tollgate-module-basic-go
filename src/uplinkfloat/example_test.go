package uplinkfloat

import "fmt"

func ExampleLedger() {
	// Snapshots supplied by the caller, not operations performed by this package.
	snapshots := []Ledger{
		{Liabilities: 40, Holdings: 60},
		{Liabilities: 40, ProviderBalance: 60}, // Transfer assets, not liabilities.
		// Service discharges 10 of obligations at a provider cost of 8.
		// The returned own claim is NOT added to Holdings as an independent asset.
		{Liabilities: 30, ProviderBalance: 52},
	}
	for _, l := range snapshots {
		report, err := l.Report()
		fmt.Println(report.Outstanding, report.Coverage, report.Solvent, report.LowerBound, err)
	}
	// Output:
	// 40 60 true false <nil>
	// 40 60 true false <nil>
	// 30 52 true false <nil>
}
