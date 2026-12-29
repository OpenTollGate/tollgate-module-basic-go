package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/ingresscheck"
	"github.com/spf13/cobra"
)

// ingressExternalPath is where the sibling that owns the EXTERNAL probe leaves
// its record: the address an outside service sees, and the outcome of the
// inbound connection attempt. This package never writes it — an absolute path
// in a package variable, the same seam src/cmd/tollgate-cli/ssl.go uses for
// its init-script paths, so a test can point it at a fixture.
var ingressExternalPath = "/etc/tollgate/ingress-external.json"

// errIngressNotReachable is the exit status of `ingress status` when the
// verdict is anything but a direct one. The state is on stdout either way.
var errIngressNotReachable = errors.New("this router is not directly reachable")

// ingressReadRunner is the collector's read-only command runner. It is a
// package variable so the diagnosis is testable on a host with no router — the
// same seam shape as the init-script paths in ssl.go. Only this module installs
// it; the fenced package has no way to build one.
var ingressReadRunner = runIngressRead

// ingressCmd is the read-only diagnosis surface. It answers a question; it
// never publishes, forwards, or opens a listener.
var ingressCmd = &cobra.Command{
	Use:   "ingress",
	Short: "Public ingress diagnosis (read-only)",
	Long: `Diagnose whether this router can be reached directly from the outside.

This is a diagnosis, not a publish. Nothing here opens a listener, installs a
firewall rule, writes uci or touches the wallet.`,
}

var ingressStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Report whether this router is directly reachable",
	Long: `Report whether this router is directly reachable from the outside.

The verdict is a state, never a yes/no: direct_v4 or direct_v6 when an external
echo agrees and a COMPLETED inbound probe connected back, cgnat when the WAN
address is RFC 6598 shared space or a private address the echo contradicts,
no_global_address when only private, link-local, documentation or ULA
addresses exist,
inbound_unverified when an address exists but no probe has completed,
inbound_blocked when a completed probe failed, and unknown when the uplink
could not be read or the answer cannot be established.

Precedence: a failing completed probe is reported as inbound_blocked even on a
CGNAT line (evidence is not masked), and a completed probe that the IPv6 echo
confirms yields direct_v6 even when the IPv4 side is carrier-NAT'd — dual-stack
DS-Lite lines really are reachable over v6. A probe with no agreeing echo never
outranks cgnat.

Branch on the "reachable" field or the exit status, not on state == "cgnat":
an RFC 1918 WAN address with no contradicting echo is no_global_address and is
just as unpublishable.

inbound_unverified is NOT reachable. Only a completed external probe may yield a
reachable verdict — a successful bind and a configured forward never do.

Exit status is 0 when the verdict is a direct one and 1 otherwise, with the
reason printed either way, so a shell can branch on it (the same contract as
` + "`ssl covers`" + `).`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return ingressStatus()
	},
}

func init() {
	ingressCmd.AddCommand(ingressStatusCmd)
	rootCmd.AddCommand(ingressCmd)
}

// ingressStatusResult is the --json payload. Every field the verdict was
// computed from is included: an operator reading a "cgnat" verdict needs to see
// the address that produced it.
type ingressStatusResult struct {
	Success        bool     `json:"success"`
	Command        string   `json:"command"`
	State          string   `json:"state"`
	Reachable      bool     `json:"reachable"`
	Reason         string   `json:"reason"`
	WAN4           []string `json:"wan4,omitempty"`
	WAN6           []string `json:"wan6,omitempty"`
	Unreadable     []string `json:"unreadable,omitempty"`
	ExternalRecord string   `json:"external_record"`
	Error          string   `json:"error,omitempty"`
	Timestamp      string   `json:"timestamp"`
}

// ingressStatus runs the diagnosis and prints it. Under --json the verdict is
// one object on stdout AND the same exit status: a non-reachable verdict that
// printed a successful-looking object and exited 0 is exactly the
// nothing-happened-but-you-cannot-tell hazard `ssl covers` exists to avoid.
func ingressStatus() error {
	verdict, facts, err := diagnoseIngress()
	if err != nil {
		if jsonOutput {
			payload := ingressStatusResult{
				Success:        false,
				Command:        "ingress status",
				State:          string(ingresscheck.StateUnknown),
				Reason:         err.Error(),
				ExternalRecord: ingressExternalPath,
				Error:          err.Error(),
				Timestamp:      time.Now().UTC().Format(time.RFC3339),
			}
			if printErr := printJSON(payload); printErr != nil {
				return printErr
			}
			return err
		}
		// The reason is printed either way, exactly as `ssl covers` prints its
		// refusal: a state nobody can read is not an answer.
		fmt.Printf("reachable: no (%s) — %s\n", ingresscheck.StateUnknown, err)
		return err
	}

	if jsonOutput {
		payload := ingressStatusResult{
			Success:        verdict.Reachable,
			Command:        "ingress status",
			State:          string(verdict.State),
			Reachable:      verdict.Reachable,
			Reason:         verdict.Reason,
			WAN4:           facts.WAN4,
			WAN6:           facts.WAN6,
			Unreadable:     facts.Unreadable,
			ExternalRecord: ingressExternalPath,
			Timestamp:      time.Now().UTC().Format(time.RFC3339),
		}
		if !verdict.Reachable {
			payload.Error = errIngressNotReachable.Error()
		}
		if err := printJSON(payload); err != nil {
			return err
		}
		if !verdict.Reachable {
			return errIngressNotReachable
		}
		return nil
	}

	if verdict.Reachable {
		fmt.Printf("reachable: yes (%s) — %s\n", verdict.State, verdict.Reason)
		return nil
	}
	fmt.Printf("reachable: no (%s) — %s\n", verdict.State, verdict.Reason)
	if len(facts.Unreadable) > 0 {
		fmt.Printf("  interfaces that did not answer: %s\n", strings.Join(facts.Unreadable, ", "))
	}
	fmt.Printf("  external record: %s\n", ingressExternalPath)
	return errIngressNotReachable
}

// diagnoseIngress collects the facts, reads the external record, and classifies.
// The collector's command runner is installed here, in the command module: the
// fenced package must not be able to spawn a process at all, so the one
// exec-based reader in the product lives on this side of the boundary.
func diagnoseIngress() (ingresscheck.Verdict, ingresscheck.Facts, error) {
	external, err := readIngressExternal()
	if err != nil {
		return ingresscheck.Verdict{}, ingresscheck.Facts{}, err
	}
	ingresscheck.SetRunner(ingressReadRunner)
	facts := ingresscheck.Collect(nil)
	return ingresscheck.Classify(facts.Input(external)), facts, nil
}

// readIngressExternal reads the record the external probe leaves behind. An
// absent record is legal — it means no external evidence exists yet, which
// classifies as unverified rather than as a failure. A malformed one is
// refused: reading it as "no probe" would report unverified where the operator
// supplied a real answer.
func readIngressExternal() (ingresscheck.ExternalState, error) {
	data, err := os.ReadFile(ingressExternalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ingresscheck.ExternalState{}, nil
		}
		return ingresscheck.ExternalState{}, fmt.Errorf("cannot read %s: %w", ingressExternalPath, err)
	}
	state, err := ingresscheck.ParseExternalState(data)
	if err != nil {
		return ingresscheck.ExternalState{}, fmt.Errorf("%s: %w", ingressExternalPath, err)
	}
	return state, nil
}

// runIngressRead is the read-only command runner the collector uses. It reads
// ubus and nothing else: no writes, no service control, no listener.
func runIngressRead(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return string(out), err
}
