package wireless_gateway_manager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeVenueFetcher struct {
	record *openwifi_source.ConsentRecord
	err    error
	urls   []string
}

func (f *fakeVenueFetcher) Record(_ context.Context, url string) (*openwifi_source.ConsentRecord, error) {
	f.urls = append(f.urls, url)
	if f.err != nil {
		return nil, f.err
	}
	return f.record, nil
}

type fakeTransportSource struct {
	transport openwifi_source.Transport
	tunnels   []string
}

func (f *fakeTransportSource) TransportFor(tunnel string) openwifi_source.Transport {
	f.tunnels = append(f.tunnels, tunnel)
	return f.transport
}

func record(ssid string, now time.Time, resale openwifi_source.ResalePolicy) *openwifi_source.ConsentRecord {
	return &openwifi_source.ConsentRecord{
		SSID:         ssid,
		Expires:      now.Add(time.Hour),
		Resale:       resale,
		ResaleSource: openwifi_source.ResaleExplicit,
	}
}

func venueManager(t *testing.T, manifest []ConsentEntry, autoApprove bool) *UpstreamManager {
	t.Helper()
	m := newConsentManager(t, nil, manifest, false)
	m.config.AutoApproveConsented = autoApprove
	return m
}

func openNet(ssid string) NetworkInfo {
	return NetworkInfo{SSID: ssid, BSSID: "aa:bb:cc:dd:ee:01", Encryption: "none"}
}

// A manifest without a consent URL is untouched by this change: #1264's
// behaviour is the contract, and a regression here would silently reopen
// every venue the operator had to approve.
func TestVenueAllowsManifestWithoutConsentURLIsUnchanged(t *testing.T) {
	m := venueManager(t, []ConsentEntry{
		{Match: "Cafe-Guest", Consent: ConsentPreAccepted},
		{Match: "Hotel", Consent: ConsentPerSession},
	}, false)

	ok, reason := m.venueAllows(openNet("Cafe-Guest"))
	assert.True(t, ok)
	assert.Equal(t, "pre-accepted", reason)

	ok, reason = m.venueAllows(openNet("Hotel"))
	assert.False(t, ok)
	assert.Equal(t, "per-session", reason)

	ok, reason = m.venueAllows(openNet("Somewhere-Else"))
	assert.False(t, ok)
	assert.Equal(t, "no-consent-entry", reason)
}

// Auto-approval is not a licence to admit networks nobody named.
func TestAutoApproveNeverAdmitsAnUnnamedNetwork(t *testing.T) {
	m := venueManager(t, nil, true)
	m.consentFetcher = &fakeVenueFetcher{record: record("Unknown", time.Now(), openwifi_source.ResaleAllow)}
	m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true, Verified: true}}

	ok, reason := m.venueAllows(openNet("Unknown"))
	assert.False(t, ok, "auto-approve must not invent consent for an unnamed network")
	assert.Equal(t, "no-consent-entry", reason)
}

func TestVenueAllowsConsentURLRequiresTransport(t *testing.T) {
	entry := ConsentEntry{Match: "Cafe-Guest", Consent: ConsentPreAccepted, ConsentURL: "https://cafe.example/consent.json", Tunnel: "mptcp-wan1"}

	t.Run("no transport source refuses", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, false)
		m.consentFetcher = &fakeVenueFetcher{record: record("Cafe-Guest", time.Now(), openwifi_source.ResaleAllow)}

		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, "no-transport-source", reason)
	})

	t.Run("tunnel not established refuses", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, false)
		m.consentFetcher = &fakeVenueFetcher{record: record("Cafe-Guest", time.Now(), openwifi_source.ResaleAllow)}
		m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{}}

		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, string(openwifi_source.ReasonNoTunnel), reason)
	})

	t.Run("unverified tunnel refuses", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, false)
		m.consentFetcher = &fakeVenueFetcher{record: record("Cafe-Guest", time.Now(), openwifi_source.ResaleAllow)}
		m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true}}

		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, string(openwifi_source.ReasonTunnelUnverified), reason)
	})

	t.Run("the manifest tunnel name reaches the transport source", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, false)
		m.consentFetcher = &fakeVenueFetcher{record: record("Cafe-Guest", time.Now(), openwifi_source.ResaleAllow)}
		tr := &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true, Verified: true}}
		m.transportSource = tr

		ok, _ := m.venueAllows(openNet("Cafe-Guest"))
		assert.True(t, ok)
		require.Len(t, tr.tunnels, 1)
		assert.Equal(t, "mptcp-wan1", tr.tunnels[0])
	})
}

