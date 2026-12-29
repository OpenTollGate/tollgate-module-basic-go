package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"
)

func askConfirmation(message string) bool {
	fmt.Printf("%s (y/N): ", message)
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		return false
	}
	response := strings.ToLower(strings.TrimSpace(scanner.Text()))
	return response == "y" || response == "yes"
}

const (
	SocketPath = "/var/run/tollgate.sock"
)

// socketPath mirrors the service side: tests point it at a temp dir via
// TOLLGATE_TEST_CONFIG_DIR; in production it is always SocketPath.
func socketPath() string {
	if dir := os.Getenv("TOLLGATE_TEST_CONFIG_DIR"); dir != "" {
		// #443: an env var set outside the test harness silently splits the
		// CLI onto a different socket than the service. Say so on every
		// honor so it is visible instead of mysterious.
		log.Printf("WARNING: TOLLGATE_TEST_CONFIG_DIR is set — CLI socket redirected to %s", dir)
		return filepath.Join(dir, "tollgate.sock")
	}
	return SocketPath
}

type CLIMessage struct {
	Command   string            `json:"command"`
	Args      []string          `json:"args,omitempty"`
	Flags     map[string]string `json:"flags,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
}

type CLIResponse struct {
	Success   bool        `json:"success"`
	Message   string      `json:"message,omitempty"`
	Data      interface{} `json:"data,omitempty"`
	Error     string      `json:"error,omitempty"`
	Progress  string      `json:"progress,omitempty"`
	Timestamp time.Time   `json:"timestamp"`
}

var jsonOutput bool

// versionCheck is set by `tollgate version --check` and forwarded to the
// daemon as flags["check"]. Without it the version command reports the CACHED
// answer, so a monitoring poll of the socket never sends a router to the
// internet. Only the explicit flag forces a live fetch.
var versionCheck bool

// version is set at build time via -ldflags "-X main.version=<tag>". The
// literal is the non-release sentinel (same convention as src/cli's Version):
// a plain `go build` must not pass itself off as a release. It feeds cobra's
// built-in --version flag, which OpenWrt package CI uses to verify built
// binaries report their version.
var version = "dev"

var rootCmd = &cobra.Command{
	Use:   "tollgate",
	Short: "TollGate CLI - Control your TollGate instance",
	Long: `TollGate CLI provides command-line access to your running TollGate service.
You can check status, manage wallet, and control various aspects of the service.`,
	Version: version,
	// main() prints the returned error itself, once. cobra's own printer would
	// print the same sentence again — two identical "Error: ..." lines on stderr
	// for every failing command, so a caller grepping the log cannot tell one
	// failure from two. `ssl covers` showed it most plainly: its refusal is a
	// verdict printed on stdout with the exit status, and it was written a second
	// and third time as an error.
	SilenceErrors: true,
}

var walletCmd = &cobra.Command{
	Use:   "wallet",
	Short: "Wallet operations",
	Long:  "Manage your TollGate wallet - check balance, drain funds, view information",
}

var networkCmd = &cobra.Command{
	Use:   "network",
	Short: "Network operations",
	Long:  "Manage network settings and configurations",
}

var privateCmd = &cobra.Command{
	Use:   "private",
	Short: "Private network operations",
	Long:  "Manage your private network - enable/disable, rename, change password",
}

var drainCmd = &cobra.Command{
	Use:   "drain",
	Short: "Drain wallet funds",
	Long:  "Transfer wallet funds using different methods",
}

var drainAssumeYes bool

var drainCashuCmd = &cobra.Command{
	Use:   "cashu",
	Short: "Drain wallet to Cashu tokens",
	Long:  "Create Cashu tokens for each mint containing all available balance",
	RunE: func(cmd *cobra.Command, args []string) error {
		if jsonOutput {
			return sendCommandRaw("wallet", []string{"drain", "cashu"}, nil)
		}

		fmt.Println("\n⚠️  WARNING: Draining the wallet will remove ALL funds from the wallet!")
		fmt.Println("The funds will be converted to Cashu tokens that will be saved to a file.")
		fmt.Println("Once drained, the tokens are OUT of the wallet and must be stored securely.")

		if !drainAssumeYes && !askConfirmation("\nAre you sure you want to drain the wallet?") {
			return errors.New("drain cancelled: no confirmation given (use --yes to run non-interactively)")
		}

		filename := fmt.Sprintf("wallet_drain_%s.txt", time.Now().Format("2006-01-02_15-04-05"))

		flags := map[string]string{
			"save_to_file": filename,
		}

		fmt.Printf("\nTokens will be saved to: %s\n\n", filename)

		response, err := sendCommand(CLIMessage{
			Command:   "wallet",
			Args:      []string{"drain", "cashu"},
			Flags:     flags,
			Timestamp: time.Now(),
		})
		if err != nil {
			return fmt.Errorf("failed to communicate with TollGate service: %v\nMake sure the TollGate service is running", err)
		}

		// Show and persist whatever was drained even when some mints
		// failed: a partial drain's tokens are real funds and must not be
		// hidden behind the aggregate failure (issue #375).
		if response.Message != "" {
			fmt.Println(response.Message)
		}
		if response.Data != nil {
			displayData(response.Data)
		}
		if !response.Success {
			fmt.Fprintf(os.Stderr, "Error: %s\n", response.Error)
			return errors.New("drain failed; see details above")
		}

		return nil
	},
}

var balanceCmd = &cobra.Command{
	Use:   "balance",
	Short: "Show wallet balance",
	Long:  "Display current wallet balance in satoshis",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("wallet", []string{"balance"}, nil)
	},
}

var issueCmd = &cobra.Command{
	Use:   "issue <amount> <unit> [mint-url]",
	Short: "Issue ecash on request (operator side)",
	Long: `Issue custom-unit ecash from this router's mint to hand to a customer.

The token is printed to stdout so it can be given to the customer, who holds it
in their own wallet and spends it in small transactions. The unit must match the
mint's configured unit (for example "mb" for megabytes or "min" for minutes).

This is the issuance-on-request path: quote, wait for the payment, mint, print.`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		amount := args[0]
		unit := args[1]
		mintURL := ""
		if len(args) == 3 {
			mintURL = args[2]
		}
		return sendCommandAndDisplay("wallet", []string{"issue", amount, unit, mintURL}, nil)
	},
}

var migrateClosingFlags struct {
	dryRun bool
	export bool
	mint   string
	output string
	payout string
	maxFee uint64
}

var migrateClosingCmd = &cobra.Command{
	Use:   "migrate-closing",
	Short: "Safely migrate or export funds from a closing mint",
	Long: `Handle funds held at a closing/sunset Cashu mint.

Without flags this attempts a guarded melt to the operator payout Lightning address
(closing_mint_migration.payout_lightning_address or identities.json owner), refusing
when withdrawals are disabled, a fee/amount guard trips, or a payout destination is
missing. Use --dry-run to simulate without moving funds, or --export to extract the
raw ecash token to a 0600 file when withdrawals are blocked.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		flags := map[string]string{}
		if migrateClosingFlags.dryRun {
			flags["dry_run"] = "true"
		}
		if migrateClosingFlags.export {
			flags["export"] = "true"
		}
		if migrateClosingFlags.mint != "" {
			flags["mint"] = migrateClosingFlags.mint
		}
		if migrateClosingFlags.output != "" {
			flags["output"] = migrateClosingFlags.output
		}
		if migrateClosingFlags.payout != "" {
			flags["payout"] = migrateClosingFlags.payout
		}
		if migrateClosingFlags.maxFee > 0 {
			flags["max_fee"] = fmt.Sprintf("%d", migrateClosingFlags.maxFee)
		}
		if jsonOutput {
			return sendCommandRaw("wallet", []string{"migrate-closing"}, flags)
		}
		if !migrateClosingFlags.dryRun {
			if migrateClosingFlags.export {
				fmt.Println("\n⚠️  WARNING: Export converts the closing-mint balance into a raw Cashu token saved to a 0600 file.")
				fmt.Println("Any holder of that token can spend the funds; keep it private. This is NOT a Lightning migration.")
			} else {
				fmt.Println("\n⚠️  WARNING: This will attempt to melt the closing mint balance to your payout Lightning address.")
			}
			if !drainAssumeYes && !askConfirmation("\nAre you sure you want to continue?") {
				return errors.New("migrate-closing cancelled: no confirmation given (use --yes to run non-interactively)")
			}
		}
		return sendCommandAndDisplay("wallet", []string{"migrate-closing"}, flags)
	},
}

