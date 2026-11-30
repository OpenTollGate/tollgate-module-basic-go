package config_manager

// DiscoveryPublishConfig controls whether this gate announces itself on Nostr
// relays. Publishing is OFF unless the operator turns it on.
//
// The zero value must always mean "publish nothing". Every field here is
// read verbatim from config: nothing is inferred, defaulted-at-publish-time,
// or derived from the running system. That constraint is the whole point --
// an advert is a public claim about a private network, and a field guessed
// from ambient state (the WAN IP's country, say) publishes a fact the
// operator never agreed to state.
type DiscoveryPublishConfig struct {
	// Enabled is the master switch. False means the gate publishes nowhere,
	// regardless of what Relays contains -- an operator who turns the switch
	// off must not be left publishing because a relay list survived.
	Enabled bool `json:"enabled"`

	// Relays is the exact set of wss:// relay URLs to publish to. An EMPTY
	// list is not a request for a default: it means publish nowhere, and
	// Enabled with an empty list is a configuration error reported at publish
	// time rather than a silent no-op. A default relay list would put a
	// gate's advert somewhere its operator never chose.
	Relays []string `json:"relays,omitempty"`

	// Country is the ISO 3166-1 alpha-2 code the operator asserts. Empty is
	// legal and simply omits the tag. It is never derived from geo-IP: the
	// gate does not know where it is, only where its operator says it is.
	Country string `json:"country,omitempty"`

	// RepublishSeconds is how often a running gate republishes while
	// enabled. Zero takes the default; a value below the floor is clamped up
	// to it. Republishing is how an advert stays discoverable across a TTL
	// that has not been standardised -- see the note in the decision doc.
	RepublishSeconds int `json:"republish_seconds,omitempty"`
}
