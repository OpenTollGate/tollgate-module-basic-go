package config_manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// ingressTestIntent is a complete, safe, enabled declaration: a service behind
// the router published on a port that collides with nothing.
func ingressTestIntent() IngressConfig {
	return IngressConfig{
		Enabled: true,
		Service: IngressServiceConfig{
			Hostname:        "home.example.com",
			Provider:        IngressProviderCloudflare,
			WANInterface:    "wan",
			IPVersion:       IngressIPVersionIPv4,
			Protocol:        IngressProtocolTCP,
			ExternalPort:    9443,
			InternalAddress: "192.168.1.50",
			InternalPort:    8096,
			TLS:             IngressTLSNone,
		},
	}
}

// TestIngressIsDisabledByDefault: the whole point of the section is that an
// operator opts IN. A router that never touches ingress publishes nothing, and
// the shipped default must say so in both tables (NewDefaultConfig and the
// schema the board renders) or the two drift apart silently.
func TestIngressIsDisabledByDefault(t *testing.T) {
	if NewDefaultConfig().Ingress.Enabled {
		t.Fatal("NewDefaultConfig().Ingress.Enabled = true, want false: ingress must be opt-in")
	}
	field := schemaFieldByPath("ingress.enabled")
	if field == nil {
		t.Fatal("schema has no ingress.enabled entry")
	}
	if def, ok := field.Default.(bool); !ok || def {
		t.Fatalf("schema ingress.enabled default = %#v, want false", field.Default)
	}
}

// TestIngressSectionIsWalkedByDefaultsParity: the section must NOT be
// omitempty. defaults_parity_test.go skips a whole subtree whose key is absent
// from the shipped JSON, so an omitempty section would have its defaults
// unchecked — the drift this repo's parity test exists to catch.
func TestIngressSectionIsWalkedByDefaultsParity(t *testing.T) {
	raw, err := json.Marshal(NewDefaultConfig())
	if err != nil {
		t.Fatalf("marshal NewDefaultConfig: %v", err)
	}
	var node map[string]interface{}
	if err := json.Unmarshal(raw, &node); err != nil {
		t.Fatalf("unmarshal NewDefaultConfig: %v", err)
	}
	section, ok := node["ingress"].(map[string]interface{})
	if !ok {
		t.Fatal("the shipped default config omits the ingress section: defaults parity cannot see it")
	}
	if _, ok := section["service"].(map[string]interface{}); !ok {
		t.Fatalf("the shipped ingress section omits service: %#v", section)
	}
}

// TestIngressEveryServiceFieldHasAJsonTagAndSchemaEntry: the schema contract
// counts every struct json tag as config surface, and an untagged field is
// invisible to the board AND to the parity tests. Assert the correspondence in
// both directions for the ingress section specifically.
func TestIngressEveryServiceFieldHasAJsonTagAndSchemaEntry(t *testing.T) {
	schemaPaths := collectSchemaKeys(GetConfigSchema(), "")
	for _, want := range []string{
		"ingress", "ingress.enabled",
		"ingress.service", "ingress.service.hostname", "ingress.service.provider",
		"ingress.service.update_url", "ingress.service.wan_interface",
		"ingress.service.ip_version", "ingress.service.protocol",
		"ingress.service.external_port", "ingress.service.internal_address",
		"ingress.service.internal_port", "ingress.service.tls",
	} {
		if _, ok := schemaPaths[want]; !ok {
			t.Errorf("schema has no entry for %q", want)
		}
	}
	structTags := collectJSONTags(reflect.TypeOf(struct {
		Ingress IngressConfig `json:"ingress"`
	}{}), "")
	for tag := range structTags {
		if _, ok := schemaPaths[tag]; !ok {
			t.Errorf("ingress struct has json tag %q with no schema entry", tag)
		}
	}
	if len(structTags) == 0 {
		t.Fatal("collectJSONTags found no ingress tags: the parity assertion is vacuous")
	}
}

// TestIngressProviderEnumMatchesTheSiblingMap: the provider list is the five
// ddns-scripts services conwrt already maps plus custom. Anything else would
// emit an intent the renderer cannot apply.
func TestIngressProviderEnumMatchesTheSiblingMap(t *testing.T) {
	want := []string{"cloudflare", "duckdns", "noip", "dynu", "desec", "custom"}
	got := IngressProviders()
	if len(got) != len(want) {
		t.Fatalf("IngressProviders() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("IngressProviders() = %v, want %v", got, want)
		}
	}
	field := schemaFieldByPath("ingress.service.provider")
	if field == nil || len(field.Enum) != len(want) {
		t.Fatalf("schema ingress.service.provider enum = %#v, want %v", field, want)
	}
}

