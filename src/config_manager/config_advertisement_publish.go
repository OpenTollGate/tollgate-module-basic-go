package config_manager

import "time"

// AdvertisementPublishConfig is the operator's advertisement settings. The zero
// value publishes nothing.
//
// Why it is a struct and not one boolean: the relay set is part of the
// disclosure. "Publish the advertisement" and "publish it here" are the same
// decision, so an enabled flag with no relays is a configuration error rather
// than a value that silently publishes nowhere.
type AdvertisementPublishConfig struct {
	// Enabled turns publishing on. False (the zero value) sends nothing.
	Enabled bool `json:"enabled"`
	// Relays are the relays to publish to, e.g. "wss://relay.example". An empty
	// list with Enabled true is refused at validation time.
	Relays []string `json:"relays,omitempty"`
	// RepublishSeconds is how often to send the advertisement again, so a relay
	// that dropped it re-learns the gate. Zero means one hour: short enough that
	// a dead relay forgets nobody for long, long enough not to spam.
	RepublishSeconds int `json:"republish_seconds,omitempty"`
}

// DefaultAdvertRepublish is the interval used when RepublishSeconds is zero.
const DefaultAdvertRepublish = time.Hour

// Interval is the republish interval with the default applied.
func (c AdvertisementPublishConfig) Interval() time.Duration {
	if c.RepublishSeconds <= 0 {
		return DefaultAdvertRepublish
	}
	return time.Duration(c.RepublishSeconds) * time.Second
}
