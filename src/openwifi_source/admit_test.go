package openwifi_source

import (
	"testing"
	"time"
)

func validClaim(now time.Time) ClaimState {
	return ClaimState{
		Claim: Claim{
			NetworkCoord: "38787:abc123:my-cafe",
			SSID:         "Cafe-Guest",
			Geohash:      "ezjm",
			Scope:        ScopeSingleAP,
			Resale:       ResaleAllow,
			ResaleSource: ResaleExplicit,
			Proof:        ProofHTTP,
			Expires:      now.Add(24 * time.Hour),
		},
		SignatureValid: true,
		ProofValid:     true,
	}
}

func candidate() Candidate {
	return Candidate{
		SSID:         "Cafe-Guest",
		BSSID:        "aa:bb:cc:dd:ee:ff",
		NetworkCoord: "38787:abc123:my-cafe",
	}
}

func TestAdmit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	tests := []struct {
		name   string
		cand   Candidate
		state  *ClaimState
		want   bool
		reason Reason
	}{
		{
			name:   "open network needs no claim",
			cand:   Candidate{SSID: "Cafe", Open: true},
			want:   true,
			reason: ReasonOpen,
		},
		{
			name:   "password protected with no claim",
			cand:   candidate(),
			state:  nil,
			want:   false,
			reason: ReasonNoClaim,
		},
		{
			name:   "valid claim permits resale",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); return &s }(),
			want:   true,
			reason: ReasonClaimAllowed,
		},
		{
			name:   "unverified signature refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.SignatureValid = false; return &s }(),
			want:   false,
			reason: ReasonSignatureInvalid,
		},
		{
			name:   "unproven control refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.ProofValid = false; return &s }(),
			want:   false,
			reason: ReasonUnproven,
		},
		{
			name:   "claim for a different network refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.NetworkCoord = "38787:abc123:other"; return &s }(),
			want:   false,
			reason: ReasonMismatch,
		},
		{
			name:   "candidate with no coordinate cannot be blessed",
			cand:   Candidate{SSID: "Cafe-Guest"},
			state:  func() *ClaimState { s := validClaim(now); return &s }(),
			want:   false,
			reason: ReasonMismatch,
		},
		{
			name:   "venue scope is refused pending a containment rule",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.Scope = ScopeVenue; return &s }(),
			want:   false,
			reason: ReasonScopeUnsupported,
		},
		{
			name:   "unknown scope is refused",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.Scope = "everything"; return &s }(),
			want:   false,
			reason: ReasonScopeUnsupported,
		},
		{
			name:   "expired consent refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.Expires = now.Add(-time.Second); return &s }(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "consent expiring exactly now refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.Expires = now; return &s }(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "claim with no expiry refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.Expires = time.Time{}; return &s }(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "explicit deny refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.Resale = ResaleDeny; return &s }(),
			want:   false,
			reason: ReasonResaleDenied,
		},
		{
			name:   "unknown proof method refuses",
			cand:   candidate(),
			state:  func() *ClaimState { s := validClaim(now); s.Claim.Proof = "vibes"; return &s }(),
			want:   false,
			reason: ReasonUnknownProof,
		},
		{
			name:   "zero value claim never admits",
			cand:   candidate(),
			state:  &ClaimState{SignatureValid: true, ProofValid: true},
			want:   false,
			reason: ReasonMismatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := Admit(tt.cand, tt.state, now)
			if got != tt.want {
				t.Fatalf("Admit() = %v (%s), want %v (%s)", got, reason, tt.want, tt.reason)
			}
			if reason != tt.reason {
				t.Fatalf("Admit() reason = %s, want %s", reason, tt.reason)
			}
		})
	}
}

// TestResaleDefaultsToPermitted pins the decision that an unstated resale
// policy is permission. It is named for the policy on purpose: flipping the
// default back must fail a test that says what was decided, not merely change
// an expected value somewhere.
func TestResaleDefaultsToPermitted(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	claim, err := ParseClaimTags([][]string{
		{"a", "38787:abc123:my-cafe"},
		{"scope", "single-ap"},
		{"proof", "http"},
		{"expires", "1800086400"},
	})
	if err != nil {
		t.Fatalf("ParseClaimTags() error = %v", err)
	}
	if claim.Resale != ResaleAllow {
		t.Fatalf("Resale = %q, want %q", claim.Resale, ResaleAllow)
	}
	if claim.ResaleSource != ResalePresumed {
		t.Fatalf("ResaleSource = %q, want %q", claim.ResaleSource, ResalePresumed)
	}

	ok, reason := Admit(candidate(), &ClaimState{
		Claim:          claim,
		SignatureValid: true,
		ProofValid:     true,
	}, now)
	if !ok || reason != ReasonClaimAllowed {
		t.Fatalf("Admit() = %v (%s), want true (%s)", ok, reason, ReasonClaimAllowed)
	}

	// An explicit deny still wins over the permissive default.
	denied := claim
	denied.Resale = ResaleDeny
	denied.ResaleSource = ResaleExplicit
	ok, reason = Admit(candidate(), &ClaimState{
		Claim:          denied,
		SignatureValid: true,
		ProofValid:     true,
	}, now)
	if ok || reason != ReasonResaleDenied {
		t.Fatalf("Admit() = %v (%s), want false (%s)", ok, reason, ReasonResaleDenied)
	}

	// The rule is deny-by-exception, not equality with "allow": a structurally
	// valid claim whose policy was never set also permits. This is the case
	// that distinguishes the policy from a `== ResaleAllow` check, so it is
	// what keeps the mutation honest.
	unset := validClaim(now)
	unset.Claim.Resale = ""
	unset.Claim.ResaleSource = ""
	ok, reason = Admit(candidate(), &unset, now)
	if !ok || reason != ReasonClaimAllowed {
		t.Fatalf("Admit() with unset resale = %v (%s), want true (%s)", ok, reason, ReasonClaimAllowed)
	}
}