func TestVenueAllowsConsentURLRecordChecks(t *testing.T) {
	entry := ConsentEntry{Match: "Cafe-Guest", Consent: ConsentPreAccepted, ConsentURL: "https://cafe.example/consent.json", Tunnel: "wg0"}

	setup := func(t *testing.T, rec *openwifi_source.ConsentRecord, err error) *UpstreamManager {
		t.Helper()
		m := venueManager(t, []ConsentEntry{entry}, false)
		m.consentFetcher = &fakeVenueFetcher{record: rec, err: err}
		m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true, Verified: true}}
		return m
	}

	t.Run("valid record admits", func(t *testing.T) {
		m := setup(t, record("Cafe-Guest", time.Now(), openwifi_source.ResaleAllow), nil)
		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.True(t, ok)
		assert.Equal(t, "venue-consent:"+string(openwifi_source.ReasonConsentAllowed), reason)
	})

	t.Run("record for another SSID refuses", func(t *testing.T) {
		m := setup(t, record("Other", time.Now(), openwifi_source.ResaleAllow), nil)
		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, string(openwifi_source.ReasonConsentMismatch), reason)
	})

	t.Run("expired record refuses", func(t *testing.T) {
		expired := record("Cafe-Guest", time.Now().Add(-2*time.Hour), openwifi_source.ResaleAllow)
		m := setup(t, expired, nil)
		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, string(openwifi_source.ReasonExpired), reason)
	})

	t.Run("explicit deny refuses", func(t *testing.T) {
		m := setup(t, record("Cafe-Guest", time.Now(), openwifi_source.ResaleDeny), nil)
		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, string(openwifi_source.ReasonResaleDenied), reason)
	})

	t.Run("fetch failure refuses rather than falling back to the manifest", func(t *testing.T) {
		m := setup(t, nil, errors.New("dial tcp: connection refused"))
		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok, "an unreachable record must not degrade to operator-only consent")
		assert.Equal(t, "consent-unavailable", reason)
	})

	t.Run("no fetcher refuses", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, false)
		m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true, Verified: true}}
		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, "no-consent-fetcher", reason)
	})
}

// auto_approve_consented upgrades a per-session entry, and only when a record
// actually validates. It is the difference between "I do not want to click for
// each venue" and "I do not want to check".
func TestAutoApproveUpgradesPerSessionOnlyWithAValidRecord(t *testing.T) {
	entry := ConsentEntry{Match: "Cafe-Guest", Consent: ConsentPerSession, ConsentURL: "https://cafe.example/consent.json", Tunnel: "wg0"}

	t.Run("per-session without auto-approve refuses", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, false)
		m.consentFetcher = &fakeVenueFetcher{record: record("Cafe-Guest", time.Now(), openwifi_source.ResaleAllow)}
		m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true, Verified: true}}

		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, "per-session", reason)
	})

	t.Run("auto-approve with a validating record admits", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, true)
		m.consentFetcher = &fakeVenueFetcher{record: record("Cafe-Guest", time.Now(), openwifi_source.ResaleAllow)}
		m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true, Verified: true}}

		ok, _ := m.venueAllows(openNet("Cafe-Guest"))
		assert.True(t, ok)
	})

	t.Run("auto-approve with an expired record still refuses", func(t *testing.T) {
		m := venueManager(t, []ConsentEntry{entry}, true)
		m.consentFetcher = &fakeVenueFetcher{record: record("Cafe-Guest", time.Now().Add(-2*time.Hour), openwifi_source.ResaleAllow)}
		m.transportSource = &fakeTransportSource{transport: openwifi_source.Transport{Tunneled: true, Verified: true}}

		ok, reason := m.venueAllows(openNet("Cafe-Guest"))
		assert.False(t, ok)
		assert.Equal(t, string(openwifi_source.ReasonExpired), reason)
	})
}

func TestWGTransport(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)

	t.Run("fresh handshake is verified", func(t *testing.T) {
		w := &WGTransport{
			run: func(args ...string) (string, error) {
				assert.Equal(t, []string{"show", "wg0", "latest-handshakes"}, args)
				return "peerkey\t1800000000\n", nil
			},
			now: func() time.Time { return now },
		}
		tr := w.TransportFor("wg0")
		assert.True(t, tr.Tunneled)
		assert.True(t, tr.Verified)
	})

	t.Run("stale handshake is tunneled but unverified", func(t *testing.T) {
		w := &WGTransport{
			run: func(args ...string) (string, error) {
				return "peerkey\t1799999000\n", nil // 1000 s old
			},
			now: func() time.Time { return now },
		}
		tr := w.TransportFor("wg0")
		assert.True(t, tr.Tunneled)
		assert.False(t, tr.Verified)
	})

	t.Run("no handshake at all is tunneled but unverified", func(t *testing.T) {
		w := &WGTransport{
			run: func(args ...string) (string, error) { return "peerkey\t0\n", nil },
			now: func() time.Time { return now },
		}
		tr := w.TransportFor("wg0")
		assert.True(t, tr.Tunneled, "an interface that exists is tunneled")
		assert.False(t, tr.Verified, "a tunnel that never handshaked is not usable")
	})

	t.Run("wg failure is not tunneled", func(t *testing.T) {
		w := &WGTransport{run: func(args ...string) (string, error) { return "", errors.New("no such device") }}
		tr := w.TransportFor("wg0")
		assert.False(t, tr.Tunneled)
		assert.False(t, tr.Verified)
	})

	t.Run("no tunnel declared is not tunneled", func(t *testing.T) {
		w := &WGTransport{run: func(args ...string) (string, error) {
			t.Fatal("wg must not be invoked when no tunnel is declared")
			return "", nil
		}}
		assert.Equal(t, openwifi_source.Transport{}, w.TransportFor("  "))
	})

	t.Run("several peers take the newest", func(t *testing.T) {
		w := &WGTransport{
			run: func(args ...string) (string, error) {
				return "a\t1799999000\nb\t1800000000\n", nil
			},
			now: func() time.Time { return now },
		}
		assert.True(t, w.TransportFor("wg0").Verified)
	})

	t.Run("small negative skew is tolerated", func(t *testing.T) {
		w := &WGTransport{
			run: func(args ...string) (string, error) { return "a\t1800000030\n", nil },
			now: func() time.Time { return now },
		}
		assert.True(t, w.TransportFor("wg0").Verified)
	})
}
