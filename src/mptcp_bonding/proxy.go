package mptcp_bonding

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
)

// ProxyEnabled reports whether the optional local proxy is part of this bond.
// It is enabled only for the explicit proxy-terminated transport shape with a
// local SOCKS port configured.
func (c *Config) ProxyEnabled() bool {
	return c != nil && c.Enabled && c.SocksPort > 0 && c.EffectiveTransport() == TransportProxyTerminated
}

// ProxyFingerprint is the non-secret identity of the owned proxy process.
func (c *Config) ProxyFingerprint() string {
	host, port, _ := net.SplitHostPort(c.Server)
	return fmt.Sprintf("socks=%d|server=%s:%s|method=%s", c.SocksPort, host, port, c.Method)
}

// ProxyApplyScript reconciles only the proxy process recorded in TollGate's
// durable ownership state. Password material is read from
// TOLLGATE_MPTCP_PROXY_PASSWORD at runtime, written mode 0600 into the state
// directory config, and never embedded in the rendered script or argv.
func (c *Config) ProxyApplyScript() string {
	if !c.ProxyEnabled() {
		return ""
	}
	host, port, _ := net.SplitHostPort(c.Server)
	fp := c.ProxyFingerprint()
	var b strings.Builder
	b.WriteString(applyPrologue)
	b.WriteString(`
# Optional local proxy ownership. Only the process whose pid/start time is
# recorded in TollGate state may be restarted or stopped.
state_dir=${TOLLGATE_MPTCP_STATE_DIR:-/var/lib/tollgate}
proxy_bin=${TOLLGATE_MPTCP_PROXY_BIN:-ss-local}
pid_file="$state_dir/mptcp-bonding-owned-proxy.pid"
start_file="$state_dir/mptcp-bonding-owned-proxy.start"
fp_file="$state_dir/mptcp-bonding-owned-proxy.fp"
cfg_file="$state_dir/mptcp-bonding-owned-proxy.json"
mkdir -p -m 0700 "$state_dir"
`)
	fmt.Fprintf(&b, "desired_fp=%s\n", shellQuote(fp))
	b.WriteString(`
if [ -r "$pid_file" ] && [ -r "$start_file" ]; then
    old_pid=$(cat "$pid_file" 2>/dev/null || true)
    old_start=$(cat "$start_file" 2>/dev/null || true)
    current_start=$(awk '{print $22}' "/proc/$old_pid/stat" 2>/dev/null || true)
    if [ -n "$old_pid" ] && [ "$current_start" = "$old_start" ] && [ -r "$fp_file" ] && [ "$(cat "$fp_file" 2>/dev/null)" = "$desired_fp" ]; then
        echo "mptcp_bonding: owned local proxy already current" >&2
        exit 0
    fi
    if [ -n "$old_pid" ] && [ "$current_start" = "$old_start" ]; then
        kill "$old_pid" 2>/dev/null || true
    fi
fi
rm -f "$pid_file" "$start_file" "$fp_file" "$cfg_file"
if [ -z "${TOLLGATE_MPTCP_PROXY_PASSWORD:-}" ]; then
    echo "mptcp_bonding: proxy password environment is unavailable" >&2
    exit 1
fi
command -v "$proxy_bin" >/dev/null 2>&1 || { echo "mptcp_bonding: proxy binary not found" >&2; exit 1; }
umask 077
pw_escaped=$(printf '%s' "$TOLLGATE_MPTCP_PROXY_PASSWORD" | sed 's/\\/\\\\/g; s/"/\\"/g')
`)
	fmt.Fprintf(&b, `printf '{"server":"%s","server_port":%s,"local_port":%d,"method":"%s","password":"%%s"}\n' "$pw_escaped" > "$cfg_file"
`, host, port, c.SocksPort, c.Method)
	b.WriteString(`chmod 0600 "$cfg_file"
"$proxy_bin" -c "$cfg_file" >/dev/null 2>&1 &
new_pid=$!
new_start=$(awk '{print $22}' "/proc/$new_pid/stat" 2>/dev/null || true)
if [ -z "$new_start" ]; then
    kill "$new_pid" 2>/dev/null || true
    rm -f "$cfg_file"
    echo "mptcp_bonding: owned proxy failed to start" >&2
    exit 1
fi
printf '%s\n' "$new_pid" > "$pid_file"
printf '%s\n' "$new_start" > "$start_file"
printf '%s\n' "$desired_fp" > "$fp_file"
echo "mptcp_bonding: owned local proxy started" >&2
`)
	return b.String()
}

// ProxyFlushScript stops only the owned proxy process recorded in TollGate
// state and removes its owned config/state files.
func (c *Config) ProxyFlushScript() string {
	if c == nil || !c.Enabled {
		return ""
	}
	return applyPrologue + c.proxyFlushBody()
}

func (c *Config) proxyFlushBody() string {
	if c == nil || !c.Enabled {
		return ""
	}
	return `
state_dir=${TOLLGATE_MPTCP_STATE_DIR:-/var/lib/tollgate}
pid_file="$state_dir/mptcp-bonding-owned-proxy.pid"
start_file="$state_dir/mptcp-bonding-owned-proxy.start"
if [ -r "$pid_file" ] && [ -r "$start_file" ]; then
    old_pid=$(cat "$pid_file" 2>/dev/null || true)
    old_start=$(cat "$start_file" 2>/dev/null || true)
    current_start=$(awk '{print $22}' "/proc/$old_pid/stat" 2>/dev/null || true)
    if [ -n "$old_pid" ] && [ "$current_start" = "$old_start" ]; then
        kill "$old_pid" 2>/dev/null || true
    fi
fi
rm -f "$pid_file" "$start_file" "$state_dir/mptcp-bonding-owned-proxy.fp" "$state_dir/mptcp-bonding-owned-proxy.json"
`
}

// ProxyStatusJSON is a pure non-secret status view for tests/status surfaces.
func (c *Config) ProxyStatusJSON() string {
	if !c.ProxyEnabled() {
		return `{"enabled":false}`
	}
	raw, _ := json.Marshal(map[string]interface{}{
		"enabled":     true,
		"transport":   c.EffectiveTransport(),
		"socks_port":  c.SocksPort,
		"fingerprint": c.ProxyFingerprint(),
	})
	return string(raw)
}