var infoCmd = &cobra.Command{
	Use:   "info",
	Short: "Show wallet information",
	Long:  "Display detailed wallet information including balance, addresses, and keys",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("wallet", []string{"info"}, nil)
	},
}

var fundCmd = &cobra.Command{
	Use:   "fund [cashu-token]",
	Short: "Fund wallet with a Cashu token",
	Long:  "Add funds to the wallet by providing a Cashu token.",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var cashuToken string
		if len(args) == 1 {
			cashuToken = strings.TrimSpace(args[0])
		} else if !jsonOutput {
			fmt.Print("Paste your Cashu token: ")
			scanner := bufio.NewScanner(os.Stdin)
			if !scanner.Scan() {
				return fmt.Errorf("failed to read token input")
			}
			cashuToken = strings.TrimSpace(scanner.Text())
		} else {
			return fmt.Errorf("fund command requires a cashu token argument when using --json")
		}

		if cashuToken == "" {
			return fmt.Errorf("no token provided")
		}

		return sendCommandAndDisplay("wallet", []string{"fund", cashuToken}, nil)
	},
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show service status",
	Long:  "Display TollGate service status including uptime, modules, and health",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("status", []string{}, nil)
	},
}

var privateStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show private network status",
	Long:  "Display private network status including SSID, password, and enabled state",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("network", []string{"private", "status"}, nil)
	},
}

var privateEnableCmd = &cobra.Command{
	Use:   "enable",
	Short: "Enable private network",
	Long:  "Enable the private WiFi network on both 2.4GHz and 5GHz radios",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("network", []string{"private", "enable"}, nil)
	},
}

