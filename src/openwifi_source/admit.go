// Package openwifi_source decides whether a WiFi network may be used as a
// TollGate upstream.
//
// A tollgate that relays a venue's WiFi is reselling access to someone else's
// network, so authorization cannot come from a credential a stranger published:
// it has to come from the operator of that network. There are two admissible
// routes, and nothing else counts:
//
//  1. A genuinely open network (no credential is involved at all).
//  2. A venue that said yes, in one of two equivalent forms:
//     a. a consent record published at the venue's own HTTPS origin and
//     declared by the operator (AdmitDeclared), or
//     b. a signed owner claim on a map entry (Admit), for venues that
//     advertise consent instead of being asked.
//
// An entry that merely carries a password, however many votes it has, is not
// evidence of authorization and is refused.
//
// Resale policy is deny-by-exception: only an explicit "deny" refuses. A
// consent record or claim that does not mention resale is read as permission,
// because the act of publishing consent is already an affirmative step. The
// parsed ResaleSource records whether that permission was stated or presumed,
// so a caller can log which one it relied on.
//
// The package is pure: it performs no I/O, opens no sockets, and reads no
// relay. Signature validity, consent-record fetching, and proof-of-control are
// supplied by the caller, which is what makes every rule unit-testable and
// keeps a payment daemon from growing a second network stack.
//
// It is not wired into the runtime yet. See docs/openwifi_source.md.
package openwifi_source

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Event kinds. WifiNetworkKind is wifistr's addressable network entry;
// OwnerClaimKind is the proposed owner claim that blesses one.
const (
	WifiNetworkKind uint16 = 38787
	OwnerClaimKind  uint16 = 38788
)

// ResalePolicy is what the venue allows a third party to do with its access.
type ResalePolicy string

const (
	ResaleAllow ResalePolicy = "allow"
	ResaleDeny  ResalePolicy = "deny"
)

// ResaleSource records where a permission came from. Nothing is refused on the
// strength of it; it exists so an operator can see whether they relied on a
// statement the venue made or on the absence of one.
type ResaleSource string

const (
	// ResaleExplicit means the venue wrote "allow".
	ResaleExplicit ResaleSource = "explicit"
	// ResalePresumed means the venue published consent but said nothing about
	// resale, which this package reads as permission.
	ResalePresumed ResaleSource = "presumed"
)

// Scope bounds how far one claim reaches.
type Scope string

const (
	// ScopeSingleAP blesses exactly one access point.
	ScopeSingleAP Scope = "single-ap"
	// ScopeVenue would bless every AP of a venue. Parsed but refused by Admit
	// until a containment rule exists.
	ScopeVenue Scope = "venue"
)

// ProofMethod names how the claim's author demonstrated control of the network.
type ProofMethod string

const (
	ProofHTTP        ProofMethod = "http"
	ProofDNSTXT      ProofMethod = "dns-txt"
	ProofPortalToken ProofMethod = "portal-token"
)

// Claim is a parsed owner claim event (the map route).
type Claim struct {
	// NetworkCoord is the "a" tag naming the network event this claim blesses,
	// in NIP-01 addressable form "38787:<pubkey>:<d>".
	NetworkCoord string
	SSID         string
	// Geohash is the location assertion the claim makes.
	Geohash string
	Scope   Scope
	Resale  ResalePolicy
	// ResaleSource is explicit when the event carried a resale tag, presumed
	// when it did not.
	ResaleSource ResaleSource
	Proof        ProofMethod
	Expires      time.Time
}

// ConsentRecord is a venue's published consent, fetched from its own HTTPS
// origin (the declared route). TLS and the origin are the proof, so there is no
// scope or coordinate to match: the operator named this venue.
type ConsentRecord struct {
	SSID string
	// PubKey optionally binds the record to the key that posted a map entry.
	PubKey       string
	Expires      time.Time
	Resale       ResalePolicy
	ResaleSource ResaleSource
}

// Candidate is the network under consideration, reduced to the fields the
// admission rule needs.
type Candidate struct {
	SSID string
	// BSSID is carried for diagnostics and for a future containment check;
	// admission does not need it today.
	BSSID string
	// Open reports that the network has no credential at all.
	Open bool
	// NetworkCoord is the coordinate of the map entry, in the same form a claim
	// names. Empty for a declared venue, which has no map entry.
	NetworkCoord string
}

// ClaimState is a claim plus the verdicts only the caller can produce. Both
// booleans must be true before the claim has any force.
type ClaimState struct {
	Claim          Claim
	SignatureValid bool
	ProofValid     bool
}

