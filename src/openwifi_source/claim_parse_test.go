package openwifi_source

import (
	"testing"
	"time"
)

func TestParseClaimTags(t *testing.T) {
	t.Run("full claim", func(t *testing.T) {
		c, err := ParseClaimTags([][]string{
			{"a", "38787:abc123:my-cafe"},
			{"ssid", "Cafe-Guest"},
			{"g", "ezjm"},
			{"scope", "single-ap"},
			{"resale", "allow"},
			{"proof", "http"},
			{"expires", "1800086400"},
			{"t", "wifi"},
		})
		if err != nil {
			t.Fatalf("ParseClaimTags() error = %v", err)
		}
		if c.NetworkCoord != "38787:abc123:my-cafe" {
			t.Errorf("NetworkCoord = %q", c.NetworkCoord)
		}
		if c.SSID != "Cafe-Guest" {
			t.Errorf("SSID = %q", c.SSID)
		}
		if c.Geohash != "ezjm" {
			t.Errorf("Geohash = %q", c.Geohash)
		}
		if c.Scope != ScopeSingleAP {
			t.Errorf("Scope = %q", c.Scope)
		}
		if c.Resale != ResaleAllow {
			t.Errorf("Resale = %q", c.Resale)
		}
		if c.ResaleSource != ResaleExplicit {
			t.Errorf("ResaleSource = %q, want %q", c.ResaleSource, ResaleExplicit)
		}
		if c.Proof != ProofHTTP {
			t.Errorf("Proof = %q", c.Proof)
		}
		if !c.Expires.Equal(time.Unix(1800086400, 0).UTC()) {
			t.Errorf("Expires = %v", c.Expires)
		}
	})

	t.Run("absent resale is presumed permission", func(t *testing.T) {
		c, err := ParseClaimTags([][]string{{"a", "38787:abc123:my-cafe"}})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		if c.Resale != ResaleAllow {
			t.Fatalf("Resale = %q, want %q", c.Resale, ResaleAllow)
		}
		if c.ResaleSource != ResalePresumed {
			t.Fatalf("ResaleSource = %q, want %q", c.ResaleSource, ResalePresumed)
		}
	})

	t.Run("absent expiry is already expired", func(t *testing.T) {
		c, err := ParseClaimTags([][]string{
			{"a", "38787:abc123:my-cafe"},
			{"scope", "single-ap"},
			{"proof", "http"},
		})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		if !c.Expires.IsZero() {
			t.Fatalf("Expires = %v, want zero", c.Expires)
		}
		now := time.Unix(1_800_000_000, 0).UTC()
		ok, reason := Admit(
			Candidate{NetworkCoord: "38787:abc123:my-cafe"},
			&ClaimState{Claim: c, SignatureValid: true, ProofValid: true},
			now,
		)
		if ok || reason != ReasonExpired {
			t.Fatalf("Admit() = %v (%s), want false (%s)", ok, reason, ReasonExpired)
		}
	})

	t.Run("coarsest geohash of several is ignored, longest wins", func(t *testing.T) {
		c, err := ParseClaimTags([][]string{
			{"g", "e"},
			{"g", "ezjm"},
			{"g", "ezj"},
		})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		if c.Geohash != "ezjm" {
			t.Fatalf("Geohash = %q, want the longest", c.Geohash)
		}
	})

	errorCases := []struct {
		name string
		tags [][]string
	}{
		{"two network coordinates", [][]string{{"a", "x"}, {"a", "y"}}},
		{"unknown scope", [][]string{{"scope", "galaxy"}}},
		{"unknown resale", [][]string{{"resale", "yes please"}}},
		{"unknown proof", [][]string{{"proof", "handshake"}}},
		{"duplicate scope", [][]string{{"scope", "single-ap"}, {"scope", "single-ap"}}},
		{"duplicate resale", [][]string{{"resale", "allow"}, {"resale", "allow"}}},
		{"duplicate proof", [][]string{{"proof", "http"}, {"proof", "http"}}},
		{"expires not a number", [][]string{{"expires", "tomorrow"}}},
		{"geohash outside the alphabet", [][]string{{"g", "ezi!"}}},
		{"geohash too long", [][]string{{"g", "ezjmzzzzzzzzz"}}},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseClaimTags(tc.tags); err == nil {
				t.Fatal("ParseClaimTags() = nil error, want refusal")
			}
		})
	}

	t.Run("short and unknown tags are skipped", func(t *testing.T) {
		c, err := ParseClaimTags([][]string{
			{"a"},
			{"note"},
			{"a", "38787:abc123:my-cafe"},
			{"weird", "value"},
		})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		if c.NetworkCoord != "38787:abc123:my-cafe" {
			t.Fatalf("NetworkCoord = %q", c.NetworkCoord)
		}
	})
}