var privateDisableCmd = &cobra.Command{
	Use:   "disable",
	Short: "Disable private network",
	Long:  "Disable the private WiFi network on both 2.4GHz and 5GHz radios",
	RunE: func(cmd *cobra.Command, args []string) error {
		if jsonOutput {
			return sendCommandRaw("network", []string{"private", "disable"}, nil)
		}

		fmt.Println("\n⚠️  WARNING: Disabling the private network may lock you out of the router!")
		fmt.Println("Make sure you have another way to access the router (e.g., via the public network or physical access).")

		if !askConfirmation("\nAre you sure you want to disable the private network?") {
			fmt.Println("Operation cancelled.")
			return nil
		}

		return sendCommandAndDisplay("network", []string{"private", "disable"}, nil)
	},
}

var privateRenameCmd = &cobra.Command{
	Use:   "rename [new-ssid]",
	Short: "Rename private network SSID",
	Long:  "Change the SSID of the private WiFi network",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("network", []string{"private", "rename", args[0]}, nil)
	},
}

var privateSetPasswordCmd = &cobra.Command{
	Use:   "set-password [new-password]",
	Short: "Set private network password",
	Long:  "Change the password for the private WiFi network. If no password is provided, a random one will be generated.",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return sendCommandAndDisplay("network", []string{"private", "set-password"}, nil)
		}
		return sendCommandAndDisplay("network", []string{"private", "set-password", args[0]}, nil)
	},
}

var privateSetEncryptionCmd = &cobra.Command{
	Use:   "set-encryption [mode]",
	Short: "Set private network encryption mode",
	Long: `Set the encryption mode of the private WiFi network.

Supported modes:
  psk2+ccmp        WPA2-PSK with AES/CCMP (default)
  psk2+tkip+ccmp   also offers the legacy TKIP cipher to old clients
  psk-mixed+ccmp   also accepts WPA1 clients

WPA3-SAE is deliberately not offered: the shipped wpad has no SAE support, so
selecting it would leave the management network unable to start.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("network", []string{"private", "set-encryption", args[0]}, nil)
	},
}

var privateSetAddressCmd = &cobra.Command{
	Use:   "set-address <address>[/24]",
	Short: "Pin the private network address",
	Long: `Set the private (management) network's IPv4 address and pin it.

The address is preserved across reinstalls and upgrades instead of being
re-derived, which is the fix for a management subnet that collides with a
network your own laptop/phone is on (the router cannot see those). Only a
/24 is supported; give the router's own address in it, e.g. 10.9.8.1/24.

Devices connected on the old subnet — including the session this command
runs from — must reconnect on the new one.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if jsonOutput {
			return sendCommandRaw("network", []string{"private", "set-address", args[0]}, nil)
		}

		fmt.Println("\n⚠️  WARNING: Changing the private network address disconnects every device on the old subnet!")
		fmt.Printf("This session may drop; the router answers on %s afterwards.\n", args[0])

		if !askConfirmation("\nAre you sure you want to change the private network address") {
			fmt.Println("Operation cancelled.")
			return nil
		}

		return sendCommandAndDisplay("network", []string{"private", "set-address", args[0]}, nil)
	},
}

