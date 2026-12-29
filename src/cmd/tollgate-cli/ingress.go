package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/ingresscheck"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/spf13/cobra"
)

// ingressExternalPath is where the sibling that owns the EXTERNAL probe leaves
// its record: the address an outside service sees, and the outcome of the
// inbound connection attempt. This package never writes it — an absolute path
// in a package variable, the same seam src/cmd/tollgate-cli/ssl.go uses for
// its init-script paths, so a test can point it at a fixture.
var ingressExternalPath = "/etc/tollgate/ingress-external.json"

// ingressConfigPath is where the declared publish intent lives. A package
// variable for the same reason as ingressExternalPath: a test points it at a
// fixture instead of a live router.
var ingressConfigPath = "/etc/tollgate/config.json"

// ingressResolve resolves the declared internal address to the addresses the
// rails are checked against. It is a seam because the rails must run against
// what the service actually resolves to — a check over the config STRING would
// pass on a name that points somewhere else entirely.
var ingressResolve = func(host string) ([]string, error) {
	return net.LookupHost(host)
}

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
	ingressCmd.AddCommand(ingressPlanCmd)
	rootCmd.AddCommand(ingressCmd)
}

// ingressPlanCmd emits the declared publish intent as one JSON object a sibling
// renderer can consume. It does not apply it: this command is read-only, like
// every other verb under `ingress`.
var ingressPlanCmd = &cobra.Command{
	Use:   "plan",
	Short: "Emit the declared publish intent for a renderer to consume (read-only)",
	Long: `Emit the operator's declared publish intent as one JSON object.

This command declares and shows; it never applies. It writes no uci, installs
no nft rule, opens no listener and does not request a certificate. The sibling
renderer that consumes the plan must re-check every rail against live state at
apply time: the plan was validated when it was emitted, and the target, the
hostname or the document itself may have changed since.

Refusals are errors: a disabled declaration, an unresolvable internal target, a
port the router's own control surfaces answer on, a live listener conflict, or
admin_access=loopback-only all refuse rather than emit a partial plan.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return ingressPlan()
	},
}

// ingressPlanResult is the --json payload for `ingress plan`.
type ingressPlanResult struct {
	Success    bool                         `json:"success"`
	Command    string                       `json:"command"`
	Enabled    bool                         `json:"enabled"`
	ReadOnly   bool                         `json:"read_only"`
	ConfigPath string                       `json:"config_path"`
	Intent     config_manager.IngressIntent `json:"intent"`
	Timestamp  string                       `json:"timestamp"`
}

// readIngressConfig decodes the declared publish intent out of config.json. A
// missing file is an error for `plan` (nothing was declared) and is reported
// as "not declared" for `status` by its own caller.
func readIngressConfig() (config_manager.IngressConfig, bool, error) {
	data, err := os.ReadFile(ingressConfigPath)
	if err != nil {
		if os.IsNotExist(err) {
			return config_manager.IngressConfig{}, false, nil
		}
		return config_manager.IngressConfig{}, false, fmt.Errorf("cannot read %s: %w", ingressConfigPath, err)
	}
	var cfg struct {
		AdminAccess string                       `json:"admin_access"`
		Ingress     config_manager.IngressConfig `json:"ingress"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return config_manager.IngressConfig{}, false, fmt.Errorf("%s is not valid JSON: %w", ingressConfigPath, err)
	}
	return cfg.Ingress, true, nil
}

