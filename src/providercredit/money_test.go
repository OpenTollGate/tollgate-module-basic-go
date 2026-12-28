package providercredit

import (
	"math"
	"testing"
)

// Test 10: micro-USD → MB → bytes, including the floor boundary and the
// overflow refusal.
func TestMoneyMathTable(t *testing.T) {
	cases := []struct {
		name        string
		amountMicro uint64
		pricePerMB  uint64
		wantMB      uint64
		wantMBErr   bool
		wantBytes   uint64
		wantByteErr bool
	}{
		{name: "exact one MB", amountMicro: 1100, pricePerMB: 1100, wantMB: 1, wantBytes: 1_000_000},
		{name: "exact ten MB", amountMicro: 11_000, pricePerMB: 1100, wantMB: 10, wantBytes: 10_000_000},
		{name: "floor below one", amountMicro: 1099, pricePerMB: 1100, wantMBErr: true, wantByteErr: true},
		{name: "one micro over one MB floors down", amountMicro: 2199, pricePerMB: 1100, wantMB: 1, wantBytes: 1_000_000},
		{name: "exact two MB boundary", amountMicro: 2200, pricePerMB: 1100, wantMB: 2, wantBytes: 2_000_000},
		{name: "price one", amountMicro: 3, pricePerMB: 1, wantMB: 3, wantBytes: 3_000_000},
		{name: "zero amount", amountMicro: 0, pricePerMB: 1100, wantMBErr: true, wantByteErr: true},
		{name: "zero price", amountMicro: 1100, pricePerMB: 0, wantMBErr: true, wantByteErr: true},
		{name: "large but representable", amountMicro: 20_000_000, pricePerMB: 1100, wantMB: 18_181, wantBytes: 18_181_000_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mb, err := MB(c.amountMicro, c.pricePerMB)
			if c.wantMBErr {
				if err == nil {
					t.Fatalf("MB(%d,%d) = %d, want an error", c.amountMicro, c.pricePerMB, mb)
				}
				if c.amountMicro == 0 || c.amountMicro < c.pricePerMB {
					if !isBelowOneMB(err) {
						t.Fatalf("MB error = %v, want ErrCreditBelowOneMB", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("MB(%d,%d): %v", c.amountMicro, c.pricePerMB, err)
			}
			if mb != c.wantMB {
				t.Fatalf("MB = %d, want %d", mb, c.wantMB)
			}
			b, err := Bytes(mb)
			if err != nil {
				t.Fatalf("Bytes(%d): %v", mb, err)
			}
			if b != c.wantBytes {
				t.Fatalf("Bytes = %d, want %d", b, c.wantBytes)
			}
			allot, err := AllotmentBytes(c.amountMicro, c.pricePerMB)
			if err != nil {
				t.Fatalf("AllotmentBytes: %v", err)
			}
			if allot != c.wantBytes {
				t.Fatalf("AllotmentBytes = %d, want %d", allot, c.wantBytes)
			}
		})
	}
}

func isBelowOneMB(err error) bool { return err == ErrCreditBelowOneMB || err == ErrPriceZero }

// TestBytesOverflowRefusal: a megabyte count that would wrap uint64 is refused
// rather than wrapped.
func TestBytesOverflowRefusal(t *testing.T) {
	maxMB := math.MaxUint64 / BytesPerMB
	if _, err := Bytes(maxMB); err != nil {
		t.Fatalf("Bytes(%d) refused a representable value: %v", maxMB, err)
	}
	if _, err := Bytes(maxMB + 1); err != ErrAmountOverflow {
		t.Fatalf("Bytes(maxMB+1) error = %v, want ErrAmountOverflow", err)
	}
	if _, err := Bytes(math.MaxUint64); err != ErrAmountOverflow {
		t.Fatalf("Bytes(MaxUint64) error = %v, want ErrAmountOverflow", err)
	}
	if b, err := Bytes(maxMB); err != nil || b == 0 {
		t.Fatalf("Bytes(maxMB) = (%d,%v)", b, err)
	}
}

// TestCreditBelowOneMBIsDistinct asserts the refusal is its own error, not a
// zero-valued grant.
func TestCreditBelowOneMBIsDistinct(t *testing.T) {
	mb, err := MB(1099, 1100)
	if err != ErrCreditBelowOneMB {
		t.Fatalf("error = %v, want ErrCreditBelowOneMB", err)
	}
	if mb != 0 {
		t.Fatalf("MB = %d, want 0", mb)
	}
	if _, err := AllotmentBytes(1099, 1100); err != ErrCreditBelowOneMB {
		t.Fatalf("AllotmentBytes error = %v, want ErrCreditBelowOneMB", err)
	}
	// A price of zero is a different refusal.
	if _, err := MB(1100, 0); err != ErrPriceZero {
		t.Fatalf("zero price error = %v, want ErrPriceZero", err)
	}
}

// TestParseDecimalMicro pins the string→micro-USD conversion, including the
// floor past six places and the exact decimal values float64 would corrupt.
func TestParseDecimalMicro(t *testing.T) {
	cases := []struct {
		in   string
		want uint64
		ok   bool
	}{
		{"4.388", 4_388_000, true},
		{"4.388000", 4_388_000, true},
		{"0", 0, true},
		{"0.000001", 1, true},
		{"0.0000009", 0, true},         // floors to zero
		{"1.2345678", 1_234_567, true}, // floors past six
		{"1.5", 1_500_000, true},
		{".5", 500_000, true},
		{"10.", 10_000_000, true},
		{"  2.25  ", 2_250_000, true},
		{"0.1", 100_000, true},
		{"0.29", 290_000, true},
		{"1.15", 1_150_000, true},
		{"", 0, false},
		{"abc", 0, false},
		{"1.2.3", 0, false},
		{"-1", 0, false},
		{"+1", 0, false},
		{"1e6", 0, false},
		{"18446744073710", 0, false}, // overflows micro-USD
	}
	for _, c := range cases {
		got, err := ParseDecimalMicro(c.in)
		if c.ok {
			if err != nil {
				t.Errorf("ParseDecimalMicro(%q): %v", c.in, err)
				continue
			}
			if got != c.want {
				t.Errorf("ParseDecimalMicro(%q) = %d, want %d", c.in, got, c.want)
			}
			continue
		}
		if err == nil {
			t.Errorf("ParseDecimalMicro(%q) = %d, want an error", c.in, got)
		}
	}

	// The classic float trap: 0.29*1e6 in float64 is 289999.99999999994.
	if got, _ := ParseDecimalMicro("0.29"); got != 290_000 {
		t.Fatalf("0.29 parsed to %d, want 290000", got)
	}
}

// TestFormatRoundTrip asserts the formatter the provider sees is exact.
func TestFormatRoundTrip(t *testing.T) {
	if got := FormatFiatUSD(1_500_000); got != "1.50" {
		t.Fatalf("FormatFiatUSD(1500000) = %q, want 1.50", got)
	}
	if got := FormatFiatUSD(50_000); got != "0.05" {
		t.Fatalf("FormatFiatUSD(50000) = %q, want 0.05", got)
	}
	for _, micro := range []uint64{1, 10, 50_000, 1_500_000, 20_000_000, 4_388_000} {
		s := FormatDecimalUSD(micro)
		back, err := ParseDecimalMicro(s)
		if err != nil {
			t.Fatalf("round trip %d via %q: %v", micro, s, err)
		}
		if back != micro {
			t.Fatalf("round trip %d → %q → %d", micro, s, back)
		}
	}
}
