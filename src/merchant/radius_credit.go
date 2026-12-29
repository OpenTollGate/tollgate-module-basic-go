package merchant

import "fmt"

// RadiusGrantResult is what the RADIUS responder needs after a grant: the
// session itself, and the paid-through watermark the Access-Accept's
// Session-Timeout is derived from. The watermark is returned alongside the
// session so the responder never re-derives it from the raw allotment —
// that derivation has exactly one home (sessionPaidThroughUnix), shared with
// the gate timer, which is what keeps a top-up moving both horizons together.
type RadiusGrantResult struct {
	Session         *CustomerSession
	PaidThroughUnix int64
}

// GrantRadiusCredit is the merchant-side half of the opt-in RADIUS server
// (plan items A1/B3): the third caller of the grant seam, after the portal
// purchase and the mining share. The RADIUS layer has already redeemed the
// token and knows its amount, unit, mint and the Calling-Station-Id MAC; it
// contributes exactly that and nothing else.
//
// Deliberately NOT done here, because the seam already owns it:
//   - pricing (calculateAllotmentForUnit: mint allowlist, unit match,
//     minimum steps, configured metric),
//   - session bookkeeping and gate opening (grantSessionAccess), and
//   - the owed-grant journal (#403) when the gate half fails after the money
//     moved. A RADIUS Access-Accept for a session that does not exist is the
//     radius-path version of a silent lost payment, so the failure is
//     returned to the caller AND recorded for retry, never swallowed.
//
// reference is the token fingerprint the owed-grant journal keys on; it must
// never be the token itself.
func (m *Merchant) GrantRadiusCredit(macAddress, mintURL, tokenUnit, reference string, tokenAmount uint64) (*RadiusGrantResult, error) {
	if m == nil || m.config == nil {
		return nil, fmt.Errorf("merchant not initialized")
	}

	allotment, err := m.calculateAllotmentForUnit(tokenAmount, tokenUnit, mintURL)
	if err != nil {
		// Nothing was granted and nothing is owed: the refusal happened
		// before any session or gate state changed.
		return nil, fmt.Errorf("radius credit pricing: %w", err)
	}

	session, err := m.grantSessionAccess(macAddress, allotment)
	if err != nil {
		m.recordOwedGrant(reference, macAddress, mintURL, tokenAmount, allotment)
		return nil, fmt.Errorf("radius session grant: %w", err)
	}

	return &RadiusGrantResult{
		Session:         session,
		PaidThroughUnix: sessionPaidThroughUnix(session),
	}, nil
}
