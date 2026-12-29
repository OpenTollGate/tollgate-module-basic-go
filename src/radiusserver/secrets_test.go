package radiusserver

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustSecrets(t *testing.T, text string) *Secrets {
	t.Helper()
	s, err := ParseSecrets([]byte(text))
	if err != nil {
		t.Fatalf("ParseSecrets: %v", err)
	}
	return s
}

func TestSecretsLongestPrefixWins(t *testing.T) {
	s := mustSecrets(t, strings.Join([]string{
		"# loopback NAS and the venue LAN",
		"",
		"127.0.0.1        loopback-secret",
		"192.0.2.0/24     lan-secret",
		"192.0.2.7/32     specific-secret",
		"2001:db8::/32    v6-secret",
	}, "\n"))

	for _, tt := range []struct {
		addr string
		want string
	}{
		{"127.0.0.1", "loopback-secret"},
		{"192.0.2.200", "lan-secret"},
		{"192.0.2.7", "specific-secret"},
		{"2001:db8:1::1", "v6-secret"},
	} {
		got, ok := s.SecretFor(netip.MustParseAddr(tt.addr))
		if !ok || string(got) != tt.want {
			t.Fatalf("SecretFor(%s) = %q (ok=%v), want %q", tt.addr, got, ok, tt.want)
		}
	}
}

func TestSecretsRefusals(t *testing.T) {
	s := mustSecrets(t, "192.0.2.0/24 lan-secret\n")
	if _, ok := s.SecretFor(netip.MustParseAddr("198.51.100.9")); ok {
		t.Fatal("an address outside every network matched")
	}
	// An empty table is "no secrets, no service", not "allow everything".
	empty := mustSecrets(t, "# nothing configured\n")
	if _, ok := empty.SecretFor(netip.MustParseAddr("127.0.0.1")); ok {
		t.Fatal("an empty secrets table matched")
	}
	// Nil table, and an invalid address, both fail closed.
	var nilSecrets *Secrets
	if _, ok := nilSecrets.SecretFor(netip.MustParseAddr("127.0.0.1")); ok {
		t.Fatal("a nil secrets table matched")
	}
	if _, ok := s.SecretFor(netip.Addr{}); ok {
		t.Fatal("an invalid address matched")
	}
}

// An IPv4-mapped IPv6 source (a dual-stack socket) must match the IPv4 entry,
// not be treated as an unknown NAS.
func TestSecretsIPv4MappedSourceMatchesIPv4Entry(t *testing.T) {
	s := mustSecrets(t, "127.0.0.1/32 loopback-secret\n")
	if got, ok := s.SecretFor(netip.MustParseAddr("::ffff:127.0.0.1")); !ok || string(got) != "loopback-secret" {
		t.Fatalf("mapped source = %q (ok=%v), want loopback-secret", got, ok)
	}
}

func TestSecretsParseErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		text string
	}{
		{"missing secret", "127.0.0.1\n"},
		{"extra field", "127.0.0.1 secret extra\n"},
		{"bad network", "not-a-network secret\n"},
		{"duplicate network", "127.0.0.1 one\n127.0.0.1/32 two\n"},
		{"too-long secret", "127.0.0.1 " + strings.Repeat("s", maxSecretLen+1) + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseSecrets([]byte(tt.text)); err == nil {
				t.Fatal("expected a parse error")
			}
		})
	}
	// The error text must never carry the secret itself.
	_, err := ParseSecrets([]byte("not-a-network a-very-secret-value\n"))
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "a-very-secret-value") {
		t.Fatalf("parse error leaked the secret: %v", err)
	}
}

func TestSecretsNormalizesUnmaskedNetwork(t *testing.T) {
	// 192.0.2.1/24 is the same network as 192.0.2.0/24, so a duplicate is
	// caught rather than silently shadowed.
	if _, err := ParseSecrets([]byte("192.0.2.0/24 a\n192.0.2.1/24 b\n")); err == nil {
		t.Fatal("an unmasked duplicate network was accepted")
	}
}

func TestLoadSecretsHappyPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "radius.secrets")
	if err := os.WriteFile(path, []byte("127.0.0.1/32 loopback-secret\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	s, err := LoadSecrets(path)
	if err != nil {
		t.Fatalf("LoadSecrets: %v", err)
	}
	if got, ok := s.SecretFor(netip.MustParseAddr("127.0.0.1")); !ok || string(got) != "loopback-secret" {
		t.Fatalf("SecretFor = %q (ok=%v), want loopback-secret", got, ok)
	}
}

func TestLoadSecretsRefusals(t *testing.T) {
	dir := t.TempDir()
	permissive := filepath.Join(dir, "world-readable")
	if err := os.WriteFile(permissive, []byte("127.0.0.1/32 s\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// A directory that is 0600 is not a regular file.
	notRegular := filepath.Join(dir, "a-directory")
	if err := os.Mkdir(notRegular, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	for _, tt := range []struct {
		name string
		path string
	}{
		{"empty path", ""},
		{"missing file", filepath.Join(dir, "does-not-exist")},
		{"world readable", permissive},
		{"not a regular file", notRegular},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := LoadSecrets(tt.path); err == nil {
				t.Fatal("expected LoadSecrets to refuse")
			}
		})
	}
}

// A read error after a clean stat (the file replaced by a directory between
// the two calls is not reachable here, so use a dangling symlink target that
// stats as a regular file is not possible either) — the honest way to reach
// the read branch is a secrets file the process may stat but not read.
func TestLoadSecretsReadError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions; the read-error branch needs a non-root run")
	}
	path := filepath.Join(t.TempDir(), "unreadable")
	if err := os.WriteFile(path, []byte("127.0.0.1/32 s\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// 0200: owner-write-only. It is a regular file, not group/other-readable,
	// so it passes the mode check and then fails to be read.
	if err := os.Chmod(path, 0o200); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if _, err := LoadSecrets(path); err == nil {
		t.Fatal("a write-only secrets file was read")
	}
}