var networkAddressPlanCmd = &cobra.Command{
	Use:   "address-plan",
	Short: "Show the router address plan and collisions",
	Long: `Show the router's IPv4 address inventory (guest/LAN, management/private,
upstream, DHCP pools), operator-declared reservations, and any detected
overlapping subnets or gateways.

Read-only: use 'tollgate network private set-address <a.b.c.1/24>' to pin a
non-overlapping management subnet, and uci tollgate.address_plan
(reserved_cidr / reserved_gateway lists) to declare ranges the router must
avoid.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("network", []string{"address-plan"}, nil)
	},
}

var ingressCmd = &cobra.Command{
	Use:   "ingress",
	Short: "Report whether this router is reachable from the public internet",
	Long: `Report the router's public-reachability classification.

This is a REPORT, not a configuration surface: it does not enable a port
forward, write any configuration, issue a certificate, or probe the network.
It answers one question — can a public name pointed at this router actually be
reached — and names the reason when the answer is no (carrier-grade NAT, no
global address, inbound blocked, or simply not verified yet).

Only a completed external probe that actually reached the router is reported
as reachable.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("ingress", []string{"status"}, nil)
	},
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Show version information",
	Long: `Display TollGate version and build information.

By default the release-channel status is reported from the daemon's cache,
so polling this command never sends the router to the internet. Pass --check
to force a live check against the release feed.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		var flags map[string]string
		if versionCheck {
			flags = map[string]string{"check": "true"}
		}
		return sendCommandAndDisplay("version", []string{}, flags)
	},
}

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start TollGate services",
	Long:  "Start NoDogSplash and TollGate services",
	RunE: func(cmd *cobra.Command, args []string) error {
		return executeServiceCommand("start")
	},
}

var stopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop TollGate services",
	Long:  "Stop NoDogSplash and TollGate services",
	RunE: func(cmd *cobra.Command, args []string) error {
		return executeServiceCommand("stop")
	},
}

var restartCmd = &cobra.Command{
	Use:   "restart",
	Short: "Restart TollGate services",
	Long:  "Restart NoDogSplash and TollGate services",
	RunE: func(cmd *cobra.Command, args []string) error {
		return executeServiceCommand("restart")
	},
}

var upstreamCmd = &cobra.Command{
	Use:   "upstream",
	Short: "Upstream WiFi management",
	Long:  "Manage upstream WiFi connections - scan, connect, list, remove",
}

var upstreamScanCmd = &cobra.Command{
	Use:   "scan",
	Short: "Scan for available upstream WiFi networks",
	Long:  "Scan all radios and display available WiFi networks",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("upstream", []string{"scan"}, nil)
	},
}

var upstreamConnectCmd = &cobra.Command{
	Use:   "connect <SSID> [passphrase]",
	Short: "Connect to an upstream WiFi network",
	Long:  "Connect to an upstream WiFi network. Disables the current upstream, preserving it as a known candidate.",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cmdArgs := []string{"connect", args[0]}
		if len(args) > 1 {
			cmdArgs = append(cmdArgs, args[1])
		}
		return sendCommandStreaming("upstream", cmdArgs, nil)
	},
}

var upstreamListCmd = &cobra.Command{
	Use:   "list",
	Short: "List configured upstream STA interfaces",
	Long:  "Show all configured upstream STA interfaces with active/disabled status",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("upstream", []string{"list-upstream"}, nil)
	},
}

var upstreamRemoveCmd = &cobra.Command{
	Use:   "remove <SSID>",
	Short: "Remove a disabled upstream from config",
	Long:  "Remove a disabled upstream STA interface from the wireless configuration. Active upstreams cannot be removed.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("upstream", []string{"remove-upstream", args[0]}, nil)
	},
}

var upstreamStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show active upstream peer sessions",
	Long:  "Show the live upstream peer session(s): gateway, mint, pricing, allotment, usage and spend.",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("upstream", []string{"status"}, nil)
	},
}

var upstreamDisconnectCmd = &cobra.Command{
	Use:   "disconnect",
	Short: "Stop peering and fall back to a known good non-TollGate upstream",
	Long:  "Stop the active TollGate peer and switch to the best known good non-TollGate upstream. Refuses if no fallback passes its connectivity check, keeping the peer active.",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("upstream", []string{"disconnect"}, nil)
	},
}

var upstreamKnownCmd = &cobra.Command{
	Use:   "known",
	Short: "Show discovered TollGate APs from scan history",
	Long:  "Display a summary of all TollGate access points discovered during scans, including signal range, pricing, and first/last seen timestamps.",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("upstream", []string{"known"}, nil)
	},
}

var logsCmd = &cobra.Command{
	Use:   "logs",
	Short: "Show TollGate logs",
	Long:  "Display TollGate service logs from logread",
	RunE: func(cmd *cobra.Command, args []string) error {
		tail, _ := cmd.Flags().GetInt("tail")
		follow, _ := cmd.Flags().GetBool("follow")
		return executeLogsCommand(tail, follow)
	},
}

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Configuration management",
	Long:  "View and manage TollGate configuration. All subcommands route through the running service.",
}

var configGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Get current configuration",
	Long:  "Display the current configuration. With --json, outputs structured JSON.",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("config", []string{"get"}, nil)
	},
}

var configSetCmd = &cobra.Command{
	Use:   "set [key] [value]",
	Short: "Set a configuration value",
	Long: `Set a configuration value by dot-path key. Changes are persisted immediately.
Examples:
  tollgate config set metric milliseconds
  tollgate config set step_size 44040192
  tollgate config set accepted_mints.0.price_per_step 2
  tollgate config set show_setup false`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("config", []string{"set", args[0], args[1]}, nil)
	},
}

var configSchemaCmd = &cobra.Command{
	Use:   "schema",
	Short: "Get configuration schema",
	Long:  "Output the configuration schema describing all fields, types, defaults, and validation rules.",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("config", []string{"schema"}, nil)
	},
}

var configTransportStatusCmd = &cobra.Command{
	Use:   "transport-status",
	Short: "Show desired and effective transport mode",
	Long:  "Report whether the configured optional transport composition is feasible. This command never activates a network layer; unavailable capabilities safely fall back to failover.",
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("config", []string{"transport-status"}, nil)
	},
}

var configApplyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Converge the router onto the settings config.json declares",
	Long: `Apply the operator-settable network settings to the running router.

Most configuration keys are read by the service itself and take effect on the
next restart. Two of them are not: the private network's SSID, passphrase and
encryption live in UCI (/etc/config/wireless, which hostapd reads), and
"which network may reach the administration surfaces" is an nftables property.
This command writes both from config.json, and reports per setting whether the
runtime was changed, already matched, or refused (with the reason).

It runs automatically after every "config set"/"config save" and at service
start, so this verb is for a config.json edited by hand.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("config", []string{"apply"}, nil)
	},
}

var configSaveCmd = &cobra.Command{
	Use:   "save [json]",
	Short: "Save full configuration from JSON string",
	Long:  "Replace the entire config.json with the provided JSON string. Use with caution.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("config", []string{"save", args[0]}, nil)
	},
}

var configSaveIdentitiesCmd = &cobra.Command{
	Use:   "save-identities [json]",
	Short: "Save full identities from JSON string",
	Long:  "Replace the entire identities.json with the provided JSON string. Use with caution.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return sendCommandAndDisplay("config", []string{"save-identities", args[0]}, nil)
	},
}

