package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type explainFetcher struct {
	rec *openwifi_source.ConsentRecord
	err error
}

func (f explainFetcher) Record(context.Context, string) (*openwifi_source.ConsentRecord, error) {
	return f.rec, f.err
}

type explainTransport struct {
	tr openwifi_source.Transport
}

func (t explainTransport) TransportFor(string) openwifi_source.Transport { return t.tr }

// explainServer builds a CLIServer whose manager has the venue dependencies
// wired, which is what the daemon does in main.go.
func explainServer(t *testing.T, rec *openwifi_source.ConsentRecord, fetchErr error, tr openwifi_source.Transport) *CLIServer {
	t.Helper()
	um := wireless_gateway_manager.NewUpstreamManager(nil, nil, nil, wireless_gateway_manager.DefaultUpstreamManagerConfig())
	um.SetVenueConsent(explainFetcher{rec: rec, err: fetchErr}, explainTransport{tr: tr})
	return &CLIServer{upstreamManager: um, startTime: time.Now()}
}

func addVenue(t *testing.T, um *wireless_gateway_manager.UpstreamManager, entry wireless_gateway_manager.ConsentEntry) {
	t.Helper()
	um.SetVenueManifestForTest([]wireless_gateway_manager.ConsentEntry{entry})
}

func venueRecord(now time.Time, value openwifi_source.ResalePolicy) *openwifi_source.ConsentRecord {
	return &openwifi_source.ConsentRecord{
		SSID:         "Cafe-PRTA",
		Expires:      now.Add(time.Hour),
		Resale:       value,
		ResaleSource: openwifi_source.ResaleExplicit,
	}
}

func TestHandleUpstreamExplain(t *testing.T) {
	now := time.Now()
	entry := wireless_gateway_manager.ConsentEntry{
		Match:      "Cafe-PRTA",
		Consent:    wireless_gateway_manager.ConsentPreAccepted,
		ConsentURL: "https://consent.bench/consent.json",
		Tunnel:     "wg-cafe",
	}
	tunneled := openwifi_source.Transport{Tunneled: true, Verified: true}

	t.Run("consented and tunneled is admitted", func(t *testing.T) {
		s := explainServer(t, venueRecord(now, openwifi_source.ResaleAllow), nil, tunneled)
		addVenue(t, s.upstreamManager, entry)

		resp := s.handleUpstreamExplain([]string{"Cafe-PRTA"})
		require.True(t, resp.Success, resp.Error)
		data := resp.Data.(map[string]interface{})
		assert.Equal(t, true, data["admitted"])
		assert.Equal(t,
			"venue-consent:"+string(openwifi_source.ReasonConsentAllowed), data["reason"])
	})

	t.Run("consented but untunneled is refused with the tunnel reason", func(t *testing.T) {
		s := explainServer(t, venueRecord(now, openwifi_source.ResaleAllow), nil, openwifi_source.Transport{})
		addVenue(t, s.upstreamManager, entry)

		data := s.handleUpstreamExplain([]string{"Cafe-PRTA"}).Data.(map[string]interface{})
		assert.Equal(t, false, data["admitted"])
		assert.Equal(t, string(openwifi_source.ReasonNoTunnel), data["reason"])
	})

	t.Run("unreachable record is refused, not assumed", func(t *testing.T) {
		s := explainServer(t, nil, errors.New("dial tcp: connection refused"), tunneled)
		addVenue(t, s.upstreamManager, entry)

		data := s.handleUpstreamExplain([]string{"Cafe-PRTA"}).Data.(map[string]interface{})
		assert.Equal(t, false, data["admitted"])
		assert.Equal(t, "consent-unavailable", data["reason"])
	})

	t.Run("a denying record is refused", func(t *testing.T) {
		s := explainServer(t, venueRecord(now, openwifi_source.ResaleDeny), nil, tunneled)
		addVenue(t, s.upstreamManager, entry)

		data := s.handleUpstreamExplain([]string{"Cafe-PRTA"}).Data.(map[string]interface{})
		assert.Equal(t, false, data["admitted"])
		assert.Equal(t, string(openwifi_source.ReasonResaleDenied), data["reason"])
	})

	t.Run("an undeclared venue is refused", func(t *testing.T) {
		s := explainServer(t, venueRecord(now, openwifi_source.ResaleAllow), nil, tunneled)
		addVenue(t, s.upstreamManager, entry)

		data := s.handleUpstreamExplain([]string{"Somewhere-Else"}).Data.(map[string]interface{})
		assert.Equal(t, false, data["admitted"])
		assert.Equal(t, "no-consent-entry", data["reason"])
	})

	t.Run("requires an ssid", func(t *testing.T) {
		resp := explainServer(t, nil, nil, tunneled).handleUpstreamExplain(nil)
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Error, "SSID")
	})
}
