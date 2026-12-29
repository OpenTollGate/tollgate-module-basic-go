package wireless_gateway_manager

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdvisoryTableIsValid is the fence on the shipped table. The lookup is
// deliberately fail-soft at runtime (a malformed table must not panic a router
// daemon), so this test is what keeps the table honest: it must parse, every
// row must be usable, and no OUI may be claimed twice.
func TestAdvisoryTableIsValid(t *testing.T) {
	rows, err := parseAdvisories(advisoriesJSON)
	require.NoError(t, err)
	require.NotEmpty(t, rows)

	idx, err := buildAdvisoryIndex(rows)
	require.NoError(t, err)
	require.NotEmpty(t, idx)

	for _, row := range rows {
		assert.NotEmpty(t, row.ID, "row needs an id")
		assert.NotEmpty(t, row.Vendor, "%s needs a vendor", row.ID)
		assert.NotEmpty(t, row.LikelyDriver, "%s needs likely_driver", row.ID)
		assert.NotEmpty(t, row.AffectedVersions, "%s needs affected_versions", row.ID)
		assert.NotEmpty(t, row.Confidence, "%s needs a confidence", row.ID)
		assert.NotEmpty(t, row.Source, "%s needs a source for the vendor mapping", row.ID)
		assert.True(t, strings.HasPrefix(row.AdvisoryURL, "https://"),
			"%s advisory_url must be https, got %q", row.ID, row.AdvisoryURL)
		assert.True(t, strings.HasPrefix(row.OpenWrtURL, "https://"),
			"%s openwrt_url must be https, got %q", row.ID, row.OpenWrtURL)

		for _, raw := range row.OUIs {
			assert.Equal(t, raw, NormalizeOUI(raw),
				"%s: OUI %q must be stored in canonical AA:BB:CC form", row.ID, raw)
		}
	}
}

func TestNormalizeOUI(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"colon", "94:83:c4:12:34:56", "94:83:C4"},
		{"uppercase", "94:83:C4:12:34:56", "94:83:C4"},
		{"hyphen", "94-83-c4-12-34-56", "94:83:C4"},
		{"bare", "9483c4123456", "94:83:C4"},
		{"prefix only", "94:83:C4", "94:83:C4"},
		{"whitespace", "  94:83:c4:12:34:56  ", "94:83:C4"},
		{"empty", "", ""},
		{"too few octets", "94:83", ""},
		{"short bare", "9483", ""},
		{"not hex", "zz:83:c4:12:34:56", ""},
		{"odd length octet", "9:83:c4", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeOUI(tt.input))
		})
	}
}

func TestAssessRisk(t *testing.T) {
	t.Run("known vendor prefix yields a hint", func(t *testing.T) {
		risk := AssessRisk(NetworkInfo{BSSID: "94:83:c4:00:00:01", SSID: "Cafe"})
		require.NotNil(t, risk)
		assert.Equal(t, "GL.iNet", risk.Vendor)
		assert.Equal(t, "mt_wifi", risk.LikelyDriver)
		assert.Equal(t, BasisOUI, risk.Basis)
		assert.Equal(t, "low", risk.Confidence)
		assert.NotEmpty(t, risk.AdvisoryLine())
	})

	t.Run("unknown vendor prefix yields nothing", func(t *testing.T) {
		assert.Nil(t, AssessRisk(NetworkInfo{BSSID: "aa:bb:cc:dd:ee:ff"}))
	})

	t.Run("unparseable BSSID yields nothing", func(t *testing.T) {
		assert.Nil(t, AssessRisk(NetworkInfo{BSSID: "not-a-mac"}))
		assert.Nil(t, AssessRisk(NetworkInfo{}))
	})

	t.Run("TollGate peers are never flagged", func(t *testing.T) {
		// A peer runs OpenWrt, which the advisory names as the fix. The prefix
		// would otherwise match: this pins the suppression, not the lookup.
		assert.Nil(t, AssessRisk(NetworkInfo{
			BSSID:      "94:83:c4:00:00:01",
			IsTollGate: true,
		}))
	})
}

func TestBuildNetworkInfoAttachesRisk(t *testing.T) {
	s := &Scanner{}
	n := s.buildNetworkInfo("94:83:c4:00:00:01", "Cafe", -60, "WPA2 PSK (CCMP)", "radio0", nil)
	require.NotNil(t, n.FirmwareRisk)
	assert.Equal(t, "GL.iNet", n.FirmwareRisk.Vendor)

	unknown := s.buildNetworkInfo("aa:bb:cc:00:00:01", "Other", -70, "none", "radio0", nil)
	assert.Nil(t, unknown.FirmwareRisk)
}

func TestMergeScanResultsDropsRiskForTollGatePeer(t *testing.T) {
	// The iwinfo pass sees only the vendor prefix and attaches a hint; the iw
	// pass then identifies a TollGate vendor element for the same BSSID. The
	// merged record must not carry the hint forwards.
	base := []NetworkInfo{{
		BSSID:        "94:83:c4:00:00:01",
		SSID:         "Peer",
		FirmwareRisk: AssessRisk(NetworkInfo{BSSID: "94:83:c4:00:00:01"}),
	}}
	require.NotNil(t, base[0].FirmwareRisk)

	extra := []NetworkInfo{{
		BSSID:      "94:83:c4:00:00:01",
		SSID:       "Peer",
		IsTollGate: true,
	}}

	merged := mergeScanResults(base, extra)
	require.Len(t, merged, 1)
	assert.True(t, merged[0].IsTollGate)
	assert.Nil(t, merged[0].FirmwareRisk)
}

func TestFirmwareRiskAdvisoryLineIsALikelihood(t *testing.T) {
	risk := AssessRisk(NetworkInfo{BSSID: "94:83:c4:00:00:01"})
	require.NotNil(t, risk)
	line := risk.AdvisoryLine()
	assert.Contains(t, line, "likely")
	assert.Contains(t, line, risk.AdvisoryURL)
	assert.Contains(t, line, risk.OpenWrtURL)
	// The wording must never claim a confirmed finding from a prefix match.
	assert.NotContains(t, line, "vulnerable")
}
