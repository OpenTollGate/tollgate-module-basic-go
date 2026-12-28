package cli

import (
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCLIServerUpstreamScanSurfacesFirmwareRisk(t *testing.T) {
	connector := &MockCLIConnector{}
	scanner := &MockCLIScanner{}
	scanner.On("ScanAllRadios").Return([]wireless_gateway_manager.NetworkInfo{
		{
			SSID:       "Cafe",
			Signal:     -50,
			Encryption: "psk2",
			Radio:      "radio0",
			BSSID:      "94:83:c4:00:00:01",
			FirmwareRisk: &wireless_gateway_manager.FirmwareRisk{
				Vendor:       "GL.iNet",
				LikelyDriver: "mt_wifi",
				AdvisoryURL:  "https://example.invalid/advisory",
			},
		},
	}, nil)
	s := newTestCLIServer(connector, scanner)

	resp := s.processCommand(CLIMessage{Command: "upstream", Args: []string{"scan"}})
	require.True(t, resp.Success, resp.Error)

	nets, ok := resp.Data.([]UpstreamNetwork)
	require.True(t, ok)
	require.Len(t, nets, 1)
	require.NotNil(t, nets[0].FirmwareRisk)
	assert.Equal(t, "GL.iNet", nets[0].FirmwareRisk.Vendor)
}

func TestJoinedAPRiskIsScopedToTheJoinedBSSID(t *testing.T) {
	risk := &wireless_gateway_manager.FirmwareRisk{Vendor: "GL.iNet", LikelyDriver: "mt_wifi"}
	networks := []wireless_gateway_manager.NetworkInfo{
		{BSSID: "94:83:c4:00:00:01", SSID: "Neighbour", FirmwareRisk: risk},
		{BSSID: "aa:bb:cc:00:00:01", SSID: "Joined"},
	}

	// The hint belongs to the neighbour, not to the AP the join landed on.
	assert.Nil(t, joinedAPRisk(networks, "aa:bb:cc:00:00:01"))
	assert.Same(t, risk, joinedAPRisk(networks, "94:83:c4:00:00:01"))

	// An unknown or empty BSSID never produces a hint.
	assert.Nil(t, joinedAPRisk(networks, "11:22:33:00:00:01"))
	assert.Nil(t, joinedAPRisk(networks, ""))
}
