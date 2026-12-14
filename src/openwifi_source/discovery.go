// Discovery: what the map is allowed to tell a router.
//
// The map is a suggestion source, not an authority. An entry says "a network
// with this name was seen near here", and that is all it is used for. It does
// not carry a credential into discovery, it does not admit a network, and it
// cannot name a consent record — the operator supplies that binding, because
// no existing map event carries a domain.
//
// This file holds the parsing and filtering and nothing else: the relay itself
// arrives through the Relay interface, so the rules here are exercised against
// a fake and the package keeps its "no network" property.
package openwifi_source

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Event is the minimal view of a relay event that discovery needs.
type Event struct {
	ID        string
	PubKey    string
	CreatedAt time.Time
	Tags      [][]string
}

// Filter is the subscription discovery asks for.
type Filter struct {
	Kinds   []int
	Geohash string
	Since   time.Time
	Limit   int
}

// Relay is the subscription surface. A real implementation lives with the
// daemon's nostr client; tests supply a fake.
type Relay interface {
	Query(ctx context.Context, filter Filter) ([]Event, error)
}

// Suggestion is one map entry that survived filtering.
//
// Credentials are deliberately absent. A password from a public map is not
// permission to use a network, and discovery must not become the place where
// one is quietly adopted; the operator supplies the key for a venue they have
// already decided to use.
type Suggestion struct {
	SSID      string
	Author    string
	EventID   string
	Geohash   string
	Security  string
	Captive   bool
	Hidden    bool
	CreatedAt time.Time
}

const (
	// discoveryLookback bounds how old a map entry may be before it is not
	// worth showing. It is a suggestion horizon, not a freshness claim.
	discoveryLookback = 90 * 24 * time.Hour
	// discoveryLimit bounds one subscription.
	discoveryLimit = 500
	// minGeohashPrecision is the shortest prefix discovery will compare.
	// Shorter than this is a continent, not a neighbourhood.
	minGeohashPrecision = 3
)

// ParseMapEntry reads one kind-38787 event into a Suggestion. It returns false
// for anything that cannot be a network: no id, no SSID, or no location.
func ParseMapEntry(ev Event) (Suggestion, bool) {
	if ev.ID == "" {
		return Suggestion{}, false
	}
	s := Suggestion{
		Author:    ev.PubKey,
		EventID:   ev.ID,
		CreatedAt: ev.CreatedAt,
	}
	for _, tag := range ev.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "ssid":
			if s.SSID == "" {
				s.SSID = strings.TrimSpace(tag[1])
			}
		case "g":
			// Entries carry a geohash per precision level; keep the longest,
			// which is the most specific the author published.
			if len(tag[1]) > len(s.Geohash) {
				s.Geohash = strings.TrimSpace(tag[1])
			}
		case "security":
			if s.Security == "" {
				s.Security = strings.TrimSpace(tag[1])
			}
		case "c":
			s.Captive = strings.EqualFold(strings.TrimSpace(tag[1]), "true")
		case "h":
			s.Hidden = strings.EqualFold(strings.TrimSpace(tag[1]), "true")
		}
	}
	if s.SSID == "" || s.Geohash == "" {
		return Suggestion{}, false
	}
	return s, true
}

// ValidGeohash reports whether g is a usable geohash prefix for discovery.
func ValidGeohash(g string) bool {
	if len(g) < minGeohashPrecision || len(g) > 12 {
		return false
	}
	for _, r := range g {
		if !strings.ContainsRune("0123456789bcdefghjkmnpqrstuvwxyz", r) {
			return false
		}
	}
	return true
}

// GeohashNear reports whether an entry's geohash is in the same neighbourhood
// as home. Comparison is on the shorter of the two, at no finer precision than
// the home value: a router that only knows its district must not claim to
// filter a street.
func GeohashNear(home, entry string) bool {
	home = strings.TrimSpace(home)
	entry = strings.TrimSpace(entry)
	n := len(home)
	if len(entry) < n {
		n = len(entry)
	}
	if n < minGeohashPrecision {
		return false
	}
	return strings.EqualFold(home[:n], entry[:n])
}

// matchesDeclared reports whether ssid matches one of the operator's declared
// patterns: an exact SSID or a prefix ending in '*'.
func matchesDeclared(ssid string, declared []string) bool {
	for _, d := range declared {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if strings.HasSuffix(d, "*") {
			if strings.HasPrefix(ssid, strings.TrimSuffix(d, "*")) {
				return true
			}
			continue
		}
		if ssid == d {
			return true
		}
	}
	return false
}

// Discover asks the relay for nearby map entries and returns only those that
// the operator already declared. An undeclared entry is dropped here rather
// than surfaced, because a list of "networks you could use" is a targeting
// list, and the operator has no way to act on one they did not ask about.
//
// Duplicate SSIDs are collapsed to the newest event: the map is append-only and
// a rename leaves older entries behind.
func Discover(ctx context.Context, relay Relay, home string, declared []string, now time.Time) ([]Suggestion, error) {
	if relay == nil {
		return nil, fmt.Errorf("discovery: no relay")
	}
	home = strings.TrimSpace(home)
	if !ValidGeohash(home) {
		return nil, fmt.Errorf("discovery: home geohash %q is not usable", home)
	}

	events, err := relay.Query(ctx, Filter{
		Kinds:   []int{38787},
		Geohash: home,
		Since:   now.Add(-discoveryLookback),
		Limit:   discoveryLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("discovery: query: %w", err)
	}

	best := make(map[string]Suggestion)
	for _, ev := range events {
		s, ok := ParseMapEntry(ev)
		if !ok {
			continue
		}
		if !GeohashNear(home, s.Geohash) {
			continue
		}
		if !matchesDeclared(s.SSID, declared) {
			continue
		}
		if prev, seen := best[s.SSID]; seen && !s.CreatedAt.After(prev.CreatedAt) {
			continue
		}
		best[s.SSID] = s
	}

	out := make([]Suggestion, 0, len(best))
	for _, s := range best {
		out = append(out, s)
	}
	// Deterministic order: newest first, then SSID, so a caller's tests and
	// logs do not depend on map iteration.
	sortSuggestions(out)
	return out, nil
}

func sortSuggestions(list []Suggestion) {
	// Insertion sort keeps this dependency-free; the list is bounded by the
	// number of declared venues, not by the map.
	for i := 1; i < len(list); i++ {
		for j := i; j > 0; j-- {
			a, b := list[j-1], list[j]
			swap := b.CreatedAt.After(a.CreatedAt) ||
				(b.CreatedAt.Equal(a.CreatedAt) && b.SSID < a.SSID)
			if !swap {
				break
			}
			list[j-1], list[j] = list[j], list[j-1]
		}
	}
}