// TestIngressEnumValuesAreRefusedThroughTheDotPath: an enum field written
// through `config set` must be refused rather than stored. A bad value here is
// an intent a sibling would try to apply.
func TestIngressEnumValuesAreRefusedThroughTheDotPath(t *testing.T) {
	cases := []struct {
		key   string
		value string
	}{
		{"ingress.service.provider", "route53"},
		{"ingress.service.ip_version", "ipv5"},
		{"ingress.service.protocol", "sctp"},
		{"ingress.service.tls", "selfsigned"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			tmp := t.TempDir()
			cm, err := NewConfigManager(tmp+"/config.json", tmp+"/install.json", tmp+"/identities.json")
			if err != nil {
				t.Fatalf("NewConfigManager: %v", err)
			}
			if err := SetDotPath(cm, tc.key, tc.value); err == nil {
				t.Fatalf("SetDotPath(%s, %s) = nil, want a refusal", tc.key, tc.value)
			}
		})
	}
}

// TestIngressIntentValidation: the section's own coherence. Disabled declares
// nothing and is always legal; enabled must be complete, or the renderer gets
// an intent it cannot apply.
func TestIngressIntentValidation(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*IngressConfig)
		wantErr string
	}{
		{"disabled is always legal", func(c *IngressConfig) { *c = IngressConfig{} }, ""},
		{"complete intent is legal", func(c *IngressConfig) {}, ""},
		{"hostname required", func(c *IngressConfig) { c.Service.Hostname = "" }, "hostname"},
		{"hostname must be a hostname", func(c *IngressConfig) { c.Service.Hostname = "not a host" }, "hostname"},
		{"provider required", func(c *IngressConfig) { c.Service.Provider = "" }, "provider"},
		{"unknown provider", func(c *IngressConfig) { c.Service.Provider = "route53" }, "provider"},
		{"custom requires update_url", func(c *IngressConfig) { c.Service.Provider = "custom" }, "update_url"},
		{"custom update_url must be https", func(c *IngressConfig) {
			c.Service.Provider = "custom"
			c.Service.UpdateURL = "http://example.com/update"
		}, "update_url"},
		{"custom with an https update_url is legal", func(c *IngressConfig) {
			c.Service.Provider = "custom"
			c.Service.UpdateURL = "https://example.com/update?host=%s"
		}, ""},
		{"ip_version required", func(c *IngressConfig) { c.Service.IPVersion = "" }, "ip_version"},
		{"protocol required", func(c *IngressConfig) { c.Service.Protocol = "" }, "protocol"},
		{"external_port required", func(c *IngressConfig) { c.Service.ExternalPort = 0 }, "external_port"},
		{"external_port bounded", func(c *IngressConfig) { c.Service.ExternalPort = 70000 }, "external_port"},
		{"internal_address required", func(c *IngressConfig) { c.Service.InternalAddress = "" }, "internal_address"},
		{"internal_port required", func(c *IngressConfig) { c.Service.InternalPort = 0 }, "internal_port"},
		{"internal_port bounded", func(c *IngressConfig) { c.Service.InternalPort = 70000 }, "internal_port"},
		{"tls required", func(c *IngressConfig) { c.Service.TLS = "" }, "tls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			intent := ingressTestIntent()
			tc.mutate(&intent)
			err := ValidateIngressIntent(intent)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateIngressIntent() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateIngressIntent() = nil, want an error naming %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateIngressIntent() = %v, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// TestIngressRailsRefuseAReservedResolvedTarget: the rails are checked on the
// RESOLVED target, so what matters is the port packets actually reach. Every
// port the router's own control surfaces answer on is refused by name.
func TestIngressRailsRefuseAReservedResolvedTarget(t *testing.T) {
	for _, port := range []int{2121, 8090, 8443, 8080, 443} {
		t.Run(itoa(port), func(t *testing.T) {
			in := IngressRailsInput{
				Intent: ingressTestIntent(),
				Target: IngressTarget{Address: "192.168.1.50", Port: port, Resolved: true},
			}
			err := CheckIngressRails(in)
			if err == nil {
				t.Fatalf("a resolved target on :%d must be refused", port)
			}
			if !strings.Contains(err.Error(), itoa(port)) {
				t.Fatalf("refusal %v does not name the port :%d", err, port)
			}
			if reason, ok := IngressReservedPortReason(port); ok && !strings.Contains(err.Error(), reason) {
				t.Fatalf("refusal %v does not name the surface (%q)", err, reason)
			}
		})
	}
}

// TestIngressRailsRefuseAReservedExternalPort: the published port is what the
// outside connects to, so it must not be one the router already answers on.
func TestIngressRailsRefuseAReservedExternalPort(t *testing.T) {
	for _, port := range []int{2121, 8090, 8443, 8080, 443} {
		t.Run(itoa(port), func(t *testing.T) {
			intent := ingressTestIntent()
			intent.Service.ExternalPort = port
			in := IngressRailsInput{
				Intent: intent,
				Target: IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true},
			}
			err := CheckIngressRails(in)
			if err == nil {
				t.Fatalf("publishing on :%d must be refused", port)
			}
			if !strings.Contains(err.Error(), "external_port") || !strings.Contains(err.Error(), itoa(port)) {
				t.Fatalf("refusal %v must name external_port and :%d", err, port)
			}
		})
	}
}

// TestIngressRailsRefuseSharingAnAdminListener: the published service must not
// share a listener with the admin board or LuCI. The check is over the LIVE
// bound listeners, not over the port table, so it survives a moved entry pair.
func TestIngressRailsRefuseSharingAnAdminListener(t *testing.T) {
	intent := ingressTestIntent()
	intent.Service.ExternalPort = 8443
	in := IngressRailsInput{
		Intent: intent,
		Target: IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true},
		Bound:  []IngressBoundListener{{Owner: "uhttpd.admin", Port: 8443}},
	}
	err := CheckIngressRails(in)
	if err == nil {
		t.Fatal("sharing uhttpd.admin's listener must be refused")
	}
	if !strings.Contains(err.Error(), "uhttpd.admin") {
		t.Fatalf("refusal %v must name the listener owner", err)
	}
}

