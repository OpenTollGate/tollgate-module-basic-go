// Package openwifi_source decides whether a WiFi network may be used as a
// TollGate upstream.
//
// The governing position is that the network is never trusted. Confidentiality
// belongs to the customer, who runs their own VPN with a provider they choose;
// a TollGate cannot promise that, and must not imply it. What a TollGate can
// control is whether it becomes the party that hands plaintext to a hostile
// gateway. So a relay upstream is usable only inside an authenticated tunnel to
// an exit the operator controls, and only after that tunnel has been verified.
//
// Within that precondition, a network is admissible when it is genuinely open,
// or when the venue has published a consent record on its own HTTPS origin and
// the operator has declared it. Consent is about resources and contracts — a
// DSL line is somebody's paid connection, and relaying resells it — not about
// data exposure, which the tunnel handles.
//
// The map is a discovery aid, not an authority. An entry's password is not
// permission, and this package never treats a credential as consent.
//
// The package is pure: it performs no I/O, opens no sockets, and reads no
// relay. Tunnel state is supplied by the caller, which is what makes the rule
// unit-testable and keeps a payment daemon from growing a second network stack.
//
// It is not wired into the runtime yet. See docs/openwifi_source.md.
package openwifi_source

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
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
	// ResaleExplicit means the venue wrote "allow" or "deny".
	ResaleExplicit ResaleSource = "explicit"
	// ResalePresumed means the venue published consent but said nothing about
	// resale, which this package reads as permission.
	ResalePresumed ResaleSource = "presumed"
)

// ConsentRecord is a venue's published consent, fetched from its own HTTPS
// origin. TLS and the origin are the proof of control; the operator named this
// venue, so there is no signature and no coordinate to match.
type ConsentRecord struct {
	SSID string
	// PubKey optionally binds the record to the key that published a map entry.
	PubKey       string
	Expires      time.Time
	Resale       ResalePolicy
	ResaleSource ResaleSource
	// Publish is whether this network's credentials may be published to a map.
	// Empty denies: publishing a key is a separate act from relaying traffic.
	Publish PublishPolicy
}

// Candidate is the network under consideration.
type Candidate struct {
	SSID string
	// Open reports that the network has no credential at all.
	Open bool
}

// Transport is the state of the link carrying an upstream, supplied by the
// caller. The zero value is untrusted: a rule that cannot see a verified tunnel
// must refuse, because "not known yet" and "tunneled" must never be the same
// thing.
type Transport struct {
	// Tunneled reports that traffic from this upstream is carried inside an
	// authenticated tunnel to the operator's exit. It comes from configuration,
	// never from anything learned over the link.
	Tunneled bool
	// Verified reports that the tunnel handshake completed and the exit
	// answered. The caller sets it only after the liveness probe passes.
	Verified bool
	// BondMember reports that the link was added to the multi-WAN bond rather
	// than replacing the active upstream. It is a rollout fact, not a gate: a
	// single-link router may legitimately use a tunneled upstream with no bond.
	BondMember bool
}

// Reason explains an admission verdict. It is a stable string so it can be
// logged and asserted on.
type Reason string

const (
	ReasonOpen             Reason = "open-network"
	ReasonNoConsent        Reason = "no-venue-consent-record"
	ReasonConsentAllowed   Reason = "venue-consent-allows-resale"
	ReasonConsentMismatch  Reason = "venue-consent-does-not-name-this-network"
	ReasonExpired          Reason = "consent-expired"
	ReasonResaleDenied     Reason = "owner-denies-resale"
	ReasonNoTunnel         Reason = "upstream-not-tunneled"
	ReasonTunnelUnverified Reason = "upstream-tunnel-unverified"
)

// resalePermitted is deny-by-exception over the values that mean something:
// an absent policy is permission, "allow" is permission, "deny" refuses. A
// value that is none of those is not a policy at all, and is refused rather
// than interpreted charitably — the wire parser rejects such records, so this
// only catches a hand-built struct, where silent permission would be worst.
func resalePermitted(p ResalePolicy) bool {
	switch p {
	case "", ResaleAllow:
		return true
	default:
		return false
	}
}

// transportAllows is the precondition. Nothing is admitted without a verified
// tunnel, not even an open network: an open AP is still a stranger's gateway.
func transportAllows(t Transport) (bool, Reason) {
	if !t.Tunneled {
		return false, ReasonNoTunnel
	}
	if !t.Verified {
		return false, ReasonTunnelUnverified
	}
	return true, ""
}

// policyAllows is the one place the expiry and resale rules live, so the checks
// cannot drift apart as callers are added.
func policyAllows(resale ResalePolicy, expires, now time.Time) (bool, Reason) {
	if expires.IsZero() || !now.Before(expires) {
		return false, ReasonExpired
	}
	if !resalePermitted(resale) {
		return false, ReasonResaleDenied
	}
	return true, ""
}

// AdmitDeclared decides whether an operator-declared venue, whose consent
// record the caller fetched over TLS from the venue's own origin, may be used
// as an upstream.
//
// Check order is fixed and tested: transport before every other question, then
// the open shortcut, then consent. Transport first is deliberate — a link with
// no verified tunnel must not be used for anything, so telling the operator
// "consent is fine, you just need the tunnel" is the wrong order to learn it in.
func AdmitDeclared(c Candidate, rec ConsentRecord, t Transport, now time.Time) (bool, Reason) {
	if ok, reason := transportAllows(t); !ok {
		return false, reason
	}

	// A record that names an SSID is the venue speaking, and it governs. An
	// "open network needs no authorization" shortcut must not override a venue
	// that published a refusal: deny is not the absence of permission, it is a
	// decision to honour.
	if rec.SSID != "" {
		if c.SSID != "" && rec.SSID != c.SSID {
			return false, ReasonConsentMismatch
		}
		if ok, reason := policyAllows(rec.Resale, rec.Expires, now); !ok {
			return false, reason
		}
		return true, ReasonConsentAllowed
	}

	// No record was supplied. An open network is still admissible — it is the
	// one case that never needed a credential — but nothing else is.
	if c.Open {
		return true, ReasonOpen
	}
	return false, ReasonNoConsent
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
		Publish string `json:"publish"`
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
	switch strings.TrimSpace(wire.Publish) {
	case "":
		rec.Publish = PublishDeny
	case string(PublishAllow):
		rec.Publish = PublishAllow
	case string(PublishDeny):
		rec.Publish = PublishDeny
	default:
		return ConsentRecord{}, fmt.Errorf("consent record: unknown publish policy %q", wire.Publish)
	}

	return rec, nil
}
