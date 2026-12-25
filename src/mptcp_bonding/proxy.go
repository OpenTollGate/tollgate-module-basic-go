// Generic LAN-client transport for the MPTCP bond.
//
// The bond is proxy-terminated: LAN traffic is steered with nftables TPROXY
// into a local proxy, and that proxy dials the de-aggregation peer over an
// MPTCP socket. Keeping the transport inside the module makes the documented
// configuration turnkey: enabling mptcp_bonding is enough to bring up the
// endpoints, policy routes, steering chain and proxy.
//
// The default transport is Xray-core, which is packaged for OpenWrt, speaks
// the Shadowsocks AEAD protocols the bond server uses, supports TPROXY
// inbounds (IP_TRANSPARENT) and exposes Go's SetMultipathTCP dialer option
// (`tcpMptcp`). Operators who already run a different MPTCP proxy can still
// set `mptcp_bonding.apply_command`; the Xray path is used only when that
// override is empty.
//
// SECRETS: the peer credential is written only into the proxy's 0600 config
// file (root-only) and is never embedded in a shell script, environment
// variable, log line or the public active-selection state file.
package mptcp_bonding

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// DefaultXrayConfigPath is where Xray's OpenWrt package reads its config.
	DefaultXrayConfigPath = "/etc/xray/config.json"
	// DefaultXrayBinary is resolved through PATH (normally /usr/bin/xray).
	DefaultXrayBinary = "xray"
	// DefaultProxyMarkerPath records that the module owns the proxy config so
	// a disable can safely remove it without clobbering an operator's own
	// Xray setup.
	DefaultProxyMarkerPath = "/etc/tollgate/mptcp-proxy-owned"
	// DefaultProxyBackupPath holds the pre-existing config, if any, while the
	// bond owns the proxy config.
	DefaultProxyBackupPath = "/etc/tollgate/mptcp-proxy-backup.json"
	// DefaultProxyXrayEnabledStatePath records the pre-bond xray UCI
	// `enabled` value so disabling the bond restores the operator's choice.
	DefaultProxyXrayEnabledStatePath = "/etc/tollgate/mptcp-proxy-xray-enabled"
	// DefaultProxyRestartCommand restarts the stock OpenWrt xray service,
	// falling back to systemd/service on non-OpenWrt hosts. It is a shell
	// command because the applier already uses the injected CommandRunner.
	DefaultProxyRestartCommand = `if [ -x /etc/init.d/xray ]; then /etc/init.d/xray restart; ` +
		`elif command -v systemctl >/dev/null 2>&1 && systemctl list-unit-files xray.service >/dev/null 2>&1; then systemctl restart xray; ` +
		`elif command -v service >/dev/null 2>&1; then service xray restart; ` +
		`else echo "mptcp_bonding: no xray service found (install xray-core)" >&2; exit 1; fi`
	// DefaultProxyStopCommand stops the service during a peer switch.
	DefaultProxyStopCommand = `if [ -x /etc/init.d/xray ]; then /etc/init.d/xray stop >/dev/null 2>&1 || true; ` +
		`elif command -v systemctl >/dev/null 2>&1; then systemctl stop xray >/dev/null 2>&1 || true; fi`
)

// ProxyPrerequisites lists the packages the default turnkey transport needs on
// OpenWrt. They are optional for the endpoint-only seam (an operator using
// apply_command supplies their own transport), which is why they are declared
// separately from PrerequisitePackages.
func ProxyPrerequisites() []string {
	return []string{"xray-core", "kmod-nft-tproxy"}
}

// XrayConfig renders the proxy configuration for one active peer.
//
// It is pure: no files are read or written, so the exact JSON is unit-testable.
// The returned bytes contain the peer credential; callers must write them only
// to a root-only (0600) file and never log them.
func (c *Config) XrayConfig(peer Peer, credential string) ([]byte, error) {
	if c == nil || !c.Enabled {
		return nil, fmt.Errorf("mptcp_bonding: bond is disabled")
	}
	if strings.TrimSpace(credential) == "" {
		return nil, fmt.Errorf("mptcp_bonding: peer %q has an empty credential", peer.ID)
	}
	host, portStr, err := net.SplitHostPort(peer.Endpoint)
	if err != nil || host == "" {
		return nil, fmt.Errorf("mptcp_bonding: peer endpoint %q must be host:port", peer.Endpoint)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("mptcp_bonding: peer endpoint %q has an invalid port", peer.Endpoint)
	}
	method := strings.TrimSpace(peer.Method)
	if method == "" {
		method = strings.TrimSpace(c.Method)
	}
	if method == "" {
		method = DefaultMethod
	}

	tproxyPort := c.TproxyPort
	if tproxyPort == 0 {
		tproxyPort = 1082
	}
	socksPort := c.SocksPort
	if socksPort == 0 {
		socksPort = 1081
	}

	cfg := map[string]interface{}{
		"log": map[string]interface{}{
			"loglevel": "warning",
		},
		"inbounds": []interface{}{
			map[string]interface{}{
				"tag":      "mptcp-tproxy",
				"listen":   "0.0.0.0",
				"port":     tproxyPort,
				"protocol": "dokodemo-door",
				"settings": map[string]interface{}{
					"network":        "tcp",
					"address":        "0.0.0.0",
					"followRedirect": true,
				},
				"streamSettings": map[string]interface{}{
					"sockopt": map[string]interface{}{
						"tproxy": "tproxy",
					},
				},
			},
			map[string]interface{}{
				"tag":      "mptcp-socks",
				"listen":   "127.0.0.1",
				"port":     socksPort,
				"protocol": "socks",
				"settings": map[string]interface{}{
					"auth": "noauth",
					"udp":  false,
				},
			},
		},
		"outbounds": []interface{}{
			map[string]interface{}{
				"tag":      "bond",
				"protocol": "shadowsocks",
				"settings": map[string]interface{}{
					"servers": []interface{}{
						map[string]interface{}{
							"address":  host,
							"port":     port,
							"method":   method,
							"password": credential,
						},
					},
				},
				"streamSettings": map[string]interface{}{
					"sockopt": map[string]interface{}{
						// Go's dialer: create the socket with IPPROTO_MPTCP.
						// The kernel then creates the additional subflows from
						// the endpoints registered in ApplyScript.
						"tcpMptcp": true,
					},
				},
			},
		},
	}
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("mptcp_bonding: rendering xray config: %w", err)
	}
	return out, nil
}

