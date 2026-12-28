package providercredit

import (
	"math"
	"strconv"
	"strings"
)

const (
	// MicroUSDPerUSD is the fixed-point scale for every amount in this package.
	MicroUSDPerUSD uint64 = 1_000_000
	// BytesPerMB is the decimal megabyte the router's pricing already uses.
	BytesPerMB uint64 = 1_000_000
)

// MB converts an amount of money into whole megabytes at the configured price.
// It floors, and refuses a credit that buys nothing.
func MB(amountMicroUSD, pricePerMBMicroUSD uint64) (uint64, error) {
	if pricePerMBMicroUSD == 0 {
		return 0, ErrPriceZero
	}
	mb := amountMicroUSD / pricePerMBMicroUSD
	if mb == 0 {
		return 0, ErrCreditBelowOneMB
	}
	return mb, nil
}

// Bytes converts whole megabytes into decimal bytes, refusing to wrap.
func Bytes(mb uint64) (uint64, error) {
	if mb > math.MaxUint64/BytesPerMB {
		return 0, ErrAmountOverflow
	}
	return mb * BytesPerMB, nil
}

// AllotmentBytes is MB then Bytes: the byte allotment one payment buys.
func AllotmentBytes(amountMicroUSD, pricePerMBMicroUSD uint64) (uint64, error) {
	mb, err := MB(amountMicroUSD, pricePerMBMicroUSD)
	if err != nil {
		return 0, err
	}
	return Bytes(mb)
}

// ParseDecimalMicro converts a decimal USD string (the provider returns
// balances and fiat order amounts this way) into micro-USD by flooring at the
// sixth decimal place. It never goes through float64: a binary float cannot
// represent a decimal cent exactly, and this value decides whether a customer
// gets access.
func ParseDecimalMicro(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, ErrAmountFormat
	}
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, ErrAmountFormat
	}
	whole, frac, _ := strings.Cut(s, ".")
	if strings.Contains(frac, ".") {
		return 0, ErrAmountFormat
	}
	if whole == "" && frac == "" {
		return 0, ErrAmountFormat
	}
	if whole == "" {
		whole = "0"
	}
	if len(frac) > 6 {
		// Floor: digits past the sixth are dropped, never rounded up.
		frac = frac[:6]
	}
	intPart, err := parseDigits(whole)
	if err != nil {
		return 0, err
	}
	fracPart, err := parseDigits(frac)
	if err != nil {
		return 0, err
	}
	fracPart *= pow10(6 - len(frac))
	if intPart > (math.MaxUint64-fracPart)/MicroUSDPerUSD {
		return 0, ErrAmountFormat
	}
	return intPart*MicroUSDPerUSD + fracPart, nil
}

func parseDigits(s string) (uint64, error) {
	if s == "" {
		return 0, nil
	}
	if len(s) > 19 {
		return 0, ErrAmountFormat
	}
	var v uint64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, ErrAmountFormat
		}
		d := uint64(r - '0')
		if v > (math.MaxUint64-d)/10 {
			return 0, ErrAmountFormat
		}
		v = v*10 + d
	}
	return v, nil
}

func pow10(n int) uint64 {
	v := uint64(1)
	for i := 0; i < n; i++ {
		v *= 10
	}
	return v
}

// FormatDecimalUSD renders micro-USD as a plain decimal string with all six
// places ("1.500000"). It is the inverse of ParseDecimalMicro.
func FormatDecimalUSD(micro uint64) string {
	whole := micro / MicroUSDPerUSD
	frac := micro % MicroUSDPerUSD
	var b strings.Builder
	b.WriteString(strconv.FormatUint(whole, 10))
	b.WriteByte('.')
	f := strconv.FormatUint(frac, 10)
	for i := len(f); i < 6; i++ {
		b.WriteByte('0')
	}
	b.WriteString(f)
	return b.String()
}

// FormatFiatUSD renders micro-USD for the provider's form field: at least two
// decimal places, more only when they carry value. "1.500000" becomes "1.50"
// and "1.234567" stays exact.
func FormatFiatUSD(micro uint64) string {
	s := FormatDecimalUSD(micro)
	for len(s) > 4 && strings.HasSuffix(s, "0") {
		s = s[:len(s)-1]
	}
	return s
}
