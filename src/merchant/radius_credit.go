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

// RedeemRadiusToken redeems a Cashu token for the opt-in RADIUS responder
// (plan item B5) and returns the amount received. It is the RADIUS-path
// counterpart of the portal's PurchaseSession receive: the same wallet, the
// same replay source of truth (the wallet's spent-token rejection), and the
// same #639 in-flight guard, so two concurrent Access-Requests carrying one
// note cannot both reach the mint before either swap settles.
//
// It grants nothing. Granting is GrantRadiusCredit's job, and the RADIUS
// handler calls that only after this returns an amount — so a failed decode
// or a spent note moves no money and opens no gate.
//
// The token itself is never logged; the in-flight guard keys on the same
// salted fingerprint reference the portal path uses.
func (m *Merchant) RedeemRadiusToken(cashuToken string) (uint64, error) {
	if m == nil || m.tollwallet == nil {
		return 0, fmt.Errorf("radius redeem: wallet not initialized")
	}
	parsedToken, err := m.tollwallet.DecodeToken(cashuToken)
	if err != nil {
		return 0, fmt.Errorf("radius redeem: decode token: %w", err)
	}
	defer parsedToken.Close()

	reference := receiveReference(parsedToken)
	if !m.beginReceive(reference) {
		return 0, fmt.Errorf("radius redeem: this note is already being redeemed")
	}
	defer m.endReceive(reference)

	amount, err := m.tollwallet.Receive(parsedToken)
	if err != nil {
		return 0, fmt.Errorf("radius redeem: %w", err)
	}
	return amount, nil
}