// Reason explains an admission verdict. It is a stable string so it can be
// logged and asserted on.
type Reason string

const (
	ReasonOpen             Reason = "open-network"
	ReasonClaimAllowed     Reason = "owner-claim-allows-resale"
	ReasonConsentAllowed   Reason = "venue-consent-allows-resale"
	ReasonNoClaim          Reason = "no-owner-claim"
	ReasonSignatureInvalid Reason = "owner-claim-signature-invalid"
	ReasonUnproven         Reason = "owner-claim-control-unproven"
	ReasonMismatch         Reason = "owner-claim-does-not-name-this-network"
	ReasonConsentMismatch  Reason = "venue-consent-does-not-name-this-network"
	ReasonScopeUnsupported Reason = "owner-claim-scope-unsupported"
	ReasonExpired          Reason = "consent-expired"
	ReasonResaleDenied     Reason = "owner-denies-resale"
	ReasonUnknownProof     Reason = "owner-claim-proof-method-unknown"
)

// resalePermitted is deny-by-exception: only an explicit deny refuses. An
// unset policy is the absence of a refusal, which is the documented default.
func resalePermitted(p ResalePolicy) bool { return p != ResaleDeny }

// policyAllows is the one place the expiry and resale rules live, so the two
// admission paths cannot drift apart.
func policyAllows(resale ResalePolicy, expires, now time.Time) (bool, Reason) {
	if expires.IsZero() || !now.Before(expires) {
		return false, ReasonExpired
	}
	if !resalePermitted(resale) {
		return false, ReasonResaleDenied
	}
	return true, ""
}

// Admit is the map route: a network discovered in a crowdsourced map may be
// used only when it is open, or when a verified owner claim blesses it and
// permits resale. Check order is fixed and tested, so the same inputs always
// produce the same reason.
func Admit(c Candidate, state *ClaimState, now time.Time) (bool, Reason) {
	if c.Open {
		return true, ReasonOpen
	}
	if state == nil {
		return false, ReasonNoClaim
	}
	claim := state.Claim

	if !state.SignatureValid {
		return false, ReasonSignatureInvalid
	}
	if !state.ProofValid {
		return false, ReasonUnproven
	}
	if c.NetworkCoord == "" || claim.NetworkCoord != c.NetworkCoord {
		return false, ReasonMismatch
	}
	switch claim.Scope {
	case ScopeSingleAP:
		// Admitted below.
	case ScopeVenue:
		// Refused until a containment rule is agreed; one claim must not reach
		// every SSID near the claimed location.
		return false, ReasonScopeUnsupported
	default:
		return false, ReasonScopeUnsupported
	}
	if ok, reason := policyAllows(claim.Resale, claim.Expires, now); !ok {
		return false, reason
	}
	switch claim.Proof {
	case ProofHTTP, ProofDNSTXT, ProofPortalToken:
		// Known method; ProofValid already says it checked out.
	default:
		return false, ReasonUnknownProof
	}

	return true, ReasonClaimAllowed
}

// AdmitDeclared is the declared route: the operator names a venue and its
// consent URL, the caller fetches the record over TLS from the venue's own
// origin, and this decides whether it permits relaying. No map entry, no nostr
// event, and no protocol change are involved.
//
// A record whose SSID does not match the candidate cannot consent for it: a
// venue's file grants that venue's network, not whatever the operator pointed
// the URL at.
func AdmitDeclared(c Candidate, rec ConsentRecord, now time.Time) (bool, Reason) {
	if c.Open {
		return true, ReasonOpen
	}
	if rec.SSID == "" || (c.SSID != "" && rec.SSID != c.SSID) {
		return false, ReasonConsentMismatch
	}
	if ok, reason := policyAllows(rec.Resale, rec.Expires, now); !ok {
		return false, reason
	}
	return true, ReasonConsentAllowed
}