// TestIngressRailsRefuseLoopbackOnlyAdminAccess: a router whose administration
// surfaces answer nothing off the router cannot publish a service at all — the
// operator has already declared that nothing off the router is trusted.
func TestIngressRailsRefuseLoopbackOnlyAdminAccess(t *testing.T) {
	in := IngressRailsInput{
		Intent:      ingressTestIntent(),
		Target:      IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true},
		AdminAccess: AdminAccessLoopback,
	}
	err := CheckIngressRails(in)
	if err == nil {
		t.Fatal("admin_access=loopback-only must refuse ingress")
	}
	if !strings.Contains(err.Error(), AdminAccessLoopback) {
		t.Fatalf("refusal %v must name %s", err, AdminAccessLoopback)
	}
}

// TestIngressRailsRefuseAnUnresolvedOrLoopbackTarget: an address that did not
// resolve, and a target on the router's own loopback, are both refusals — the
// first because nothing was resolved, the second because it is not a service.
func TestIngressRailsRefuseAnUnresolvedOrLoopbackTarget(t *testing.T) {
	cases := []struct {
		name   string
		target IngressTarget
		want   string
	}{
		{"unresolved", IngressTarget{Address: "nowhere.invalid", Resolved: false}, "resolve"},
		{"empty", IngressTarget{Resolved: true}, "resolve"},
		{"loopback v4", IngressTarget{Address: "127.0.0.1", Port: 8096, Resolved: true}, "loopback"},
		{"loopback v6", IngressTarget{Address: "::1", Port: 8096, Resolved: true}, "loopback"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckIngressRails(IngressRailsInput{Intent: ingressTestIntent(), Target: tc.target})
			if err == nil {
				t.Fatalf("target %+v must be refused", tc.target)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal %v must mention %q", err, tc.want)
			}
		})
	}
}

// TestIngressRailsAcceptASafeTargetAndEmitTheIntent: the positive direction, so
// the refusal tests above cannot pass by refusing everything. The emitted
// intent carries the RESOLVED target and an explicit re-check notice.
func TestIngressRailsAcceptASafeTargetAndEmitTheIntent(t *testing.T) {
	in := IngressRailsInput{
		Intent:      ingressTestIntent(),
		Target:      IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true},
		AdminAccess: "both",
	}
	if err := CheckIngressRails(in); err != nil {
		t.Fatalf("a safe target must be accepted: %v", err)
	}
	intent, err := BuildIngressIntent(in.Intent, in.Target)
	if err != nil {
		t.Fatalf("BuildIngressIntent: %v", err)
	}
	if intent.Hostname != "home.example.com" || intent.ExternalPort != 9443 {
		t.Fatalf("emitted intent = %+v", intent)
	}
	if intent.Target.Address != "192.168.1.50" || intent.Target.Port != 8096 || !intent.Target.Resolved {
		t.Fatalf("emitted intent carries an unresolved target: %+v", intent.Target)
	}
	if intent.Version != IngressIntentVersion {
		t.Fatalf("intent version = %d, want %d", intent.Version, IngressIntentVersion)
	}
	if !strings.Contains(intent.Recheck, "re-check") {
		t.Fatalf("the intent must carry the apply-time re-check notice, got %q", intent.Recheck)
	}
	// The notice must be a property of the type, not of one caller's string.
	if !strings.Contains(IngressRecheckNotice, "re-check") {
		t.Fatalf("IngressRecheckNotice = %q", IngressRecheckNotice)
	}
}

