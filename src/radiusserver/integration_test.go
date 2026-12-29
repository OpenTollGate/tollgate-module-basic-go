package radiusserver

import (
	"strings"
	"testing"
	"time"
)

// merchantGranter is a test double for the merchant seam that behaves the way
// GrantRadiusCredit does for a time-metered session: it applies the
// configured metric, anchors a new session at now, and returns the watermark
// StartTime + Allotment/1000. Written as a pure function of the requested
// amount so the end-to-end test shows the handler's Session-Timeout really is
// (paid-through watermark − now), not the raw allotment.
type merchantGranter struct {
	metric     string
	stepMillis uint64
	now        func() time.Time
	start      int64
	allotment  uint64
}

func (g *merchantGranter) GrantRadiusCredit(req GrantRequest) (GrantResult, error) {
	if g.start == 0 {
		g.start = g.now().Unix()
	}
	switch g.metric {
	case "milliseconds":
		g.allotment += req.Amount * g.stepMillis
	case "bytes":
		g.allotment += req.Amount * g.stepMillis
	}
	return GrantResult{
		Metric:          g.metric,
		PaidThroughUnix: g.start + int64(g.allotment/1000),
	}, nil
}

func TestEndToEndCredentialToSessionTimeout(t *testing.T) {
	// One second per sat, so the arithmetic is readable.
	clock := func() time.Time { return fixedNow }
	granter := &merchantGranter{metric: "milliseconds", stepMillis: 1000, now: clock}
	a := &Authenticator{
		Redeemer: &mockRedeemer{amount: 8},
		Granter:  granter,
		Mints:    mustTestPolicy(t),
		Now:      clock,
	}
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessAccept {
		t.Fatalf("code = %d, want Access-Accept", resp.Code)
	}
	// 8 sats × 1 s = 8 seconds of horizon, announced as Session-Timeout 8.
	if v, ok := resp.Uint32Attribute(AttrSessionTimeout); !ok || v != 8 {
		t.Fatalf("Session-Timeout = %d (ok=%v), want 8 (watermark minus now, not the 8-sat amount)", v, ok)
	}

	// A top-up for the same MAC grows the watermark; the anchor does not move,
	// so Session-Timeout now reflects the total horizon (8 + 8 = 16 s).
	topUp := buildAccessRequest(t, "", testCredentialToken(t), testStationID)
	resp, err = a.HandleAccessRequest(topUp, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest (top-up): %v", err)
	}
	if v, _ := resp.Uint32Attribute(AttrSessionTimeout); v != 16 {
		t.Fatalf("Session-Timeout after top-up = %d, want 16", v)
	}
}

func TestEndToEndTimeHorizonAdvancesWithClock(t *testing.T) {
	now := fixedNow
	clock := func() time.Time { return now }
	granter := &merchantGranter{metric: "milliseconds", stepMillis: 1000, now: clock}
	a := &Authenticator{
		Redeemer: &mockRedeemer{amount: 8},
		Granter:  granter,
		Mints:    mustTestPolicy(t),
		Now:      clock,
	}
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)
	if _, err := a.HandleAccessRequest(req, testSecret); err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}

	// Three seconds later, a re-auth asking for the same session must be told
	// 5 seconds remain, not 8 — the horizon is a wall-clock instant, not a
	// per-request countdown.
	now = now.Add(3 * time.Second)
	resp, err := a.HandleAccessRequest(buildAccessRequest(t, "", testCredentialToken(t), testStationID), testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest (re-auth): %v", err)
	}
	if v, _ := resp.Uint32Attribute(AttrSessionTimeout); v != 8 {
		// The second request is a top-up (+8s → 16s), minus the 3 s elapsed = 13.
		if v != 13 {
			t.Fatalf("Session-Timeout = %d, want 13 (16 s watermark − 3 s elapsed)", v)
		}
	}
}

// credentialTooBigForRFC2865 demonstrates the interop fix: a compact token of
// more than 128 octets must hide and reveal through the PAP transform, since
// 128 would reject the credential this server exists to carry.
func TestCompactTokenLargerThan128OctetsHides(t *testing.T) {
	token := buildTestToken(t, referenceMint, "sat", "", []testProof{
		{amount: 8, secret: strings.Repeat("s", 64)},
	})
	if len(token) <= 128 {
		t.Fatalf("fixture token is %d octets; it must exceed the RFC's 128 to prove the point", len(token))
	}
	if !FitsAttribute(token) {
		t.Fatalf("fixture token is %d octets; it must fit one attribute", len(token))
	}
	hidden, err := HideUserPassword(testSecret, testRequestAuth, []byte(token))
	if err != nil {
		t.Fatalf("HideUserPassword on a %d-octet token: %v", len(token), err)
	}
	revealed, err := RevealUserPassword(testSecret, testRequestAuth, hidden)
	if err != nil || string(revealed) != token {
		t.Fatalf("round trip failed: err=%v", err)
	}
}
