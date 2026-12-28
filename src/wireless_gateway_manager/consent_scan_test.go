package wireless_gateway_manager

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConsentFromIWScan(t *testing.T) {
	for _, tc := range []struct {
		name           string
		security       string
		wantEncryption string
		manifest       []ConsentEntry
		allowAny       bool
		want           bool
	}{
		{name: "open AP without consent", security: "capability: ESS ShortSlotTime (0x0401)", wantEncryption: "none"},
		{name: "open AP preaccepted", security: "capability: ESS (0x0001)", wantEncryption: "none", manifest: []ConsentEntry{{Match: "ReviewCafe", Consent: ConsentPreAccepted}}, want: true},
		{name: "per session still refused", security: "capability: ESS (0x0001)", wantEncryption: "none", manifest: []ConsentEntry{{Match: "ReviewCafe", Consent: ConsentPerSession}}},
		{name: "explicit open override", security: "capability: ESS (0x0001)", wantEncryption: "none", allowAny: true, want: true},
		{name: "unknown security refused", wantEncryption: "unknown"},
		{name: "empty encryption observation", security: "Encryption:", wantEncryption: "unknown"},
		{name: "malformed capability", security: "capability: ESS (invalid)", wantEncryption: "unknown"},
		{name: "unrecognised encryption value fails closed", security: "Encryption: not-a-cipher", wantEncryption: "not-a-cipher"},
		{name: "truncated capability", security: "capability: ESS ShortSlotTime (0x0401", wantEncryption: "unknown"},
		{name: "unknown not an open override", wantEncryption: "unknown", allowAny: true},
		// 0x1431 has Privacy (bit 4) set: 0x1431 & 0x0010 == 0x0010.
		{name: "privacy capability is protected", security: "capability: ESS Privacy ShortSlotTime (0x1431)", wantEncryption: "WEP", want: true},
		{name: "WPA protected", security: "capability: ESS Privacy (0x0011)\n\tWPA:", wantEncryption: "WPA", want: true},
		{name: "RSN protected", security: "capability: ESS Privacy (0x0011)\n\tRSN:", wantEncryption: "WPA2", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nets := (&Scanner{}).ParseIwinfoOutput([]byte("BSS 02:00:00:00:00:01(on phy0-sta0)\n\tfreq: 2412\n\t"+tc.security+"\n\tsignal: -40.00 dBm\n\tSSID: ReviewCafe\n"), "radio0")
			require.Len(t, nets, 1)
			um := newConsentManager(t, []STASection{{Name: "upstream_cafe", SSID: "ReviewCafe", Device: "radio0", Disabled: true}}, tc.manifest, tc.allowAny)
			candidate, err := um.findCandidates(nets, false, false)
			require.NoError(t, err)
			require.Equal(t, tc.want, candidate != nil)
			require.Equal(t, tc.wantEncryption, nets[0].Encryption)
		})
	}
}
