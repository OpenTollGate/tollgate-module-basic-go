package mptcp_bonding

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func proxyFixture() *Config {
	c := validConfig()
	c.TproxyPort = 1082
	c.SocksPort = 1081
	return c
}

func TestXrayConfigRendersTproxyAndMptcp(t *testing.T) {
	c := proxyFixture()
	peer := Peer{ID: "peer-a", Endpoint: "203.0.113.10:65101", Method: "chacha20-ietf-poly1305"}
	raw, err := c.XrayConfig(peer, "fixture-credential")
	if err != nil {
		t.Fatalf("XrayConfig: %v", err)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("rendered config is not JSON: %v\n%s", err, raw)
	}

	inbounds, _ := doc["inbounds"].([]interface{})
	if len(inbounds) != 2 {
		t.Fatalf("want TPROXY + SOCKS inbounds, got %d", len(inbounds))
	}
	tproxy, _ := inbounds[0].(map[string]interface{})
	if tproxy["protocol"] != "dokodemo-door" || tproxy["port"].(float64) != 1082 {
		t.Errorf("TPROXY inbound wrong: %#v", tproxy)
	}
	settings, _ := tproxy["settings"].(map[string]interface{})
	if settings["followRedirect"] != true || settings["network"] != "tcp" {
		t.Errorf("dokodemo-door settings must follow redirects over TCP: %#v", settings)
	}
	stream, _ := tproxy["streamSettings"].(map[string]interface{})
	sockopt, _ := stream["sockopt"].(map[string]interface{})
	if sockopt["tproxy"] != "tproxy" {
		t.Errorf("TPROXY inbound must set sockopt.tproxy=tproxy: %#v", sockopt)
	}

	socks, _ := inbounds[1].(map[string]interface{})
	if socks["protocol"] != "socks" || socks["listen"] != "127.0.0.1" || socks["port"].(float64) != 1081 {
		t.Errorf("SOCKS inbound must bind loopback only: %#v", socks)
	}

	outbounds, _ := doc["outbounds"].([]interface{})
	if len(outbounds) != 1 {
		t.Fatalf("want one outbound, got %d", len(outbounds))
	}
	out := outbounds[0].(map[string]interface{})
	if out["protocol"] != "shadowsocks" {
		t.Fatalf("outbound must speak Shadowsocks to the bond server: %#v", out)
	}
	osettings := out["settings"].(map[string]interface{})
	servers := osettings["servers"].([]interface{})
	srv := servers[0].(map[string]interface{})
	if srv["address"] != "203.0.113.10" || srv["port"].(float64) != 65101 ||
		srv["method"] != "chacha20-ietf-poly1305" || srv["password"] != "fixture-credential" {
		t.Errorf("server settings wrong: %#v", srv)
	}
	ostream := out["streamSettings"].(map[string]interface{})
	osock := ostream["sockopt"].(map[string]interface{})
	if osock["tcpMptcp"] != true {
		t.Errorf("outbound must enable tcpMptcp so subflows use the registered endpoints: %#v", osock)
	}
}