// TestIngressRailsRefuseWhenDisabled: a disabled declaration emits nothing. The
// refusal is explicit rather than an empty intent a sibling might apply.
func TestIngressRailsRefuseWhenDisabled(t *testing.T) {
	in := IngressRailsInput{
		Intent: IngressConfig{},
		Target: IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true},
	}
	err := CheckIngressRails(in)
	if err == nil {
		t.Fatal("a disabled declaration must refuse rather than emit")
	}
	if !strings.Contains(err.Error(), "enabled") {
		t.Fatalf("refusal %v must name enabled", err)
	}
}

// TestIngressEnabledRequiresConfirmation: enabling public ingress is a
// connectivity change with the same class of consequence as mining.enabled, so
// every write surface must require an explicit operator confirmation.
func TestIngressEnabledRequiresConfirmation(t *testing.T) {
	field := schemaFieldByPath("ingress.enabled")
	if field == nil || !field.ConfirmationRequired {
		t.Fatalf("ingress.enabled must require confirmation: %#v", field)
	}
}

// TestUpgradeCannotEnableIngress: an upgrade or reinstall writes a config that
// never declared ingress, and the loader must leave it disabled. A legacy file
// has no ingress key at all; a half-written one has the section without
// enabled. Both must land on false.
func TestUpgradeCannotEnableIngress(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "legacy config with no ingress key",
			body: `{
				"config_version": "v0.0.7",
				"log_level": "debug",
				"metric": "milliseconds",
				"step_size": 60000,
				"show_setup": false,
				"accepted_mints": [{"url": "https://mint.example.com", "min_balance": 64,
					"balance_tolerance_percent": 10, "payout_interval_seconds": 60,
					"min_payout_amount": 128, "price_per_step": 1, "price_unit": "sat",
					"purchase_min_steps": 1}],
				"profit_share": [{"factor": 1.0, "identity": "owner"}]
			}`,
		},
		{
			name: "current config with the section but no enabled key",
			body: `{
				"config_version": "v0.0.11",
				"log_level": "info",
				"metric": "bytes",
				"step_size": 22020096,
				"show_setup": true,
				"reseller_mode": true,
				"accepted_mints": [{"url": "https://mint.example.com", "min_balance": 64,
					"balance_tolerance_percent": 10, "payout_interval_seconds": 60,
					"min_payout_amount": 128, "price_per_step": 1, "price_unit": "sat",
					"purchase_min_steps": 1}],
				"profit_share": [{"factor": 1.0, "identity": "owner"}],
				"ingress": {"service": {"hostname": "home.example.com"}}
			}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			path := filepath.Join(tmp, "config.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
				t.Fatalf("write config: %v", err)
			}
			cfg, err := EnsureDefaultConfig(path)
			if err != nil {
				t.Fatalf("EnsureDefaultConfig: %v", err)
			}
			if cfg.Ingress.Enabled {
				t.Fatalf("an upgrade enabled ingress: %+v", cfg.Ingress)
			}
			if cfg.Ingress.Service.ExternalPort != 0 || cfg.Ingress.Service.InternalPort != 0 {
				t.Fatalf("an upgrade invented publish ports: %+v", cfg.Ingress.Service)
			}
		})
	}
}

// TestIngressIntentCarriesNoSecret: the intent is handed to a sibling and may
// be logged or rendered. Nothing in it may be a credential — the operator's
// ddns password stays in the renderer's own protected storage.
func TestIngressIntentCarriesNoSecret(t *testing.T) {
	in := IngressRailsInput{
		Intent: ingressTestIntent(),
		Target: IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true},
	}
	intent, err := BuildIngressIntent(in.Intent, in.Target)
	if err != nil {
		t.Fatalf("BuildIngressIntent: %v", err)
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		t.Fatalf("marshal intent: %v", err)
	}
	for _, forbidden := range []string{"password", "token", "secret", "username"} {
		if strings.Contains(strings.ToLower(string(raw)), forbidden) {
			t.Fatalf("the emitted intent carries %q: %s", forbidden, raw)
		}
	}
}

// itoa keeps the table-driven subtests readable without pulling strconv into
// every call site.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
