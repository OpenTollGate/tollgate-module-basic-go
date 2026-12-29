// Per-NAS shared secrets for the RADIUS listener.
//
// This file is original work for tollgate-module-basic-go (plan item B5); it
// is not derived from tollgate-auth, which runs as a FreeRADIUS exec module
// and so never selects a secret itself. It complements the derived handlers
// in auth.go and accounting.go by supplying the secret they verify with.
//
// The secrets file maps the NAS's SOURCE network to its shared secret. The
// lookup is keyed on the datagram's source address, never on an attribute
// inside the packet: the Accounting-Request authenticator is verified over
// the raw datagram (RFC 2866 §3) BEFORE its attributes can be trusted, so a
// NAS-Identifier inside the packet cannot be the key. This is the same
// client-network model as FreeRADIUS clients.conf.
//
// Format, one entry per line, '#' starts a comment line, blank lines ignored:
//
//	127.0.0.1/32  a-loopback-secret
//	192.0.2.0/24  a-lan-secret
//
// The file must not be readable by group or others (chmod 600). Nothing in
// this package logs a secret: parse errors name the line and the network,
// never the secret's bytes.
package radiusserver

import (
	"fmt"
	"net/netip"
	"os"
	"strings"
)

// maxSecretLen caps one shared secret. RADIUS itself imposes no limit, but a
// secrets file is operator-authored, and a generous bound catches a pasted
// certificate or a line that lost its whitespace.
const maxSecretLen = 128

// SecretEntry is one NAS: the network its datagrams arrive from and the
// shared secret to use for them.
type SecretEntry struct {
	Network netip.Prefix
	Secret  []byte
}

// Secrets is an immutable, longest-prefix-match table of per-NAS secrets.
type Secrets struct {
	entries []SecretEntry
}

// ParseSecrets parses secrets-file contents. A duplicate network is an error
// rather than a silent precedence rule: two entries for one network means the
// operator has two different secrets in mind, and guessing which would break
// one of the NASes without telling anyone.
func ParseSecrets(data []byte) (*Secrets, error) {
	var entries []SecretEntry
	seen := make(map[string]bool)
	for i, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			return nil, fmt.Errorf("radius: secrets line %d: want \"<network> <secret>\", got %d fields", i+1, len(fields))
		}
		network, err := parseNetwork(fields[0])
		if err != nil {
			return nil, fmt.Errorf("radius: secrets line %d: %w", i+1, err)
		}
		key := network.String()
		if seen[key] {
			return nil, fmt.Errorf("radius: secrets line %d: duplicate network %s", i+1, key)
		}
		seen[key] = true
		if len(fields[1]) == 0 || len(fields[1]) > maxSecretLen {
			return nil, fmt.Errorf("radius: secrets line %d: secret for %s must be 1-%d bytes", i+1, key, maxSecretLen)
		}
		entries = append(entries, SecretEntry{Network: network, Secret: []byte(fields[1])})
	}
	return &Secrets{entries: entries}, nil
}

// parseNetwork accepts a CIDR prefix or a bare address (a single host). A bare
// address becomes a /32 or /128 so the longest-prefix rule still applies.
func parseNetwork(s string) (netip.Prefix, error) {
	if addr, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	prefix, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid network %q", s)
	}
	// Normalize so 192.0.2.1/24 and 192.0.2.0/24 do not become two entries for
	// one network, and so Contains matches what the operator wrote.
	return prefix.Masked(), nil
}

// LoadSecrets reads and parses path, which must be a regular file that is not
// readable by group or others. Refusing a permissive file is deliberate: the
// file holds the credential every RADIUS decision is verified with, and a
// world-readable copy is not a misconfiguration to tolerate.
func LoadSecrets(path string) (*Secrets, error) {
	if path == "" {
		return nil, fmt.Errorf("radius: secrets file path is empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("radius: stat secrets file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("radius: secrets file %s is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("radius: secrets file %s is mode %04o; it must not be accessible by group or others (chmod 600)", path, perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("radius: read secrets file: %w", err)
	}
	return ParseSecrets(data)
}

// SecretFor returns the secret for the NAS whose source address is addr, and
// whether one exists. The longest matching prefix wins, so a specific host
// entry overrides the LAN it sits on. An empty table matches nothing, which
// is the "no secrets, no service" posture.
func (s *Secrets) SecretFor(addr netip.Addr) ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	addr = addr.Unmap()
	if !addr.IsValid() {
		return nil, false
	}
	best := -1
	var secret []byte
	for i, entry := range s.entries {
		if entry.Network.Bits() > best && entry.Network.Contains(addr) {
			best = entry.Network.Bits()
			secret = s.entries[i].Secret
		}
	}
	if best < 0 {
		return nil, false
	}
	return secret, true
}