// XrayApplier owns the proxy config and service lifecycle for a bond.
//
// It implements TransportApplier, so the rehomer can switch peers without
// knowing how the transport is executed. The zero value is not ready; use
// NewXrayApplier.
type XrayApplier struct {
	cfg *Config

	ConfigPath     string
	Binary         string
	RestartCommand string
	StopCommand    string
	MarkerPath     string
	BackupPath     string
	StatePath      string
	Runner         CommandRunner
	// ManageOpenWrtService enables the stock OpenWrt xray service via UCI
	// before restarting it. The xray-core package ships disabled by default
	// (`xray.enabled.enabled=0`), so without this `restart` is a no-op. The
	// operator's previous enabled state is recorded and restored on disable.
	ManageOpenWrtService bool
}

// NewXrayApplier returns an applier for cfg using the stock Xray paths.
func NewXrayApplier(cfg *Config) *XrayApplier {
	return &XrayApplier{
		cfg:                  cfg,
		ConfigPath:           DefaultXrayConfigPath,
		Binary:               DefaultXrayBinary,
		RestartCommand:       DefaultProxyRestartCommand,
		StopCommand:          DefaultProxyStopCommand,
		MarkerPath:           DefaultProxyMarkerPath,
		BackupPath:           DefaultProxyBackupPath,
		StatePath:            DefaultStatePath,
		ManageOpenWrtService: true,
	}
}