var healthCmd = &cobra.Command{
	Use:   "health",
	Short: "Check service health",
	Long:  "Check the health of TollGate service components.",
	RunE: func(cmd *cobra.Command, args []string) error {
		response, err := sendCommand(CLIMessage{
			Command:   "health",
			Args:      []string{},
			Timestamp: time.Now(),
		})
		if err != nil {
			if jsonOutput {
				return printJSON(map[string]interface{}{
					"success":   false,
					"running":   false,
					"socket_ok": false,
					"error":     fmt.Sprintf("Service not reachable: %v", err),
					"timestamp": time.Now().Format(time.RFC3339),
				})
			}
			return fmt.Errorf("Service not reachable: %v", err)
		}
		if jsonOutput {
			return printJSON(response)
		}
		displayResponse(response)
		return nil
	},
}

var genManCmd = &cobra.Command{
	Use:    "__gen-man <dir>",
	Short:  "Generate man pages for the tollgate CLI into <dir>",
	Hidden: true,
	Args:   cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := args[0]
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create man dir %s: %w", dir, err)
		}
		header := &doc.GenManHeader{
			Title:   "TOLLGATE",
			Section: "8",
			Source:  "tollgate-wrt",
			Manual:  "TollGate OpenWrt Module",
		}
		if err := doc.GenManTree(rootCmd, header, dir); err != nil {
			return fmt.Errorf("generate man tree: %w", err)
		}
		fmt.Fprintf(os.Stderr, "wrote man pages for %d commands to %s\n", countCommands(rootCmd), dir)
		return nil
	},
}

func countCommands(c *cobra.Command) int {
	n := 1
	for _, sub := range c.Commands() {
		n += countCommands(sub)
	}
	return n
}

func init() {
	rootCmd.PersistentFlags().BoolVarP(&jsonOutput, "json", "j", false, "Output results as JSON")

	logsCmd.Flags().IntP("tail", "n", 0, "Number of lines to show from the end (0 = all)")
	logsCmd.Flags().BoolP("follow", "f", false, "Follow log output (like tail -f)")

	// --check forces a live release check instead of the daemon's cached
	// answer. Deliberately not a persistent flag: only `version` has a
	// cached-vs-live distinction, and a router should not perform an
	// outbound fetch because some other subcommand happened to parse it.
	versionCmd.Flags().BoolVar(&versionCheck, "check", false, "Force a live check against the release feed (default: report the cached result)")

	drainCashuCmd.Flags().BoolVarP(&drainAssumeYes, "yes", "y", false, "Assume yes; skip the interactive confirmation prompt (for automation)")

	migrateClosingCmd.Flags().BoolVar(&migrateClosingFlags.dryRun, "dry-run", false, "Simulate without moving funds")
	migrateClosingCmd.Flags().BoolVar(&migrateClosingFlags.export, "export", false, "Export raw ecash token to a 0600 file instead of melting")
	migrateClosingCmd.Flags().StringVar(&migrateClosingFlags.mint, "mint", "", "Specific closing mint URL (empty = all closing mints)")
	migrateClosingCmd.Flags().StringVar(&migrateClosingFlags.output, "output", "", "Output path for --export (default: state dir/closing-mint-export-*.txt)")
	migrateClosingCmd.Flags().StringVar(&migrateClosingFlags.payout, "payout", "", "Lightning address to receive migrated funds")
	migrateClosingCmd.Flags().Uint64Var(&migrateClosingFlags.maxFee, "max-fee", 0, "Maximum melt fee reserve in sats")
	migrateClosingCmd.Flags().BoolVarP(&drainAssumeYes, "yes", "y", false, "Assume yes; skip the interactive confirmation prompt (for automation)")

	drainCmd.AddCommand(drainCashuCmd)
	walletCmd.AddCommand(drainCmd, balanceCmd, infoCmd, fundCmd, issueCmd, migrateClosingCmd)
	privateCmd.AddCommand(privateStatusCmd, privateEnableCmd, privateDisableCmd, privateRenameCmd, privateSetPasswordCmd, privateSetEncryptionCmd, privateSetAddressCmd)
	networkCmd.AddCommand(privateCmd, networkAddressPlanCmd)
	upstreamCmd.AddCommand(upstreamScanCmd, upstreamConnectCmd, upstreamListCmd, upstreamRemoveCmd, upstreamKnownCmd, upstreamStatusCmd, upstreamDisconnectCmd)
	configCmd.AddCommand(configGetCmd, configSetCmd, configApplyCmd, configSchemaCmd, configTransportStatusCmd, configSaveCmd, configSaveIdentitiesCmd)
	rootCmd.AddCommand(walletCmd, networkCmd, upstreamCmd, statusCmd, versionCmd, ingressCmd, startCmd, stopCmd, restartCmd, logsCmd, configCmd, healthCmd)
	rootCmd.AddCommand(genManCmd)
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func sendCommandAndDisplay(command string, args []string, flags map[string]string) error {
	msg := CLIMessage{
		Command:   command,
		Args:      args,
		Flags:     flags,
		Timestamp: time.Now(),
	}

	response, err := sendCommand(msg)
	if err != nil {
		if jsonOutput {
			return printJSON(&CLIResponse{
				Success:   false,
				Error:     fmt.Sprintf("Failed to communicate with TollGate service: %v", err),
				Timestamp: time.Now(),
			})
		}
		return fmt.Errorf("failed to communicate with TollGate service: %v\nMake sure the TollGate service is running", err)
	}

	if jsonOutput {
		return printJSON(response)
	}

	displayResponse(response)

	if !response.Success {
		return fmt.Errorf("command failed")
	}

	return nil
}

// sendCommandRaw prints the service response as JSON. Printing the JSON is
// transport success, not operational success: a response with
// success=false must still exit non-zero, otherwise automation cannot
// detect failures (issue #375).
func sendCommandRaw(command string, args []string, flags map[string]string) error {
	msg := CLIMessage{
		Command:   command,
		Args:      args,
		Flags:     flags,
		Timestamp: time.Now(),
	}

	response, err := sendCommand(msg)
	if err != nil {
		if printErr := printJSON(&CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to communicate with TollGate service: %v", err),
			Timestamp: time.Now(),
		}); printErr != nil {
			return printErr
		}
		return fmt.Errorf("command failed: service unreachable: %v", err)
	}

	if err := printJSON(response); err != nil {
		return err
	}

	if !response.Success {
		return errors.New("command failed")
	}

	return nil
}