func TestAdmitIsDeterministicOnCheckOrder(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	// Everything is wrong at once: the failure the operator is told about must
	// be the first check, not whichever the map happened to visit.
	s := validClaim(now)
	s.SignatureValid = false
	s.Claim.Resale = ResaleDeny
	s.Claim.Expires = now.Add(-time.Hour)
	s.Claim.Scope = ScopeVenue

	_, reason := Admit(candidate(), &s, now)
	if reason != ReasonSignatureInvalid {
		t.Fatalf("reason = %s, want %s", reason, ReasonSignatureInvalid)
	}
}

func TestAdmitDeclared(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	record := func() ConsentRecord {
		return ConsentRecord{
			SSID:         "Cafe-Guest",
			PubKey:       "abc123",
			Expires:      now.Add(24 * time.Hour),
			Resale:       ResaleAllow,
			ResaleSource: ResaleExplicit,
		}
	}

	tests := []struct {
		name   string
		cand   Candidate
		rec    ConsentRecord
		want   bool
		reason Reason
	}{
		{
			name:   "declared venue permits resale",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    record(),
			want:   true,
			reason: ReasonConsentAllowed,
		},
		{
			name:   "presumed permission is enough",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := record(); r.ResaleSource = ResalePresumed; return r }(),
			want:   true,
			reason: ReasonConsentAllowed,
		},
		{
			name:   "open network needs no record",
			cand:   Candidate{SSID: "Cafe", Open: true},
			rec:    ConsentRecord{},
			want:   true,
			reason: ReasonOpen,
		},
		{
			name:   "record for another SSID refuses",
			cand:   Candidate{SSID: "Other-Net"},
			rec:    record(),
			want:   false,
			reason: ReasonConsentMismatch,
		},
		{
			name:   "record with no SSID refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := record(); r.SSID = ""; return r }(),
			want:   false,
			reason: ReasonConsentMismatch,
		},
		{
			name:   "expired record refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := record(); r.Expires = now.Add(-time.Minute); return r }(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "record with no expiry refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := record(); r.Expires = time.Time{}; return r }(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "explicit deny refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := record(); r.Resale = ResaleDeny; return r }(),
			want:   false,
			reason: ReasonResaleDenied,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := AdmitDeclared(tt.cand, tt.rec, now)
			if got != tt.want {
				t.Fatalf("AdmitDeclared() = %v (%s), want %v (%s)", got, reason, tt.want, tt.reason)
			}
			if reason != tt.reason {
				t.Fatalf("AdmitDeclared() reason = %s, want %s", reason, tt.reason)
			}
		})
	}
}

func TestParseConsentRecord(t *testing.T) {
	t.Run("full record", func(t *testing.T) {
		rec, err := ParseConsentRecord([]byte(`{
			"ssid": "Cafe-Guest",
			"pubkey": "abc123",
			"expires": 1800086400,
			"resale": "allow"
		}`))
		if err != nil {
			t.Fatalf("ParseConsentRecord() error = %v", err)
		}
		if rec.SSID != "Cafe-Guest" || rec.PubKey != "abc123" {
			t.Fatalf("record = %+v", rec)
		}
		if !rec.Expires.Equal(time.Unix(1800086400, 0).UTC()) {
			t.Fatalf("Expires = %v", rec.Expires)
		}
		if rec.Resale != ResaleAllow || rec.ResaleSource != ResaleExplicit {
			t.Fatalf("resale = %q/%q", rec.Resale, rec.ResaleSource)
		}
	})

	t.Run("absent resale is presumed permission", func(t *testing.T) {
		rec, err := ParseConsentRecord([]byte(`{"ssid":"Cafe-Guest","expires":1800086400}`))
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		if rec.Resale != ResaleAllow || rec.ResaleSource != ResalePresumed {
			t.Fatalf("resale = %q/%q, want allow/presumed", rec.Resale, rec.ResaleSource)
		}
	})

	t.Run("absent expiry grants nothing", func(t *testing.T) {
		rec, err := ParseConsentRecord([]byte(`{"ssid":"Cafe-Guest"}`))
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		if !rec.Expires.IsZero() {
			t.Fatalf("Expires = %v, want zero", rec.Expires)
		}
		now := time.Unix(1_800_000_000, 0).UTC()
		ok, reason := AdmitDeclared(Candidate{SSID: "Cafe-Guest"}, rec, now)
		if ok || reason != ReasonExpired {
			t.Fatalf("AdmitDeclared() = %v (%s), want false (%s)", ok, reason, ReasonExpired)
		}
	})

	errorCases := []struct {
		name string
		data string
	}{
		{"not json", `{"ssid":`},
		{"missing ssid", `{"expires":1800086400}`},
		{"blank ssid", `{"ssid":"   "}`},
		{"unknown resale", `{"ssid":"Cafe","resale":"yes please"}`},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseConsentRecord([]byte(tc.data)); err == nil {
				t.Fatal("ParseConsentRecord() = nil error, want refusal")
			}
		})
	}
}
