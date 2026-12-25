// Package stealthssid implements the suggestion-only blend-in SSID feature.
//
// A hidden SSID is obfuscation, not security. Blend-in names are suggestions
// only: nothing in this package writes router configuration. The operator
// explicitly selects a suggestion (or types a custom name) and the normal
// config/apply path writes that value. The offline generator never inspects
// neighbours, ISP names, or identity keys, and is safe to call at boot.
package stealthssid

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"unicode"
)

const (
	ModeBranded = "branded"
	ModeBlend   = "blend"
	ModeCustom  = "custom"

	MaxSSIDBytes = 32
)

var modes = []string{ModeBranded, ModeBlend, ModeCustom}

// ValidModes returns the accepted stealth_ssid_mode values.
func ValidModes() []string { return append([]string(nil), modes...) }

// NormalizeMode treats the zero value as the safe existing-branded default.
func NormalizeMode(mode string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		return ModeBranded
	}
	return m
}

// ValidateMode checks the schema enum. Empty is accepted as branded so older
// config files without the field keep their existing behaviour.
func ValidateMode(mode string) error {
	m := NormalizeMode(mode)
	for _, allowed := range modes {
		if m == allowed {
			return nil
		}
	}
	return fmt.Errorf("stealth_ssid_mode %q is not one of %s", mode, strings.Join(modes, ", "))
}

// IsBrandLike reports whether an SSID would brand the guest network as a
// TollGate/Archipelago hotspot. A blend-in name must not do that.
func IsBrandLike(ssid string) bool {
	s := strings.ToLower(strings.TrimSpace(ssid))
	s = strings.TrimLeft(s, "!")
	for _, prefix := range []string{"tollgate", "archipelago"} {
		if s == prefix || strings.HasPrefix(s, prefix+"-") {
			return true
		}
	}
	return false
}

// IsPrivateLike reports whether an SSID looks like a management/private name.
// The guest AP must never be renamed to the operator's private network or a
// Private-* management name.
func IsPrivateLike(ssid string) bool {
	s := strings.ToLower(strings.TrimSpace(ssid))
	return s == "private" || strings.HasPrefix(s, "private-") || strings.HasPrefix(s, "!private-")
}

// ValidateGuestSSID checks an explicitly chosen guest name. privateSSID is the
// operator's current management SSID (may be empty). Neighbour copying is
// refused separately by RejectObservedCopy because the apply path has no scan
// data.
func ValidateGuestSSID(ssid, privateSSID string) error {
	if ssid == "" {
		return fmt.Errorf("guest_ssid must not be empty")
	}
	if ssid != strings.TrimSpace(ssid) {
		return fmt.Errorf("guest_ssid must not have leading or trailing whitespace")
	}
	if len(ssid) > MaxSSIDBytes {
		return fmt.Errorf("guest_ssid %q is %d bytes; the 802.11 SSID limit is %d", ssid, len(ssid), MaxSSIDBytes)
	}
	for _, r := range ssid {
		if unicode.IsControl(r) {
			return fmt.Errorf("guest_ssid must not contain control characters")
		}
	}
	if IsBrandLike(ssid) {
		return fmt.Errorf("guest_ssid %q is a TollGate/Archipelago brand name; use stealth_ssid_mode=branded for that, or choose a blend-in name", ssid)
	}
	if IsPrivateLike(ssid) {
		return fmt.Errorf("guest_ssid %q looks like a private/management network name", ssid)
	}
	if privateSSID != "" && strings.EqualFold(ssid, strings.TrimSpace(privateSSID)) {
		return fmt.Errorf("guest_ssid must not equal the private management SSID")
	}
	return nil
}

// RejectObservedCopy refuses a suggestion that exactly copies an SSID observed
// during a scan. Suggestions are generated offline; this is defence in depth
// for callers that pass their scan results to a chooser.
func RejectObservedCopy(ssid string, observed []string) error {
	for _, o := range observed {
		if strings.EqualFold(strings.TrimSpace(o), strings.TrimSpace(ssid)) {
			return fmt.Errorf("refusing to copy an observed neighbour SSID %q", ssid)
		}
	}
	return nil
}

// Suggestion is one operator-selectable name. It is never auto-applied.
type Suggestion struct {
	SSID     string `json:"ssid"`
	Source   string `json:"source"` // offline | routstr
	Selected bool   `json:"selected,omitempty"`
}

var blendPrefixes = []string{"WLAN", "HomeNet", "Guest", "WiFi", "House", "Net"}

// GenerateOffline produces count blend-in suggestions without reading any
// neighbour, location, or identity data. r is injectable for deterministic
// tests; nil uses crypto/rand.
func GenerateOffline(count int, r io.Reader, forbidden []string) ([]Suggestion, error) {
	if count <= 0 {
		return []Suggestion{}, nil
	}
	if count > 20 {
		count = 20
	}
	if r == nil {
		r = rand.Reader
	}
	blocked := make(map[string]bool, len(forbidden)+count)
	for _, f := range forbidden {
		blocked[strings.ToLower(strings.TrimSpace(f))] = true
	}
	out := make([]Suggestion, 0, count)
	seen := make(map[string]bool, count)
	for attempt := 0; len(out) < count && attempt < count*128; attempt++ {
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			// Fall back to crypto/rand if a deterministic reader is exhausted.
			if _, err2 := io.ReadFull(rand.Reader, b[:]); err2 != nil {
				return nil, fmt.Errorf("generate SSID suffix: %w", err)
			}
		}
		prefix := blendPrefixes[attempt%len(blendPrefixes)]
		ssid := prefix + "-" + strings.ToUpper(hex.EncodeToString(b[:]))
		key := strings.ToLower(ssid)
		if seen[key] || blocked[key] || IsBrandLike(ssid) || IsPrivateLike(ssid) || len(ssid) > MaxSSIDBytes {
			continue
		}
		seen[key] = true
		out = append(out, Suggestion{SSID: ssid, Source: "offline"})
	}
	if len(out) < count {
		return nil, fmt.Errorf("could not generate %d unique SSID suggestions", count)
	}
	return out, nil
}

// ForbiddenFromState builds the generator's forbidden set from the router's
// own names and any explicitly supplied observed names. The caller decides
// whether scan data may be used; the offline path passes none.
func ForbiddenFromState(currentGuest, privateSSID string, observed []string) []string {
	out := make([]string, 0, 2+len(observed))
	if currentGuest != "" {
		out = append(out, currentGuest)
	}
	if privateSSID != "" {
		out = append(out, privateSSID)
	}
	out = append(out, observed...)
	return out
}
