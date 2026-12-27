package exitproto

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nbd-wtf/go-nostr"
)

// Certificate is a period's token keys, as the exit signs them.
type Certificate struct {
	Period    uint64
	CreatedAt uint64
	Keys      []*Key
	// ID is the event id when read from an event; zero for a bare tag set.
	ID [32]byte
}

// KeySet is the certificate's key set id.
func (c *Certificate) KeySet() string { return KeySetID(c.Keys) }

// DTag is the certificate's d tag.
func (c *Certificate) DTag() string {
	return fmt.Sprintf("%s:%d:%s", TTag, c.Period, c.KeySet())
}

// ReadCertificate checks and reads a kind-30078 certificate event.
func ReadCertificate(ev *nostr.Event) (*Certificate, error) {
	if ev == nil {
		return nil, fmt.Errorf("certificate: event is nil")
	}
	if ev.Kind != 30078 {
		return nil, fmt.Errorf("certificate: kind %d, want 30078", ev.Kind)
	}
	if ev.Content != "" {
		return nil, fmt.Errorf("certificate: content is not empty")
	}
	ok, err := ev.CheckSignature()
	if err != nil || !ok {
		return nil, fmt.Errorf("certificate: bad signature")
	}
	tags := make([][]string, 0, len(ev.Tags))
	for _, tag := range ev.Tags {
		tags = append(tags, tag)
	}
	cert, err := ReadCertificateTags(tags, uint64(ev.CreatedAt))
	if err != nil {
		return nil, err
	}
	cert.ID, _ = Hex32(ev.ID)
	return cert, nil
}

// ReadCertificateTags checks and reads the tags of a certificate dated
// createdAt. The caller has checked the kind, the signature and the empty
// content; this checks the shape and the key set.
func ReadCertificateTags(tags [][]string, createdAt uint64) (*Certificate, error) {
	var (
		d      string
		period uint64
		hasD   bool
		hasT   bool
		hasPer bool
		keys   []*Key
	)
	for _, tag := range tags {
		switch {
		case len(tag) == 2 && tag[0] == "d" && !hasD:
			d, hasD = tag[1], true
		case len(tag) == 2 && tag[0] == "t" && tag[1] == TTag && !hasT:
			hasT = true
		case len(tag) == 2 && tag[0] == "period" && !hasPer:
			n, err := parseNumber(tag[1], 20)
			if err != nil {
				return nil, fmt.Errorf("certificate: bad period %q", tag[1])
			}
			period, hasPer = n, true
		case len(tag) == 3 && tag[0] == "key":
			sat, err := parseNumber(tag[1], 20)
			if err != nil {
				return nil, fmt.Errorf("certificate: bad key denomination %q", tag[1])
			}
			if len(keys) >= len(Denominations) || sat != Denominations[len(keys)] {
				return nil, fmt.Errorf("certificate: key tags must be %v in order", Denominations)
			}
			der, err := fromBase64(tag[2])
			if err != nil {
				return nil, fmt.Errorf("certificate: key is not one base64 spelling: %w", err)
			}
			key, err := ParseKey(der, sat)
			if err != nil {
				return nil, err
			}
			keys = append(keys, key)
		default:
			return nil, fmt.Errorf("certificate: unexpected tag %q", tag[0])
		}
	}
	if !hasD || !hasT || !hasPer {
		return nil, fmt.Errorf("certificate: missing d, t or period tag")
	}
	if createdAt != Made(period) {
		return nil, fmt.Errorf("certificate: created_at %d is not made(%d) = %d", createdAt, period, Made(period))
	}
	if len(keys) != 0 && len(keys) != len(Denominations) {
		return nil, fmt.Errorf("certificate: %d keys, want 0 or %d", len(keys), len(Denominations))
	}
	seen := map[string]struct{}{}
	for _, key := range keys {
		id := string(key.DER)
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("certificate: a key is given for two denominations")
		}
		seen[id] = struct{}{}
	}
	cert := &Certificate{Period: period, CreatedAt: createdAt, Keys: keys}
	if d != cert.DTag() {
		return nil, fmt.Errorf("certificate: d tag %q does not name period %d and key set %s", d, period, cert.KeySet())
	}
	return cert, nil
}

// KeysOf says what an exit's certificates say of a period: given, none, or
// changed (two key sets or more).
func KeysOf(certs []*Certificate, period uint64) string {
	sets := make(map[string]struct{})
	for _, cert := range certs {
		if cert.Period != period || len(cert.Keys) == 0 {
			continue
		}
		sets[cert.KeySet()] = struct{}{}
	}
	switch len(sets) {
	case 0:
		return "none"
	case 1:
		return "given"
	default:
		return "changed"
	}
}

// ParseCertificateD splits a certificate d tag into period and key set id.
func ParseCertificateD(d string) (period uint64, keySet string, err error) {
	parts := strings.Split(d, ":")
	if len(parts) != 3 || parts[0] != TTag {
		return 0, "", fmt.Errorf("certificate: d tag is not %s:<period>:<key set>", TTag)
	}
	period, err = strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("certificate: bad period %q", parts[1])
	}
	return period, parts[2], nil
}