func printJSON(v interface{}) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}

func sendCommand(msg CLIMessage) (*CLIResponse, error) {
	conn, err := net.Dial("unix", socketPath())
	if err != nil {
		return nil, fmt.Errorf("failed to connect to TollGate service: %v", err)
	}
	defer conn.Close()

	data, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("failed to encode message: %v", err)
	}

	_, err = conn.Write(data)
	if err != nil {
		return nil, fmt.Errorf("failed to send message: %v", err)
	}

	_, err = conn.Write([]byte("\n"))
	if err != nil {
		return nil, fmt.Errorf("failed to send newline: %v", err)
	}

	scanner := bufio.NewScanner(conn)
	if !scanner.Scan() {
		return nil, fmt.Errorf("no response from service")
	}

	var response CLIResponse
	err = json.Unmarshal(scanner.Bytes(), &response)
	if err != nil {
		return nil, fmt.Errorf("failed to decode response: %v", err)
	}

	return &response, nil
}

func sendCommandStreaming(command string, args []string, flags map[string]string) error {
	fail := func(err error) error {
		if jsonOutput {
			if printErr := printJSON(&CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}); printErr != nil {
				return printErr
			}
		}
		return err
	}
	msg := CLIMessage{
		Command:   command,
		Args:      args,
		Flags:     flags,
		Timestamp: time.Now(),
	}

	conn, err := net.Dial("unix", socketPath())
	if err != nil {
		return fail(fmt.Errorf("failed to communicate with TollGate service: %v\nMake sure the TollGate service is running", err))
	}
	defer conn.Close()

	data, err := json.Marshal(msg)
	if err != nil {
		return fail(fmt.Errorf("failed to encode message: %v", err))
	}

	_, err = conn.Write(data)
	if err != nil {
		return fail(fmt.Errorf("failed to send message: %v", err))
	}
	_, err = conn.Write([]byte("\n"))
	if err != nil {
		return fail(fmt.Errorf("failed to send newline: %v", err))
	}

	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		var response CLIResponse
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			continue
		}

		if response.Progress != "" {
			if !jsonOutput {
				fmt.Printf("  %s\n", response.Progress)
			}
			continue
		}

		if jsonOutput {
			if err := printJSON(&response); err != nil {
				return err
			}
		} else {
			displayResponse(&response)
		}
		if !response.Success {
			return fmt.Errorf("command failed")
		}
		return nil
	}

	return fail(fmt.Errorf("no response from service"))
}

func executeServiceCommand(action string) error {
	if jsonOutput {
		return executeServiceCommandJSON(action)
	}

	var cmds []struct {
		name string
		cmd  *exec.Cmd
	}

	switch action {
	case "start":
		cmds = []struct {
			name string
			cmd  *exec.Cmd
		}{
			{"NoDogSplash", exec.Command("/etc/init.d/nodogsplash", "start")},
			{"TollGate", exec.Command("/etc/init.d/tollgate-wrt", "start")},
		}
	case "stop":
		cmds = []struct {
			name string
			cmd  *exec.Cmd
		}{
			{"TollGate", exec.Command("/etc/init.d/tollgate-wrt", "stop")},
			{"NoDogSplash", exec.Command("/etc/init.d/nodogsplash", "stop")},
		}
	case "restart":
		cmds = []struct {
			name string
			cmd  *exec.Cmd
		}{
			{"NoDogSplash", exec.Command("/etc/init.d/nodogsplash", "restart")},
			{"TollGate", exec.Command("/etc/init.d/tollgate-wrt", "restart")},
		}
	default:
		return fmt.Errorf("unknown service action: %s", action)
	}

	for _, c := range cmds {
		fmt.Printf("Executing: %s %s...\n", c.name, action)
		output, err := c.cmd.CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to %s %s: %v\n", action, c.name, err)
			if len(output) > 0 {
				fmt.Fprintf(os.Stderr, "Output: %s\n", string(output))
			}
			return fmt.Errorf("failed to %s %s", action, c.name)
		}
		if len(output) > 0 {
			fmt.Printf("%s\n", string(output))
		}
	}

	fmt.Printf("Successfully %sed services\n", action)
	return nil
}