// readIngressAdminAccess returns the config's admin_access verbatim, or "" when
// no config exists or it cannot be parsed (a missing value must not silently
// pass the loopback-only rail: readIngressRailsInput calls this only after the
// config decoded).
func readIngressAdminAccess() string {
	data, err := os.ReadFile(ingressConfigPath)
	if err != nil {
		return ""
	}
	var cfg struct {
		AdminAccess string `json:"admin_access"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return ""
	}
	return cfg.AdminAccess
}

// ingressBoundListeners reads the listeners the router answers on right now.
// uhttpd is the only HTTP-listener surface this module reads; the static port
// table in config_manager covers the rest (the discovery API has no uci key).
// Each listen_http/listen_https entry ends in ":<port>".
func ingressBoundListeners() []config_manager.IngressBoundListener {
	var bound []config_manager.IngressBoundListener
	for _, section := range []string{"uhttpd.main", "uhttpd.admin"} {
		for _, key := range []string{"listen_http", "listen_https"} {
			for _, listen := range uciGetList(section + "." + key) {
				listen = strings.TrimSpace(listen)
				i := strings.LastIndexByte(listen, ':')
				if i < 0 {
					continue
				}
				port, err := strconv.Atoi(listen[i+1:])
				if err != nil || port < 1 || port > 65535 {
					continue
				}
				bound = append(bound, config_manager.IngressBoundListener{Owner: section, Port: port})
			}
		}
	}
	return bound
}

// resolveIngressTarget resolves the declared internal address against the live
// resolver seam. An address that resolves to nothing is NOT a target.
func resolveIngressTarget(s config_manager.IngressServiceConfig) (config_manager.IngressTarget, error) {
	host := strings.TrimSpace(s.InternalAddress)
	if host == "" {
		return config_manager.IngressTarget{}, fmt.Errorf("ingress.service.internal_address is empty")
	}
	addrs, err := ingressResolve(host)
	if err != nil || len(addrs) == 0 {
		if err == nil {
			err = errors.New("no addresses returned")
		}
		return config_manager.IngressTarget{}, fmt.Errorf("cannot resolve ingress.service.internal_address %q: %w", host, err)
	}
	return config_manager.IngressTarget{Address: addrs[0], Port: s.InternalPort, Resolved: true}, nil
}

// ingressPlan validates the declared intent, resolves its target, checks the
// refusal rails against live state, and prints the emitted plan. Read-only:
// nothing here writes uci or opens a listener.
func ingressPlan() error {
	ingress, declared, err := readIngressConfig()
	if err != nil {
		return err
	}
	if !declared {
		return fmt.Errorf("no config at %s: this router has declared no ingress to plan", ingressConfigPath)
	}
	if !ingress.Enabled {
		return fmt.Errorf("ingress.enabled is false: this router has declared no service to publish")
	}
	if err := config_manager.ValidateIngressIntent(ingress); err != nil {
		return err
	}
	target, err := resolveIngressTarget(ingress.Service)
	if err != nil {
		return err
	}
	if err := config_manager.CheckIngressRails(config_manager.IngressRailsInput{
		Intent:      ingress,
		Target:      target,
		Bound:       ingressBoundListeners(),
		AdminAccess: readIngressAdminAccess(),
	}); err != nil {
		return err
	}
	intent, err := config_manager.BuildIngressIntent(ingress, target)
	if err != nil {
		return err
	}
	if jsonOutput {
		return printJSON(ingressPlanResult{
			Success:    true,
			Command:    "ingress plan",
			Enabled:    true,
			ReadOnly:   true,
			ConfigPath: ingressConfigPath,
			Intent:     intent,
			Timestamp:  time.Now().UTC().Format(time.RFC3339),
		})
	}
	data, err := config_manager.MarshalIngressIntent(intent)
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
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
	// The DECLARED half. Declared is whether a config carries an ingress
	// section at all; Enabled is the operator's intent bit. Neither is
	// evidence of anything: they are rendered beside the verdict, never
	// upgraded into it.
	Declared bool                          `json:"declared"`
	Enabled  bool                          `json:"enabled"`
	Intent   *config_manager.IngressIntent `json:"intent,omitempty"`
	// PlanRefusal says why the declared intent could not be published yet:
	// the first rail that refuses, or the reachability verdict when that is
	// what blocks it. Empty only when the declaration is actually publishable.
	PlanRefusal string `json:"plan_refusal,omitempty"`
}

// ingressDeclaredIntent reads the intent and returns it alongside the reason
// it cannot be published ("" when nothing blocks it). A declaration is never
// upgraded into a plan: it is *checked*, against the same rails `ingress plan`
// enforces plus the reachability verdict.
func ingressDeclaredIntent(verdict ingresscheck.Verdict) (*config_manager.IngressIntent, bool, bool, string) {
	ingress, declared, err := readIngressConfig()
	if err != nil || !declared {
		return nil, false, false, ""
	}
	enabled := ingress.Enabled
	if !enabled {
		return nil, true, false, "ingress.enabled is false: nothing is declared for publication"
	}
	// A malformed enabled declaration is reported as a refusal, not a plan.
	if err := config_manager.ValidateIngressIntent(ingress); err != nil {
		return nil, true, true, err.Error()
	}
	target, err := resolveIngressTarget(ingress.Service)
	if err != nil {
		return nil, true, true, err.Error()
	}
	if err := config_manager.CheckIngressRails(config_manager.IngressRailsInput{
		Intent:      ingress,
		Target:      target,
		Bound:       ingressBoundListeners(),
		AdminAccess: readIngressAdminAccess(),
	}); err != nil {
		return nil, true, true, err.Error()
	}
	intent, err := config_manager.BuildIngressIntent(ingress, target)
	if err != nil {
		return nil, true, true, err.Error()
	}
	if !verdict.Reachable {
		return &intent, true, true, fmt.Sprintf("not directly reachable (%s): %s", verdict.State, verdict.Reason)
	}
	return &intent, true, true, ""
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
		intent, declared, enabled, refusal := ingressDeclaredIntent(verdict)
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
			Declared:       declared,
			Enabled:        enabled,
			Intent:         intent,
			PlanRefusal:    refusal,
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

	intent, declared, _, refusal := ingressDeclaredIntent(verdict)
	if verdict.Reachable {
		fmt.Printf("reachable: yes (%s) — %s\n", verdict.State, verdict.Reason)
	} else {
		fmt.Printf("reachable: no (%s) — %s\n", verdict.State, verdict.Reason)
		if len(facts.Unreadable) > 0 {
			fmt.Printf("  interfaces that did not answer: %s\n", strings.Join(facts.Unreadable, ", "))
		}
		fmt.Printf("  external record: %s\n", ingressExternalPath)
	}
	// The declaration is shown beside the verdict, never as one: a declared
	// intent is not reachability, and a reachable line is not a permission.
	switch {
	case !declared:
		fmt.Printf("declared: no (no ingress section in %s)\n", ingressConfigPath)
	case intent == nil:
		fmt.Printf("declared: yes, disabled (%s)\n", refusal)
	default:
		fmt.Printf("declared: yes — %s:%d -> %s:%d (%s, %s)\n",
			intent.Hostname, intent.ExternalPort, intent.Target.Address, intent.Target.Port,
			intent.Provider, intent.TLS)
		if refusal != "" {
			fmt.Printf("  plan refusal: %s\n", refusal)
		}
	}
	if !verdict.Reachable {
		return errIngressNotReachable
	}
	return nil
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
