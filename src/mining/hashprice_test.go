package mining

import (
	"math"
	"testing"
)

func TestHashpriceZeroDifficulty(t *testing.T) {
	for _, nbits := range []uint32{0, 0x17000000} {
		if got := HashpriceFromNbits(nbits); got != 0 {
			t.Errorf("HashpriceFromNbits(%#x) = %g, want zero", nbits, got)
		}
	}
}

func TestHashpriceMainnetDailyReference(t *testing.T) {
	// Independently decoded compact target: D = 65535 * 2^48 / 127138.
	// 1 GH/s performs 86400e9 hashes/day; a block requires D*2^32
	// hashes and earns 312500000 sats. No network-hashrate helper is used.
	const want = 0.04332775456483871
	got := HashpriceFromNbits(0x1701f0a2)
	if math.Abs(got/want-1) > 1e-12 {
		t.Fatalf("daily hashprice = %.16g, want %.16g", got, want)
	}
}