func executeServiceCommandJSON(action string) error {
	var cmds []struct {
		name string
		cmd  *exec.Cmd
	}

	switch action {
	case "start":
		cmds = []struct {
			name string
			cmd  *exec.Cmd
		}{
			{"NoDogSplash", exec.Command("/etc/init.d/nodogsplash", "start")},
			{"TollGate", exec.Command("/etc/init.d/tollgate-wrt", "start")},
		}
	case "stop":
		cmds = []struct {
			name string
			cmd  *exec.Cmd
		}{
			{"TollGate", exec.Command("/etc/init.d/tollgate-wrt", "stop")},
			{"NoDogSplash", exec.Command("/etc/init.d/nodogsplash", "stop")},
		}
	case "restart":
		cmds = []struct {
			name string
			cmd  *exec.Cmd
		}{
			{"NoDogSplash", exec.Command("/etc/init.d/nodogsplash", "restart")},
			{"TollGate", exec.Command("/etc/init.d/tollgate-wrt", "restart")},
		}
	default:
		return printJSON(map[string]interface{}{
			"success": false,
			"error":   fmt.Sprintf("unknown service action: %s", action),
		})
	}

	for _, c := range cmds {
		output, err := c.cmd.CombinedOutput()
		if err != nil {
			return printJSON(map[string]interface{}{
				"success": false,
				"error":   fmt.Sprintf("failed to %s %s: %v", action, c.name, err),
				"output":  string(output),
			})
		}
	}

	return printJSON(map[string]interface{}{
		"success": true,
		"message": fmt.Sprintf("Successfully %sed services", action),
	})
}

func executeLogsCommand(tail int, follow bool) error {
	args := []string{"-e", "tollgate"}

	if follow {
		args = append(args, "-f")
	}

	if tail > 0 {
		args = append(args, "-l", fmt.Sprintf("%d", tail))
	}

	cmd := exec.Command("logread", args...)

	if follow {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to read logs: %v", err)
	}

	fmt.Print(string(output))
	return nil
}

func displayResponse(response *CLIResponse) {
	if response.Success {
		if response.Message != "" {
			fmt.Println(response.Message)
		}

		if response.Data != nil {
			displayData(response.Data)
		}
	} else {
		fmt.Fprintf(os.Stderr, "Error: %s\n", response.Error)
	}
}

func displayData(data interface{}) {
	switch v := data.(type) {
	case map[string]interface{}:
		if _, ok := v["tokens"]; ok {
			displayWalletDrainResult(v)
		} else if _, ok := v["ssid"]; ok {
			displayPrivateNetworkInfo(v)
		} else {
			displayMap(v, "")
		}
	case []interface{}:
		if len(v) > 0 {
			if _, ok := v[0].(map[string]interface{}); ok {
				if _, hasRadio := v[0].(map[string]interface{})["radio"]; hasRadio {
					if _, hasStatus := v[0].(map[string]interface{})["status"]; hasStatus {
						displayUpstreamSTAList(v)
					} else {
						displayUpstreamScanResults(v)
					}
				} else {
					jsonData, err := json.MarshalIndent(data, "", "  ")
					if err == nil {
						fmt.Println(string(jsonData))
					}
				}
			}
		} else {
			fmt.Println("No results")
		}
	default:
		jsonData, err := json.MarshalIndent(data, "", "  ")
		if err == nil {
			fmt.Println(string(jsonData))
		}
	}
}

func displayPrivateNetworkInfo(data map[string]interface{}) {
	fmt.Println()
	fmt.Println("Private Network Configuration")
	fmt.Println("=============================")

	if ssid, ok := data["ssid"].(string); ok {
		fmt.Printf("SSID:     %s\n", ssid)
	}

	if password, ok := data["password"].(string); ok {
		fmt.Printf("Password: %s\n", password)
	}

	if enabled, ok := data["enabled"].(bool); ok {
		status := "Disabled"
		if enabled {
			status = "Enabled"
		}
		fmt.Printf("Status:   %s\n", status)
	}

	fmt.Println()
}

func displayWalletDrainResult(data map[string]interface{}) {
	fmt.Println("\nWallet Drain Results:")
	fmt.Println("====================")

	if total, ok := data["total_sats"].(float64); ok {
		fmt.Printf("Total drained: %.0f sats\n\n", total)
	}

	var filename string
	if saveToFile, ok := data["save_to_file"].(string); ok && saveToFile != "" {
		filename = saveToFile
	}

	if tokensData, ok := data["tokens"].([]interface{}); ok {
		if len(tokensData) == 0 {
			fmt.Println("No tokens created (all balances are zero)")
			return
		}

		if filename != "" {
			err := saveTokensToFile(filename, tokensData, data)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error saving tokens to file: %v\n", err)
			} else {
				fmt.Printf("✓ Tokens saved to: %s\n\n", filename)
			}
		}

		for i, tokenData := range tokensData {
			if tokenMap, ok := tokenData.(map[string]interface{}); ok {
				fmt.Printf("Token %d:\n", i+1)
				if mintURL, ok := tokenMap["mint_url"].(string); ok {
					fmt.Printf("  Mint: %s\n", mintURL)
				}
				if balance, ok := tokenMap["balance_sats"].(float64); ok {
					fmt.Printf("  Balance: %.0f sats\n", balance)
				}
				if token, ok := tokenMap["token"].(string); ok {
					fmt.Printf("  Token: %s\n", token)
				}
				fmt.Println()
			}
		}
	}
}

