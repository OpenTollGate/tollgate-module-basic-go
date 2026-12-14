// WireGuard transport source for venue upstreams.
//
// The rule refuses any upstream that is not carried inside a verified tunnel,
// and it will not guess which interface that is: the manifest entry names it.
// This file answers the only question the rule needs — does that tunnel exist,
// and has it handshaked recently enough to be trusted right now?
package wireless_gateway_manager

import (
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
)

// WGTransport reads WireGuard handshake times for the named interface.
type WGTransport struct {
	// MaxHandshakeAge is how old the newest handshake may be. Zero uses the
	// default. Rekeying happens about every two minutes, so a live tunnel is
	// well inside this window and a dead one is outside it.
	MaxHandshakeAge time.Duration

	// run executes wg; nil means the real binary. Tests inject a fake so the
	// parsing and the recency rule are exercised without a kernel interface.
	run func(args ...string) (string, error)
	// now is a clock seam; nil means time.Now.
	now func() time.Time
}

const defaultMaxHandshakeAge = 3 * time.Minute

// TransportFor reports whether tunnel exists and is currently verified.
//
// Three outcomes, and they are deliberately distinct:
//   - the interface is absent or wg fails: not tunneled at all;
//   - the interface exists but no peer has handshaked (or only ever at
//     epoch 0): tunneled, not verified;
//   - a handshake within MaxHandshakeAge: tunneled and verified.
//
// The second case is the one that matters operationally: a tunnel that was
// configured but never came up must not read as usable.
func (w *WGTransport) TransportFor(tunnel string) openwifi_source.Transport {
	tunnel = strings.TrimSpace(tunnel)
	if tunnel == "" {
		return openwifi_source.Transport{}
	}

	run := w.run
	if run == nil {
		run = wgCommand
	}
	out, err := run("show", tunnel, "latest-handshakes")
	if err != nil {
		return openwifi_source.Transport{}
	}

	newest, ok := newestHandshake(out)
	if !ok {
		return openwifi_source.Transport{Tunneled: true}
	}

	maxAge := w.MaxHandshakeAge
	if maxAge <= 0 {
		maxAge = defaultMaxHandshakeAge
	}
	now := time.Now()
	if w.now != nil {
		now = w.now()
	}
	age := now.Sub(newest)
	if age < 0 {
		// A handshake slightly in the future is a small clock skew, not a
		// reason to refuse a tunnel that is plainly alive.
		age = 0
	}

	return openwifi_source.Transport{Tunneled: true, Verified: age <= maxAge}
}

// newestHandshake parses `wg show <iface> latest-handshakes` output, which is
// one "<pubkey>\t<unix-seconds>" line per peer. A peer that never handshaked
// reports 0.
func newestHandshake(out string) (time.Time, bool) {
	var newest int64
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		secs, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || secs <= 0 {
			continue
		}
		if secs > newest {
			newest = secs
		}
	}
	if newest == 0 {
		return time.Time{}, false
	}
	return time.Unix(newest, 0), true
}

func wgCommand(args ...string) (string, error) {
	out, err := exec.Command("wg", args...).Output()
	return string(out), err
}