// ParseClaimTags builds a Claim from a kind-38788 event's tags. It refuses
// values it does not understand rather than guessing.
//
// Absent tags take the documented defaults: resale is permitted (and the
// source is recorded as presumed), while a missing expiry leaves the zero time,
// so nothing is admitted by omission of a deadline.
func ParseClaimTags(tags [][]string) (Claim, error) {
	var (
		c          Claim
		geohash    string
		expires    string
		seenResale bool
		seenScope  bool
		seenProof  bool
	)

	for _, tag := range tags {
		if len(tag) < 2 {
			continue
		}
		name, value := tag[0], tag[1]
		switch name {
		case "a":
			if c.NetworkCoord != "" {
				return Claim{}, errors.New("claim: more than one \"a\" tag")
			}
			c.NetworkCoord = strings.TrimSpace(value)
		case "ssid":
			if c.SSID == "" {
				c.SSID = value
			}
		case "g":
			// Several "g" tags may be present at increasing precision; keep the
			// longest, which is the claim's actual location assertion.
			if len(value) > len(geohash) {
				geohash = value
			}
		case "scope":
			if seenScope {
				return Claim{}, errors.New("claim: more than one scope tag")
			}
			seenScope = true
			switch Scope(value) {
			case ScopeSingleAP, ScopeVenue:
				c.Scope = Scope(value)
			default:
				return Claim{}, fmt.Errorf("claim: unknown scope %q", value)
			}
		case "resale":
			if seenResale {
				return Claim{}, errors.New("claim: more than one resale tag")
			}
			seenResale = true
			switch ResalePolicy(value) {
			case ResaleAllow, ResaleDeny:
				c.Resale = ResalePolicy(value)
				c.ResaleSource = ResaleExplicit
			default:
				return Claim{}, fmt.Errorf("claim: unknown resale policy %q", value)
			}
		case "proof":
			if seenProof {
				return Claim{}, errors.New("claim: more than one proof tag")
			}
			seenProof = true
			switch ProofMethod(value) {
			case ProofHTTP, ProofDNSTXT, ProofPortalToken:
				c.Proof = ProofMethod(value)
			default:
				return Claim{}, fmt.Errorf("claim: unknown proof method %q", value)
			}
		case "expires":
			expires = value
		}
	}

	if !seenResale {
		c.Resale = ResaleAllow
		c.ResaleSource = ResalePresumed
	}
	if geohash != "" {
		if err := validateGeohash(geohash); err != nil {
			return Claim{}, err
		}
		c.Geohash = geohash
	}
	if expires != "" {
		secs, err := strconv.ParseInt(strings.TrimSpace(expires), 10, 64)
		if err != nil {
			return Claim{}, fmt.Errorf("claim: expires is not a unix timestamp: %w", err)
		}
		c.Expires = time.Unix(secs, 0).UTC()
	}

	return c, nil
}

// ParseConsentRecord decodes the venue-authored JSON fetched from
// /.well-known/wifistr-claim.json.
//
//	{ "ssid": "Cafe-Guest", "pubkey": "<hex, optional>",
//	  "expires": 1800086400, "resale": "allow" | "deny" }
//
// An absent "resale" is permission with a presumed source. An absent "expires"
// leaves the record expired, so a file that forgets its deadline grants
// nothing.
func ParseConsentRecord(data []byte) (ConsentRecord, error) {
	var wire struct {
		SSID    string `json:"ssid"`
		PubKey  string `json:"pubkey"`
		Expires *int64 `json:"expires"`
		Resale  string `json:"resale"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return ConsentRecord{}, fmt.Errorf("consent record: %w", err)
	}
	if strings.TrimSpace(wire.SSID) == "" {
		return ConsentRecord{}, errors.New("consent record: ssid is required")
	}

	rec := ConsentRecord{
		SSID:   strings.TrimSpace(wire.SSID),
		PubKey: strings.TrimSpace(wire.PubKey),
	}
	switch strings.TrimSpace(wire.Resale) {
	case "":
		rec.Resale = ResaleAllow
		rec.ResaleSource = ResalePresumed
	case string(ResaleAllow):
		rec.Resale = ResaleAllow
		rec.ResaleSource = ResaleExplicit
	case string(ResaleDeny):
		rec.Resale = ResaleDeny
		rec.ResaleSource = ResaleExplicit
	default:
		return ConsentRecord{}, fmt.Errorf("consent record: unknown resale policy %q", wire.Resale)
	}
	if wire.Expires != nil {
		rec.Expires = time.Unix(*wire.Expires, 0).UTC()
	}

	return rec, nil
}

// validateGeohash checks the geohash alphabet and bounds the precision.
func validateGeohash(g string) error {
	if len(g) == 0 || len(g) > 12 {
		return fmt.Errorf("claim: geohash length %d out of range", len(g))
	}
	for _, r := range g {
		if !strings.ContainsRune("0123456789bcdefghjkmnpqrstuvwxyz", r) {
			return fmt.Errorf("claim: invalid geohash character %q", r)
		}
	}
	return nil
}