// Start renders the proxy config for peer, validates it, installs it 0600 and
// restarts the proxy service. The credential is never passed on a command line
// or in the environment.
func (a *XrayApplier) Start(ctx context.Context, peer Peer, credential string) error {
	if a == nil || a.cfg == nil {
		return fmt.Errorf("mptcp_bonding: xray applier has no config")
	}
	desired, err := a.cfg.XrayConfig(peer, credential)
	if err != nil {
		return err
	}
	configPath := a.pathOr(a.ConfigPath, DefaultXrayConfigPath)
	binary := a.pathOr(a.Binary, DefaultXrayBinary)
	markerPath := a.pathOr(a.MarkerPath, DefaultProxyMarkerPath)
	backupPath := a.pathOr(a.BackupPath, DefaultProxyBackupPath)

	dir := filepath.Dir(configPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mptcp_bonding: create proxy config dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".mptcp-xray-*.json")
	if err != nil {
		return fmt.Errorf("mptcp_bonding: create temporary proxy config: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("mptcp_bonding: chmod temporary proxy config: %w", err)
	}
	if _, err := tmp.Write(desired); err != nil {
		tmp.Close()
		return fmt.Errorf("mptcp_bonding: write temporary proxy config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("mptcp_bonding: close temporary proxy config: %w", err)
	}

	// Validate before touching the live config. A bad cipher or endpoint must
	// fail loudly here rather than after the service has been stopped.
	validateCmd := fmt.Sprintf("%s run -test -c %s", shellQuote(binary), shellQuote(tmpName))
	if err := a.run(ctx, validateCmd, "", nil); err != nil {
		return fmt.Errorf("mptcp_bonding: proxy config validation failed for peer %q: %w", peer.ID, err)
	}

	// Preserve an operator's pre-existing Xray config before the first write.
	if _, err := os.Stat(markerPath); os.IsNotExist(err) {
		if existing, readErr := os.ReadFile(configPath); readErr == nil && len(existing) > 0 {
			if _, statErr := os.Stat(backupPath); os.IsNotExist(statErr) {
				if err := writeFileAtomic(backupPath, existing); err != nil {
					return fmt.Errorf("mptcp_bonding: back up existing proxy config: %w", err)
				}
			}
		} else if readErr != nil && !os.IsNotExist(readErr) {
			return fmt.Errorf("mptcp_bonding: read existing proxy config: %w", readErr)
		}
	}

	// Atomic replace so the service never reads a half-written file.
	if err := os.Rename(tmpName, configPath); err != nil {
		return fmt.Errorf("mptcp_bonding: install proxy config: %w", err)
	}
	if err := os.Chmod(configPath, 0o600); err != nil {
		return fmt.Errorf("mptcp_bonding: chmod proxy config: %w", err)
	}
	if err := writeFileAtomic(markerPath, []byte(configPath+"\n")); err != nil {
		return fmt.Errorf("mptcp_bonding: mark proxy config ownership: %w", err)
	}

	if a.ManageOpenWrtService {
		if err := a.run(ctx, openwrtXrayEnableCommand(), "", nil); err != nil {
			return fmt.Errorf("mptcp_bonding: enable xray service: %w", err)
		}
	}

	restart := a.RestartCommand
	if strings.TrimSpace(restart) == "" {
		restart = DefaultProxyRestartCommand
	}
	if err := a.run(ctx, restart, "", nil); err != nil {
		return fmt.Errorf("mptcp_bonding: restart proxy service for peer %q: %w", peer.ID, err)
	}

	// Publish the non-secret active selection, matching FileApplier.
	statePath := a.pathOr(a.StatePath, DefaultStatePath)
	if statePath != "" {
		state := activeSelection{
			PeerID:    peer.ID,
			Endpoint:  peer.Endpoint,
			Method:    peer.Method,
			Transport: peer.Transport,
		}
		if blob, err := json.MarshalIndent(state, "", "  "); err == nil {
			_ = writeFileAtomic(statePath, blob)
		}
	}
	return nil
}

// Stop stops the proxy service. It leaves the installed config and ownership
// marker in place so a peer switch (Stop then Start) does not discard the
// operator's backup; the disable path cleans those up in FlushScript.
func (a *XrayApplier) Stop(ctx context.Context) error {
	if a == nil {
		return nil
	}
	stop := a.StopCommand
	if strings.TrimSpace(stop) == "" {
		stop = DefaultProxyStopCommand
	}
	return a.run(ctx, stop, "", nil)
}

func (a *XrayApplier) pathOr(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

func (a *XrayApplier) run(ctx context.Context, command, stdin string, env []string) error {
	if a.Runner != nil {
		return a.Runner(ctx, command, stdin, env)
	}
	return runShellCommand(ctx, command, stdin, env)
}

// runShellCommand is the default CommandRunner implementation.
func runShellCommand(ctx context.Context, command, stdin string, env []string) error {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Env = append(os.Environ(), env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("command failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// shellQuote renders one argument safely for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// openwrtXrayEnableCommand returns the shell fragment that enables the stock
// OpenWrt xray service while remembering its prior UCI enabled value.
func openwrtXrayEnableCommand() string {
	return `if command -v uci >/dev/null 2>&1 && [ -f /etc/config/xray ]; then
    mkdir -p /etc/tollgate
    STATE=` + shellQuote(DefaultProxyXrayEnabledStatePath) + `
    if [ ! -f "$STATE" ]; then
        prev=$(uci -q get xray.enabled.enabled 2>/dev/null || echo 0)
        printf '%s\n' "$prev" > "$STATE"
    fi
    uci set xray.enabled.enabled=1
    uci commit xray
fi`
}

// ProxyCleanupScript returns the shell fragment that stops and removes a
// proxy config this module owns. It is embedded in FlushScript so a clean bond
// disable cannot leave Xray listening on the TPROXY port with a stale secret
// after the steering chain is removed (and a reboot with the bond disabled
// cleans up what a previous boot installed).
func ProxyCleanupScript() string {
	return `
# Remove the proxy config the bond generated. Only touch the service when our
# ownership marker is present: an operator's own Xray config must survive.
if [ -f ` + shellQuote(DefaultProxyMarkerPath) + ` ]; then
    if [ -x /etc/init.d/xray ]; then
        /etc/init.d/xray stop >/dev/null 2>&1 || true
    elif command -v systemctl >/dev/null 2>&1; then
        systemctl stop xray >/dev/null 2>&1 || true
    fi
    if [ -f ` + shellQuote(DefaultProxyBackupPath) + ` ]; then
        mv ` + shellQuote(DefaultProxyBackupPath) + ` ` + shellQuote(DefaultXrayConfigPath) + ` 2>/dev/null || true
    else
        rm -f ` + shellQuote(DefaultXrayConfigPath) + `
    fi
    if [ -f ` + shellQuote(DefaultProxyXrayEnabledStatePath) + ` ]; then
        if command -v uci >/dev/null 2>&1 && [ -f /etc/config/xray ]; then
            prev=$(cat ` + shellQuote(DefaultProxyXrayEnabledStatePath) + ` 2>/dev/null || echo 0)
            case "$prev" in 0|1) ;; *) prev=0 ;; esac
            uci set xray.enabled.enabled="$prev"
            uci commit xray
        fi
        rm -f ` + shellQuote(DefaultProxyXrayEnabledStatePath) + `
    fi
    rm -f ` + shellQuote(DefaultProxyMarkerPath) + `
fi
`
}
