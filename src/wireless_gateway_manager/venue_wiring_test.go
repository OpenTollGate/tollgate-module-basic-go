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

// The venue rule is wired into candidate selection, not just callable: these
// tests drive findKnownCandidates, which is the path the scan cycle uses to
// decide what to join. A rule that only passes its own unit tests but is never
// consulted here would look identical from the outside.

type wiringFetcher struct {
	rec *openwifi_source.ConsentRecord
	err error
}

func (f wiringFetcher) Record(context.Context, string) (*openwifi_source.ConsentRecord, error) {
	return f.rec, f.err
}

type wiringTransport struct {
	tr openwifi_source.Transport
}

func (t wiringTransport) TransportFor(string) openwifi_source.Transport { return t.tr }

func wiredManager(t *testing.T, rec *openwifi_source.ConsentRecord, fetchErr error, tr openwifi_source.Transport) *UpstreamManager {
	t.Helper()
	connector := &MockConnector{}
	connector.On("GetSTASections").Return([]STASection{
		{Name: "upstream_cafe", SSID: "Cafe-PRTA", Device: "radio0", Disabled: true},
	}, nil)

	m := NewUpstreamManager(connector, &MockScanner{}, &MockResellerChecker{}, DefaultUpstreamManagerConfig())
	m.config.ConsentManifest = []ConsentEntry{{
		Match:      "Cafe-PRTA",
		Consent:    ConsentPreAccepted,
		ConsentURL: "https://consent.bench/consent.json",
		Tunnel:     "wg-cafe",
	}}
	m.SetVenueConsent(wiringFetcher{rec: rec, err: fetchErr}, wiringTransport{tr: tr})
	return m
}

func venueCandidate(now time.Time) *openwifi_source.ConsentRecord {
	return &openwifi_source.ConsentRecord{
		SSID:         "Cafe-PRTA",
		Expires:      now.Add(time.Hour),
		Resale:       openwifi_source.ResaleAllow,
		ResaleSource: openwifi_source.ResaleExplicit,
	}
}

func scanCafe() []NetworkInfo {
	return []NetworkInfo{{SSID: "Cafe-PRTA", BSSID: "aa:bb:cc:dd:ee:01", Signal: -45, Encryption: "none", Radio: "radio0"}}
}

func TestFindKnownCandidatesAppliesTheVenueRule(t *testing.T) {
	now := time.Now()
	tunneled := openwifi_source.Transport{Tunneled: true, Verified: true}

	t.Run("consented and tunneled is a candidate", func(t *testing.T) {
		m := wiredManager(t, venueCandidate(now), nil, tunneled)
		cand, err := m.findKnownCandidates(scanCafe())
		require.NoError(t, err)
		require.NotNil(t, cand)
		assert.Equal(t, "Cafe-PRTA", cand.SSID)
	})

	t.Run("consented but untunneled is dropped", func(t *testing.T) {
		m := wiredManager(t, venueCandidate(now), nil, openwifi_source.Transport{})
		cand, _ := m.findKnownCandidates(scanCafe())
		assert.Nil(t, cand, "no candidate should survive the transport precondition")
	})

	t.Run("unreachable record is dropped, not assumed", func(t *testing.T) {
		m := wiredManager(t, nil, errors.New("dial tcp: refused"), tunneled)
		cand, _ := m.findKnownCandidates(scanCafe())
		assert.Nil(t, cand, "an unreachable record must not be assumed")
	})

	t.Run("denying record is dropped", func(t *testing.T) {
		rec := venueCandidate(now)
		rec.Resale = openwifi_source.ResaleDeny
		m := wiredManager(t, rec, nil, tunneled)
		cand, _ := m.findKnownCandidates(scanCafe())
		assert.Nil(t, cand, "an explicit deny must not be a candidate")
	})
}

// An entry with no consent_url keeps #1264's behaviour: the operator's
// pre-accepted decision is enough. This is the compatibility half of the
// wiring and a regression here would silently demand a record from every
// existing manifest.
func TestFindKnownCandidatesWithoutConsentURLIsUnchanged(t *testing.T) {
	connector := &MockConnector{}
	connector.On("GetSTASections").Return([]STASection{
		{Name: "upstream_cafe", SSID: "Cafe-PRTA", Device: "radio0", Disabled: true},
	}, nil)
	m := NewUpstreamManager(connector, &MockScanner{}, &MockResellerChecker{}, DefaultUpstreamManagerConfig())
	m.config.ConsentManifest = []ConsentEntry{{Match: "Cafe-PRTA", Consent: ConsentPreAccepted}}
	// No fetcher and no transport source: they must not be consulted at all.
	cand, err := m.findKnownCandidates(scanCafe())
	require.NoError(t, err)
	require.NotNil(t, cand)
	assert.Equal(t, "Cafe-PRTA", cand.SSID)
}
