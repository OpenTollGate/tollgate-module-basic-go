package openwifi_source

import (
	"testing"
	"time"
)

func tunneled() Transport {
	return Transport{Tunneled: true, Verified: true, BondMember: true}
}

func validRecord(now time.Time) ConsentRecord {
	return ConsentRecord{
		SSID:         "Cafe-Guest",
		PubKey:       "abc123",
		Expires:      now.Add(24 * time.Hour),
		Resale:       ResaleAllow,
		ResaleSource: ResaleExplicit,
	}
}

func TestAdmitDeclared(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	tests := []struct {
		name   string
		cand   Candidate
		rec    ConsentRecord
		tr     Transport
		want   bool
		reason Reason
	}{
		{
			name:   "tunneled venue with consent is admitted",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    validRecord(now),
			tr:     tunneled(),
			want:   true,
			reason: ReasonConsentAllowed,
		},
		{
			name:   "presumed permission is enough",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := validRecord(now); r.ResaleSource = ResalePresumed; return r }(),
			tr:     tunneled(),
			want:   true,
			reason: ReasonConsentAllowed,
		},
		{
			name:   "tunneled open network needs no record",
			cand:   Candidate{SSID: "Cafe", Open: true},
			rec:    ConsentRecord{},
			tr:     tunneled(),
			want:   true,
			reason: ReasonOpen,
		},
		{
			name:   "open network without a tunnel is refused",
			cand:   Candidate{SSID: "Cafe", Open: true},
			rec:    ConsentRecord{},
			tr:     Transport{},
			want:   false,
			reason: ReasonNoTunnel,
		},
		{
			name:   "open network with an unverified tunnel is refused",
			cand:   Candidate{SSID: "Cafe", Open: true},
			rec:    ConsentRecord{},
			tr:     Transport{Tunneled: true},
			want:   false,
			reason: ReasonTunnelUnverified,
		},
		{
			name:   "consent without a tunnel reports the tunnel, not the consent",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    validRecord(now),
			tr:     Transport{},
			want:   false,
			reason: ReasonNoTunnel,
		},
		{
			name:   "consent with an unverified tunnel is refused",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    validRecord(now),
			tr:     Transport{Tunneled: true},
			want:   false,
			reason: ReasonTunnelUnverified,
		},
		{
			name:   "single-link router with no bond is still admitted",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    validRecord(now),
			tr:     Transport{Tunneled: true, Verified: true, BondMember: false},
			want:   true,
			reason: ReasonConsentAllowed,
		},
		{
			name:   "record for another SSID refuses",
			cand:   Candidate{SSID: "Other-Net"},
			rec:    validRecord(now),
			tr:     tunneled(),
			want:   false,
			reason: ReasonConsentMismatch,
		},
		{
			name:   "no record and not open refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := validRecord(now); r.SSID = ""; return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonNoConsent,
		},
		{
			name: "a record governs an open network and can deny it",
			cand: Candidate{SSID: "Cafe-Guest", Open: true},
			rec: func() ConsentRecord {
				r := validRecord(now)
				r.Resale = ResaleDeny
				r.ResaleSource = ResaleExplicit
				return r
			}(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonResaleDenied,
		},
		{
			name:   "a record for another network does not bless an open one",
			cand:   Candidate{SSID: "Cafe-Guest", Open: true},
			rec:    func() ConsentRecord { r := validRecord(now); r.SSID = "Other"; return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonConsentMismatch,
		},
		{
			name:   "an expired record does not admit an open network",
			cand:   Candidate{SSID: "Cafe-Guest", Open: true},
			rec:    func() ConsentRecord { r := validRecord(now); r.Expires = now.Add(-time.Hour); return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "expired record refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := validRecord(now); r.Expires = now.Add(-time.Minute); return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "record expiring exactly now refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := validRecord(now); r.Expires = now; return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "record with no expiry refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := validRecord(now); r.Expires = time.Time{}; return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonExpired,
		},
		{
			name:   "explicit deny refuses",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := validRecord(now); r.Resale = ResaleDeny; return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonResaleDenied,
		},
		{
			name:   "unknown resale string refuses rather than admitting",
			cand:   Candidate{SSID: "Cafe-Guest"},
			rec:    func() ConsentRecord { r := validRecord(now); r.Resale = "maybe"; return r }(),
			tr:     tunneled(),
			want:   false,
			reason: ReasonResaleDenied,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := AdmitDeclared(tt.cand, tt.rec, tt.tr, now)
			if got != tt.want {
				t.Fatalf("AdmitDeclared() = %v (%s), want %v (%s)", got, reason, tt.want, tt.reason)
			}
			if reason != tt.reason {
				t.Fatalf("AdmitDeclared() reason = %s, want %s", reason, tt.reason)
			}
		})
	}
}

// TestTunnelPrecedesEveryOtherCheck pins the ordering. A fully valid consent
// record with no tunnel must report the tunnel: the link is unusable before
// consent is even interesting, and an operator debugging a rejected upstream
// should be told the transport is the problem.
func TestTunnelPrecedesEveryOtherCheck(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	rec := validRecord(now)
	cand := Candidate{SSID: "Cafe-Guest"}

	// Everything else is wrong too: wrong SSID, expired, denied. The tunnel is
	// still the answer.
	rec.SSID = "Different"
	rec.Expires = now.Add(-time.Hour)
	rec.Resale = ResaleDeny

	for _, tr := range []Transport{
		{},
		{Tunneled: true},
	} {
		got, reason := AdmitDeclared(cand, rec, tr, now)
		if got {
			t.Fatalf("AdmitDeclared(%+v) admitted a link with no verified tunnel", tr)
		}
		if reason != ReasonNoTunnel && reason != ReasonTunnelUnverified {
			t.Fatalf("AdmitDeclared(%+v) reason = %s, want a tunnel reason", tr, reason)
		}
	}
}

// TestZeroTransportRefuses is the zero-value safety net: a caller that forgets
// to populate Transport must not be silently trusted.
func TestZeroTransportRefuses(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	ok, reason := AdmitDeclared(Candidate{SSID: "Cafe-Guest"}, validRecord(now), Transport{}, now)
	if ok || reason != ReasonNoTunnel {
		t.Fatalf("AdmitDeclared() with zero Transport = %v (%s), want false (%s)", ok, reason, ReasonNoTunnel)
	}
}

// TestResaleDefaultsToPermitted pins the decision that an unstated resale
// policy is permission. It is named for the policy on purpose: flipping the
// default back must fail a test that says what was decided.
func TestResaleDefaultsToPermitted(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	rec, err := ParseConsentRecord([]byte(`{"ssid":"Cafe-Guest","expires":1800086400}`))
	if err != nil {
		t.Fatalf("ParseConsentRecord() error = %v", err)
	}
	if rec.Resale != ResaleAllow {
		t.Fatalf("Resale = %q, want %q", rec.Resale, ResaleAllow)
	}
	if rec.ResaleSource != ResalePresumed {
		t.Fatalf("ResaleSource = %q, want %q", rec.ResaleSource, ResalePresumed)
	}

	if ok, reason := AdmitDeclared(Candidate{SSID: "Cafe-Guest"}, rec, tunneled(), now); !ok || reason != ReasonConsentAllowed {
		t.Fatalf("AdmitDeclared() = %v (%s), want true (%s)", ok, reason, ReasonConsentAllowed)
	}

	// The rule is deny-by-exception, not equality with "allow": a structurally
	// valid record whose policy was never set also permits. This is the case
	// that distinguishes the policy from a `== ResaleAllow` check.
	unset := rec
	unset.Resale = ""
	unset.ResaleSource = ""
	if ok, reason := AdmitDeclared(Candidate{SSID: "Cafe-Guest"}, unset, tunneled(), now); !ok || reason != ReasonConsentAllowed {
		t.Fatalf("AdmitDeclared() with unset resale = %v (%s), want true (%s)", ok, reason, ReasonConsentAllowed)
	}

	// An explicit deny still wins.
	denied := rec
	denied.Resale = ResaleDeny
	denied.ResaleSource = ResaleExplicit
	if ok, reason := AdmitDeclared(Candidate{SSID: "Cafe-Guest"}, denied, tunneled(), now); ok || reason != ReasonResaleDenied {
		t.Fatalf("AdmitDeclared() with deny = %v (%s), want false (%s)", ok, reason, ReasonResaleDenied)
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
		ok, reason := AdmitDeclared(Candidate{SSID: "Cafe-Guest"}, rec, tunneled(), now)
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