func saveTokensToFile(filename string, tokensData []interface{}, data map[string]interface{}) error {
	file, err := os.Create(filename)
	if err != nil {
		return fmt.Errorf("failed to create file: %w", err)
	}
	defer file.Close()

	_, err = file.WriteString("# TollGate Wallet Drain\n")
	if err != nil {
		return fmt.Errorf("failed to write header: %w", err)
	}
	_, err = file.WriteString(fmt.Sprintf("# Date: %s\n", time.Now().Format("2006-01-02 15:04:05")))
	if err != nil {
		return fmt.Errorf("failed to write date: %w", err)
	}

	if total, ok := data["total_sats"].(float64); ok {
		_, err = file.WriteString(fmt.Sprintf("# Total: %.0f sats across %d tokens\n\n", total, len(tokensData)))
		if err != nil {
			return fmt.Errorf("failed to write total: %w", err)
		}
	}

	for i, tokenData := range tokensData {
		if tokenMap, ok := tokenData.(map[string]interface{}); ok {
			_, err = file.WriteString(fmt.Sprintf("## Token %d\n", i+1))
			if err != nil {
				return fmt.Errorf("failed to write token header: %w", err)
			}

			if mintURL, ok := tokenMap["mint_url"].(string); ok {
				_, err = file.WriteString(fmt.Sprintf("Mint: %s\n", mintURL))
				if err != nil {
					return fmt.Errorf("failed to write mint URL: %w", err)
				}
			}

			if balance, ok := tokenMap["balance_sats"].(float64); ok {
				_, err = file.WriteString(fmt.Sprintf("Balance: %.0f sats\n", balance))
				if err != nil {
					return fmt.Errorf("failed to write balance: %w", err)
				}
			}

			if token, ok := tokenMap["token"].(string); ok {
				_, err = file.WriteString(fmt.Sprintf("Token: %s\n\n", token))
				if err != nil {
					return fmt.Errorf("failed to write token: %w", err)
				}
			}
		}
	}

	return nil
}

func displayMap(m map[string]interface{}, prefix string) {
	for key, value := range m {
		switch v := value.(type) {
		case string:
			fmt.Printf("%s%s: %s\n", prefix, key, v)
		case int, int64, uint64, float64:
			fmt.Printf("%s%s: %v\n", prefix, key, v)
		case bool:
			fmt.Printf("%s%s: %v\n", prefix, key, v)
		case map[string]interface{}:
			fmt.Printf("%s%s:\n", prefix, key)
			displayMap(v, prefix+"  ")
		case []interface{}:
			fmt.Printf("%s%s:\n", prefix, key)
			displayList(v, prefix+"  ")
		default:
			fmt.Printf("%s%s: %v\n", prefix, key, v)
		}
	}
}

// displayList renders a slice value element by element instead of dumping it
// with %v (which leaks Go map syntax for record lists such as config apply's
// per-setting report). Map elements go through the same recursive renderer as
// every other record; scalars print as plain list items.
func displayList(items []interface{}, prefix string) {
	for _, item := range items {
		if m, ok := item.(map[string]interface{}); ok {
			displayMap(m, prefix)
		} else {
			fmt.Printf("%s- %v\n", prefix, item)
		}
	}
}

func displayUpstreamScanResults(networks []interface{}) {
	fmt.Println()
	fmt.Printf("%-30s  %-8s  %-5s  %-20s  %s\n", "SSID", "Signal", "Ch", "Encryption", "Radio")
	fmt.Println(strings.Repeat("-", 80))
	for i, n := range networks {
		if m, ok := n.(map[string]interface{}); ok {
			ssid := ""
			if s, ok := m["ssid"].(string); ok {
				ssid = s
			}
			signal := ""
			if s, ok := m["signal"].(float64); ok {
				signal = fmt.Sprintf("%.0f dBm", s)
			}
			channel := ""
			if s, ok := m["channel"].(string); ok {
				channel = s
			}
			encryption := ""
			if s, ok := m["encryption"].(string); ok {
				encryption = s
			}
			radio := ""
			if s, ok := m["radio"].(string); ok {
				radio = s
			}
			fmt.Printf("%-30s  %-8s  %-5s  %-20s  %s\n", ssid, signal, channel, encryption, radio)
			_ = i
		}
	}
	fmt.Printf("\nTotal: %d network(s)\n", len(networks))
}

func displayUpstreamSTAList(stas []interface{}) {
	fmt.Println()
	fmt.Printf("%-20s  %-10s  %-10s  %s\n", "SSID", "STATUS", "RADIO", "ENCRYPTION")
	fmt.Println(strings.Repeat("-", 55))
	for _, s := range stas {
		if m, ok := s.(map[string]interface{}); ok {
			ssid := ""
			if v, ok := m["ssid"].(string); ok {
				ssid = v
			}
			status := ""
			if v, ok := m["status"].(string); ok {
				status = v
			}
			radio := ""
			if v, ok := m["radio"].(string); ok {
				radio = v
			}
			encryption := ""
			if v, ok := m["encryption"].(string); ok {
				encryption = v
			}
			fmt.Printf("%-20s  %-10s  %-10s  %s\n", ssid, status, radio, encryption)
		}
	}
	fmt.Printf("\n%d upstream STA(s) configured.\n", len(stas))
}
