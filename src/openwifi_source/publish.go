// Publishing: what a router may announce about networks, and to whom.
//
// Two very different things can be published, and they do not share a switch:
//
//   - the operator's own guest network. It is open (a captive portal, not a
//     WPA key), so announcing it exposes nothing but its existence. One click.
//   - an upstream venue's credentials. Publishing a key is a separate act from
//     being allowed to relay traffic over it, and the venue almost certainly
//     never agreed to it. That requires an explicit `publish: allow` in the
//     venue's own consent record, plus the operator's own opt-in.
//
// This file builds the tags and answers the permission question. Signing and
// the relay round-trip belong to the caller.
package openwifi_source

import (
	"fmt"
	"strings"
)

// PublishPolicy is whether a venue allows its credentials to be published.
type PublishPolicy string

const (
	PublishAllow PublishPolicy = "allow"
	PublishDeny  PublishPolicy = "deny"
)

// PublishEntry is one network as it will appear on the map.
type PublishEntry struct {
	SSID    string
	Geohash string
	// Security is the map's spelling: "None" for an open guest network.
	Security string
	Captive  bool
	Hidden   bool
}

const (
	ReasonPublishAllowed     Reason = "owner-consent-allows-publication"
	ReasonPublishDenied      Reason = "owner-denies-publication"
	ReasonPublishNoRecord    Reason = "no-venue-consent-record"
	ReasonPublishOperatorOpt Reason = "operator-did-not-opt-in"
)

// Validate refuses an entry that could not be published honestly.
//
// A non-open entry must carry a credential, but this builder deliberately has
// no field for one: an event carrying a password is only ever produced for a
// network whose owner said so, and that path is CanPublishVenue's, not this
// one's. An entry with a non-None security value is therefore refused here
// rather than published without its key.
func (e PublishEntry) Validate() error {
	if strings.TrimSpace(e.SSID) == "" {
		return fmt.Errorf("publish: ssid is required")
	}
	if !ValidGeohash(strings.TrimSpace(e.Geohash)) {
		return fmt.Errorf("publish: geohash %q is not usable", e.Geohash)
	}
	switch strings.ToLower(strings.TrimSpace(e.Security)) {
	case "none", "":
		// Open by design.
	default:
		return fmt.Errorf("publish: %q is not an open network; credentials are not published here", e.Security)
	}
	return nil
}

// Tags renders the entry as a kind-38787 tag set, in the same shape wifistr
// uses: ssid, per-precision geohashes, security, captive and hidden flags.
//
// There is no password tag, ever. This function is the whole event body for an
// own-network publication, and it cannot express a credential.
func (e PublishEntry) Tags(precision int) [][]string {
	geohash := strings.ToLower(strings.TrimSpace(e.Geohash))
	if precision <= 0 || precision > len(geohash) {
		precision = len(geohash)
	}

	tags := [][]string{
		{"ssid", e.SSID},
	}
	for i := 1; i <= precision; i++ {
		tags = append(tags, []string{"g", geohash[:i]})
	}
	security := e.Security
	if strings.TrimSpace(security) == "" {
		security = "None"
	}
	tags = append(tags,
		[]string{"security", security},
		[]string{"c", boolTag(e.Captive)},
		[]string{"h", boolTag(e.Hidden)},
	)
	return tags
}

// CanPublishVenue answers whether an upstream venue's credentials may be
// published. Publication is deny-by-default on both sides: the venue's record
// must say `publish: allow`, and the operator must have opted in locally. A
// record that says nothing publishes nothing — silence is not permission here,
// unlike resale, because publishing a key is irreversible and replicated.
func CanPublishVenue(rec ConsentRecord, operatorOptedIn bool) (bool, Reason) {
	if !operatorOptedIn {
		return false, ReasonPublishOperatorOpt
	}
	if rec.SSID == "" {
		return false, ReasonPublishNoRecord
	}
	if rec.Publish != PublishAllow {
		return false, ReasonPublishDenied
	}
	return true, ReasonPublishAllowed
}

func boolTag(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// RetractionTags renders a NIP-09 deletion for the named events.
//
// Retraction is best-effort by design: a relay may ignore a deletion, and it
// may already have served the event to someone. Publishing is therefore still
// irreversible in practice, and the docs say so. This exists so an operator who
// published by mistake has the only remedy the protocol offers.
func RetractionTags(eventIDs []string) [][]string {
	tags := make([][]string, 0, len(eventIDs)+1)
	seen := make(map[string]bool, len(eventIDs))
	for _, id := range eventIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		tags = append(tags, []string{"e", id})
	}
	// NIP-09 lets a deletion name the kind being retracted; relays use it to
	// decide whether the author is allowed to delete that kind.
	tags = append(tags, []string{"k", "38787"})
	return tags
}
