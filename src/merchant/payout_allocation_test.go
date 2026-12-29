package merchant

import "testing"

func TestAllocatePayoutAmounts_OwnerUnsetRedirectsEntireAmountToDevSplit(t *testing.T) {
	recipients := []payoutRecipient{
		{identity: "c08r4d0r", factor: 0.07},
		{identity: "amperstrand", factor: 0.07},
		{identity: "origami74", factor: 0.07},
	}

	if !allocatePayoutAmounts(recipients, 101) {
		t.Fatal("allocatePayoutAmounts returned false")
	}

	var got uint64
	for _, recipient := range recipients {
		got += recipient.amount
		if recipient.amount < 33 || recipient.amount > 34 {
			t.Errorf("%s received %d, want one of 33 or 34", recipient.identity, recipient.amount)
		}
	}
	if got != 101 {
		t.Fatalf("allocated %d sats, want all 101", got)
	}
}

func TestAllocatePayoutAmounts_ConfiguredOwnerKeepsConfiguredSplit(t *testing.T) {
	recipients := []payoutRecipient{
		{identity: "owner", factor: 0.79, isOwner: true},
		{identity: "c08r4d0r", factor: 0.07},
		{identity: "amperstrand", factor: 0.07},
		{identity: "origami74", factor: 0.07},
	}

	if !allocatePayoutAmounts(recipients, 100) {
		t.Fatal("allocatePayoutAmounts returned false")
	}
	want := []uint64{79, 7, 7, 7}
	for i, recipient := range recipients {
		if recipient.amount != want[i] {
			t.Errorf("%s received %d sats, want %d", recipient.identity, recipient.amount, want[i])
		}
	}
}

func TestAllocatePayoutAmounts_RefusesZeroFactors(t *testing.T) {
	if allocatePayoutAmounts([]payoutRecipient{{identity: "dev", factor: 0}}, 1) {
		t.Fatal("allocatePayoutAmounts accepted zero total factors")
	}
}