func TestXrayConfigDefaultsPortsAndMethod(t *testing.T) {
	c := validConfig()
	c.TproxyPort = 0
	c.SocksPort = 0
	raw, err := c.XrayConfig(Peer{Endpoint: "203.0.113.10:65101"}, "fixture")
	if err != nil {
		t.Fatalf("XrayConfig: %v", err)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	inbounds := doc["inbounds"].([]interface{})
	if inbounds[0].(map[string]interface{})["port"].(float64) != 1082 {
		t.Error("default tproxy_port must be 1082")
	}
	if inbounds[1].(map[string]interface{})["port"].(float64) != 1081 {
		t.Error("default socks_port must be 1081")
	}
	out := doc["outbounds"].([]interface{})[0].(map[string]interface{})
	srv := out["settings"].(map[string]interface{})["servers"].([]interface{})[0].(map[string]interface{})
	if srv["method"] != DefaultMethod {
		t.Errorf("missing method must default to %q, got %v", DefaultMethod, srv["method"])
	}
}

func TestXrayConfigRejectsEmptyCredential(t *testing.T) {
	c := proxyFixture()
	if _, err := c.XrayConfig(Peer{Endpoint: "203.0.113.10:65101"}, ""); err == nil {
		t.Fatal("an empty credential must be refused")
	}
	if _, err := c.XrayConfig(Peer{Endpoint: "not-host-port"}, "fixture"); err == nil {
		t.Fatal("an endpoint without host:port must be refused")
	}
	if _, err := (*Config)(nil).XrayConfig(Peer{Endpoint: "203.0.113.10:65101"}, "fixture"); err == nil {
		t.Fatal("a nil config must be refused")
	}
}

func TestXrayApplierInstalls0600BacksUpAndRestarts(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	backupPath := filepath.Join(dir, "backup.json")
	markerPath := filepath.Join(dir, "owned")
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(configPath, []byte(`{"preexisting":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var commands []string
	runner := func(_ context.Context, command, stdin string, env []string) error {
		commands = append(commands, command)
		if stdin != "" {
			t.Errorf("credential must not be passed on stdin either, got %q", stdin)
		}
		return nil
	}
	applier := &XrayApplier{
		cfg:            proxyFixture(),
		ConfigPath:     configPath,
		Binary:         "xray",
		RestartCommand: "restart-xray",
		StopCommand:    "stop-xray",
		MarkerPath:     markerPath,
		BackupPath:     backupPath,
		StatePath:      statePath,
		Runner:         runner,
	}
	peer := Peer{ID: "peer-a", Endpoint: "203.0.113.10:65101", Method: "chacha20-ietf-poly1305"}
	if err := applier.Start(context.Background(), peer, "fixture-credential"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(commands) != 2 {
		t.Fatalf("want validate + restart, got %v", commands)
	}
	if !strings.Contains(commands[0], "run -test -c") || !strings.Contains(commands[0], "xray") {
		t.Errorf("first command must validate config, got %q", commands[0])
	}
	if commands[1] != "restart-xray" {
		t.Errorf("second command must restart service, got %q", commands[1])
	}

	st, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("proxy config must be 0600 (contains credential), got %o", st.Mode().Perm())
	}
	installed, _ := os.ReadFile(configPath)
	if !strings.Contains(string(installed), "fixture-credential") {
		t.Error("installed config must carry the credential (root-only file)")
	}
	orig, err := os.ReadFile(backupPath)
	if err != nil || string(orig) != `{"preexisting":true}` {
		t.Errorf("pre-existing config must be backed up, err=%v got=%q", err, orig)
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Errorf("ownership marker must be written: %v", err)
	}
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(state), "fixture-credential") {
		t.Error("active selection state must never contain the credential")
	}

	if err := applier.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if commands[len(commands)-1] != "stop-xray" {
		t.Errorf("Stop must run stop command, got %q", commands)
	}
	// Stop on a peer switch leaves config + backup + marker in place.
	if _, err := os.Stat(backupPath); err != nil {
		t.Error("Stop must not discard the operator backup during a peer switch")
	}
}

func TestXrayApplierFailedValidationLeavesExistingConfig(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"original":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := func(_ context.Context, command, _ string, _ []string) error {
		if strings.Contains(command, "run -test") {
			return errors.New("configuration rejected")
		}
		t.Fatalf("restart must not run after failed validation: %q", command)
		return nil
	}
	applier := &XrayApplier{
		cfg:            proxyFixture(),
		ConfigPath:     configPath,
		Binary:         "xray",
		MarkerPath:     filepath.Join(dir, "owned"),
		BackupPath:     filepath.Join(dir, "backup.json"),
		RestartCommand: "restart-xray",
		Runner:         runner,
	}
	err := applier.Start(context.Background(), Peer{Endpoint: "203.0.113.10:65101"}, "fixture")
	if err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Fatalf("want validation failure, got %v", err)
	}
	got, _ := os.ReadFile(configPath)
	if string(got) != `{"original":true}` {
		t.Errorf("a failed validation must leave the live config untouched, got %q", got)
	}
	if _, err := os.Stat(applier.MarkerPath); !os.IsNotExist(err) {
		t.Error("a failed validation must not claim ownership")
	}
}

func TestXrayApplierEnablesOpenWrtXrayServiceAndCleanupRestoresIt(t *testing.T) {
	dir := t.TempDir()
	var commands []string
	runner := func(_ context.Context, command, _ string, _ []string) error {
		commands = append(commands, command)
		return nil
	}
	applier := &XrayApplier{
		cfg:                  proxyFixture(),
		ConfigPath:           filepath.Join(dir, "config.json"),
		Binary:               "xray",
		RestartCommand:       "restart-xray",
		StopCommand:          "stop-xray",
		MarkerPath:           filepath.Join(dir, "owned"),
		BackupPath:           filepath.Join(dir, "backup.json"),
		StatePath:            filepath.Join(dir, "state.json"),
		Runner:               runner,
		ManageOpenWrtService: true,
	}
	if err := applier.Start(context.Background(), Peer{Endpoint: "203.0.113.10:65101"}, "fixture"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(commands) != 3 {
		t.Fatalf("want validate + enable + restart, got %v", commands)
	}
	enable := commands[1]
	for _, want := range []string{
		"/etc/config/xray",
		DefaultProxyXrayEnabledStatePath,
		"uci -q get xray.enabled.enabled",
		"uci set xray.enabled.enabled=1",
		"uci commit xray",
	} {
		if !strings.Contains(enable, want) {
			t.Errorf("enable command missing %q:\n%s", want, enable)
		}
	}
	if commands[2] != "restart-xray" {
		t.Errorf("restart must run after enabling, got %q", commands[2])
	}
	cleanup := ProxyCleanupScript()
	for _, want := range []string{DefaultProxyXrayEnabledStatePath, `uci set xray.enabled.enabled="$prev"`, "uci commit xray"} {
		if !strings.Contains(cleanup, want) {
			t.Errorf("cleanup must restore prior xray UCI enabled state (%q missing):\n%s", want, cleanup)
		}
	}
}

func TestProxyPrerequisitesNameXrayAndTproxy(t *testing.T) {
	got := strings.Join(ProxyPrerequisites(), ",")
	if !strings.Contains(got, "xray-core") || !strings.Contains(got, "kmod-nft-tproxy") {
		t.Fatalf("proxy prerequisites must name xray-core and kmod-nft-tproxy, got %v", ProxyPrerequisites())
	}
}

func TestProxyCleanupScriptIsGuardedByIdentity(t *testing.T) {
	s := ProxyCleanupScript()
	for _, want := range []string{
		DefaultProxyMarkerPath,
		DefaultXrayConfigPath,
		DefaultProxyBackupPath,
		"/etc/init.d/xray stop",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("proxy cleanup script missing %q:\n%s", want, s)
		}
	}
	if !strings.Contains(FlushScript(), DefaultProxyMarkerPath) {
		t.Error("FlushScript must clean up the module-owned proxy config on disable")
	}
}
