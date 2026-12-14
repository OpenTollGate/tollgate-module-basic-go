package cli

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
	"github.com/sirupsen/logrus"
)

const (
	DefaultSocketPath = "/var/run/tollgate.sock"
	SocketPermissions = 0660
)

func getSocketPath() string {
	if dir := os.Getenv("TOLLGATE_TEST_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "tollgate.sock")
	}
	return DefaultSocketPath
}

var cliLogger = logrus.WithField("module", "cli")

// CLIServer handles Unix socket communication for CLI commands
type CLIServer struct {
	configManager    *config_manager.ConfigManager
	merchantProvider merchant.MerchantProvider
	connector        wireless_gateway_manager.ConnectorInterface
	scanner          wireless_gateway_manager.ScannerInterface
	upstreamManager  *wireless_gateway_manager.UpstreamManager
	peeringProvider  PeeringStatusProvider
	startTime        time.Time
	listener         net.Listener
	// running is read by the accept loop (another goroutine) and written
	// by Stop — an atomic, because a plain bool here was a data race the
	// socket-ownership tests tripped under -race (#504 audit fallout).
	running atomic.Bool
}

// isStaleSocket reports whether a dial failure proves no daemon is serving
// on the socket: for a unix socket that is "connection refused" (a file
// exists but nothing accepts on it) or the file being absent. Any other
// failure — permission denied, a timeout — leaves ownership undetermined,
// and the caller must refuse rather than remove.
func isStaleSocket(err error) bool {
	if err == nil {
		return false
	}
	// errors.Is unwraps the net.OpError → os.SyscallError → ENOENT chain;
	// os.IsNotExist alone does not, and an absent socket must read as
	// stale (nothing is listening on a file that is not there).
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	var sysErr *os.SyscallError
	if errors.As(err, &sysErr) && sysErr.Syscall == "connect" {
		return errors.Is(sysErr.Err, syscall.ECONNREFUSED)
	}
	return false
}

func NewCLIServer(configManager *config_manager.ConfigManager, merchantProvider merchant.MerchantProvider, connector wireless_gateway_manager.ConnectorInterface, scanner wireless_gateway_manager.ScannerInterface, upstreamManager *wireless_gateway_manager.UpstreamManager) *CLIServer {
	return &CLIServer{
		configManager:    configManager,
		merchantProvider: merchantProvider,
		connector:        connector,
		scanner:          scanner,
		upstreamManager:  upstreamManager,
		startTime:        time.Now(),
	}
}

// SetPeeringStatusProvider wires the live upstream-session view used by the
// admin board. It is optional: a CLI-only build still answers with no peers.
func (s *CLIServer) SetPeeringStatusProvider(p PeeringStatusProvider) {
	s.peeringProvider = p
}

func (s *CLIServer) manualPauseDuration() time.Duration {
	if s.configManager == nil {
		return 120 * time.Second
	}
	cfg := s.configManager.GetConfig()
	if cfg != nil && cfg.UpstreamWifi.ManualPauseSeconds > 0 {
		return time.Duration(cfg.UpstreamWifi.ManualPauseSeconds) * time.Second
	}
	return 120 * time.Second
}

// claimSocketLock holds an exclusive flock on the sidecar lock file next
// to the CLI socket, serializing Start's probe → remove → bind across
// processes. Closing the returned file (or process death) drops the lock.
func claimSocketLock(socketPath string) (*os.File, error) {
	f, err := os.OpenFile(socketPath+".lock", os.O_CREATE|os.O_RDWR, SocketPermissions)
	if err != nil {
		return nil, fmt.Errorf("cannot open the CLI socket claim lock %s: %v", socketPath+".lock", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot lock the CLI socket claim lock %s: %v", socketPath+".lock", err)
	}
	return f, nil
}

// Start begins listening on the Unix socket
func (s *CLIServer) Start() error {
	socketPath := getSocketPath()

	// AF_UNIX's sun_path is 108 bytes; at or over it, bind AND dial fail
	// with a bare EINVAL that reads like an ownership problem ("cannot
	// determine ownership of existing socket") while the path may not even
	// exist. Fail with the actual cause instead (#1167/#1166: a test
	// config dir under a long TMPDIR produced exactly-108-byte paths that
	// flaked deterministically by random-suffix length).
	if len(socketPath) >= 108 {
		return fmt.Errorf("CLI socket path is %d bytes, at or over the AF_UNIX sun_path limit (108): %s — relocate the config dir to a shorter path (tests: set TOLLGATE_TEST_CONFIG_DIR)", len(socketPath), socketPath)
	}

	// A socket file can be leftover debris (crashed daemon) or the live
	// surface of a RUNNING daemon. Removing it unconditionally — the old
	// behavior — let a second daemon steal the CLI surface from a healthy
	// first one: the file is gone, the new daemon binds its own socket, and
	// every `tollgate` command executes against the second (wallet-less,
	// degraded) process while the first keeps the wallet (#504). Distinguish
	// the two cases by dialing: a daemon that answers owns the socket, and
	// this start must refuse; a connect refusal means nothing is listening
	// and the file is safe to reclaim. The claim lock serializes
	// concurrent starters: the winner binds and releases; every loser then
	// dials a live socket and refuses instead of removing it.
	claim, err := claimSocketLock(socketPath)
	if err != nil {
		return err
	}
	defer claim.Close()

	if conn, derr := net.DialTimeout("unix", socketPath, 2*time.Second); derr == nil {
		conn.Close()
		return fmt.Errorf("another tollgate daemon is already serving on %s — "+
			"refusing to replace its CLI socket (stop it first)", socketPath)
	} else if !isStaleSocket(derr) {
		return fmt.Errorf("cannot determine ownership of existing socket %s: %v", socketPath, derr)
	}

	// Remove existing socket file if it exists
	if rerr := os.Remove(socketPath); rerr != nil && !os.IsNotExist(rerr) {
		return fmt.Errorf("failed to remove existing socket: %v", rerr)
	}

	// Create Unix socket listener
	listener, lerr := net.Listen("unix", socketPath)
	if lerr != nil {
		return fmt.Errorf("failed to create Unix socket: %v", lerr)
	}

	// Set socket permissions so CLI can access it
	if err := os.Chmod(getSocketPath(), SocketPermissions); err != nil {
		listener.Close()
		return fmt.Errorf("failed to set socket permissions: %v", err)
	}

	s.listener = listener
	s.running.Store(true)

	cliLogger.WithField("socket_path", getSocketPath()).Info("CLI server started")

	// Accept connections in a goroutine
	go s.acceptConnections()

	return nil
}

// Stop shuts down the CLI server
func (s *CLIServer) Stop() error {
	if !s.running.Load() {
		return nil
	}

	s.running.Store(false)

	if s.listener != nil {
		s.listener.Close()
	}

	// Clean up socket file
	os.Remove(getSocketPath())

	cliLogger.Info("CLI server stopped")
	return nil
}

// acceptConnections handles incoming connections
func (s *CLIServer) acceptConnections() {
	for s.running.Load() {
		conn, err := s.listener.Accept()
		if err != nil {
			if s.running.Load() {
				cliLogger.WithError(err).Error("Failed to accept connection")
			}
			continue
		}

		go s.handleConnection(conn)
	}
}

// handleConnection processes a single CLI connection
func (s *CLIServer) handleConnection(conn net.Conn) {
	defer conn.Close()

	// Use a buffered reader with larger buffer to handle long cashu tokens
	reader := bufio.NewReaderSize(conn, 8192) // 8KB buffer

	// Read until newline (our protocol sends data + \n)
	data, err := reader.ReadBytes('\n')
	if err != nil {
		cliLogger.WithError(err).Error("Failed to read from connection")
		return
	}

	// Remove the trailing newline
	if len(data) > 0 && data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}

	cliLogger.WithField("data_length", len(data)).Debug("Received CLI message")

	var msg CLIMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		cliLogger.WithError(err).Error("Failed to unmarshal CLI message")
		s.sendError(conn, fmt.Sprintf("Invalid JSON: %v", err))
		return
	}

	if msg.Command == "upstream" && len(msg.Args) >= 2 && msg.Args[0] == "connect" {
		s.handleUpstreamConnectStreaming(conn, msg)
		return
	}

	response := s.processCommand(msg)
	s.sendResponse(conn, response)
}

// processCommand executes the CLI command and returns a response
func (s *CLIServer) processCommand(msg CLIMessage) CLIResponse {
	cliLogger.WithFields(logrus.Fields{
		"command": msg.Command,
	}).Debug("Processing CLI command")

	switch msg.Command {
	case "wallet":
		return s.handleWalletCommand(msg.Args, msg.Flags)
	case "network":
		return s.handleNetworkCommand(msg.Args, msg.Flags)
	case "upstream":
		return s.handleUpstreamCommand(msg.Args, msg.Flags)
	case "status":
		return s.handleStatusCommand(msg.Args, msg.Flags)
	case "version":
		return s.handleVersionCommand()
	case "config":
		return s.handleConfigCommand(msg.Args, msg.Flags)
	case "health":
		return s.handleHealthCommand()
	default:
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Unknown command: %s", msg.Command),
			Timestamp: time.Now(),
		}
	}
}

// handleWalletCommand processes wallet-related commands
func (s *CLIServer) handleWalletCommand(args []string, flags map[string]string) CLIResponse {
	if len(args) == 0 {
		return CLIResponse{
			Success:   false,
			Error:     "Wallet command requires an action (drain, balance, info)",
			Timestamp: time.Now(),
		}
	}

	action := args[0]
	switch action {
	case "drain":
		return s.handleWalletDrain(args[1:], flags)
	case "balance":
		return s.handleWalletBalance()
	case "info":
		return s.handleWalletInfo()
	case "fund":
		return s.handleWalletFund(args[1:], flags)
	case "issue":
		return s.handleWalletIssue(args[1:], flags)
	default:
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Unknown wallet action: %s (supported: drain, balance, info, fund, issue)", action),
			Timestamp: time.Now(),
		}
	}
}

// handleWalletIssue issues custom-unit ecash on request and returns the
// serialized token. The token is the product: it goes to the customer, who
// holds it and spends it in small transactions.
//
// Arguments are positional and validated in the merchant layer rather than
// here, so the safety checks live with the money code and are covered by its
// tests.
func (s *CLIServer) handleWalletIssue(issueArgs []string, flags map[string]string) CLIResponse {
	if len(issueArgs) < 2 {
		return CLIResponse{
			Success:   false,
			Error:     "Issue command requires an amount and a unit: wallet issue <amount> <unit> [mint-url]",
			Timestamp: time.Now(),
		}
	}
	amount, err := strconv.ParseUint(issueArgs[0], 10, 64)
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid amount %q: must be a whole number", issueArgs[0]),
			Timestamp: time.Now(),
		}
	}
	unit := issueArgs[1]

	m := s.merchantProvider.GetMerchant()
	if m == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Merchant not available",
			Timestamp: time.Now(),
		}
	}

	// Default to the single configured mint when the caller does not name one:
	// the common case is a router with exactly one operator mint.
	mintURL := ""
	if len(issueArgs) >= 3 {
		mintURL = issueArgs[2]
	}
	if mintURL == "" {
		mintURL = m.DefaultIssuanceMint(unit)
	}
	if mintURL == "" {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("No mint configured for unit %q; pass a mint URL explicitly", unit),
			Timestamp: time.Now(),
		}
	}

	token, err := m.IssueOnRequest(mintURL, unit, amount)
	if err != nil {
		cliLogger.WithError(err).WithField("unit", unit).Error("Issuance failed")
		return CLIResponse{
			Success:   false,
			Error:     err.Error(),
			Timestamp: time.Now(),
		}
	}

	cliLogger.WithFields(logrus.Fields{"amount": amount, "unit": unit}).Info("Issued ecash on request")
	return CLIResponse{
		Success: true,
		Message: fmt.Sprintf("Issued %d %s", amount, unit),
		Data: map[string]interface{}{
			"amount": amount,
			"unit":   unit,
			"mint":   mintURL,
			"token":  token,
		},
		Timestamp: time.Now(),
	}
}

// handleWalletDrain processes the wallet drain command
func (s *CLIServer) handleWalletDrain(drainArgs []string, flags map[string]string) CLIResponse {
	if len(drainArgs) == 0 {
		return CLIResponse{
			Success:   false,
			Error:     "Drain command requires a type: 'cashu' (lightning not yet supported)",
			Timestamp: time.Now(),
		}
	}

	drainType := drainArgs[0]
	switch drainType {
	case "cashu":
		return s.handleCashuDrain(flags)
	case "lightning":
		return CLIResponse{
			Success:   false,
			Error:     "Lightning drain not yet implemented",
			Timestamp: time.Now(),
		}
	default:
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Unknown drain type: %s (supported: cashu)", drainType),
			Timestamp: time.Now(),
		}
	}
}

// handleCashuDrain drains all wallet balances to Cashu tokens for each mint.
// The per-mint drains are independent and individually irreversible: each
// success is journaled before the next mint is attempted, and a per-mint
// failure is collected and reported without discarding earlier tokens.
func (s *CLIServer) handleCashuDrain(flags map[string]string) CLIResponse {
	m := s.merchantProvider.GetMerchant()
	if m == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Merchant not available",
			Timestamp: time.Now(),
		}
	}

	// Get ALL mints from the wallet (not just configured accepted mints)
	// This ensures we can drain funds even from mints that are no longer configured
	allMintBalances := m.GetAllMintBalances()
	if len(allMintBalances) == 0 {
		return CLIResponse{
			Success:   false,
			Error:     "No mints found in wallet",
			Timestamp: time.Now(),
		}
	}

	var tokens []CashuToken
	var drainErrors []MintDrainError
	var totalDrained uint64

	// For each mint in the wallet, drain if balance > 0
	for mintURL, balance := range allMintBalances {

		if balance == 0 {
			cliLogger.WithField("mint", mintURL).Debug("Skipping mint with zero balance")
			continue
		}

		// Use DrainMint instead of CreatePaymentToken to avoid fee-related issues
		// DrainMint extracts all available balance without trying to add fees
		tokenString, actualAmount, err := m.DrainMint(mintURL)
		if err != nil {
			cliLogger.WithFields(logrus.Fields{
				"mint":    mintURL,
				"balance": balance,
				"error":   err,
			}).Error("Failed to drain mint")

			drainErrors = append(drainErrors, MintDrainError{
				MintURL: mintURL,
				Error:   err.Error(),
			})
			continue
		}

		token := CashuToken{
			MintURL: mintURL,
			Balance: actualAmount,
			Token:   tokenString,
		}
		tokens = append(tokens, token)
		totalDrained += actualAmount

		// The swap at the mint already happened and is irreversible: this
		// token is now the only spendable representation of those funds.
		// Make it durably recoverable before attempting any further mint,
		// so neither a later mint's failure nor a crash can lose it.
		if journalErr := appendDrainJournal(mintURL, actualAmount, tokenString); journalErr != nil {
			cliLogger.WithFields(logrus.Fields{
				"mint":  mintURL,
				"error": journalErr,
			}).Error("Drained mint but failed to journal token; not draining further mints")

			drainErrors = append(drainErrors, MintDrainError{
				MintURL: mintURL,
				Error:   fmt.Sprintf("drained %d sats but could not make the token durable (%v); the token is included in this response only", actualAmount, journalErr),
			})
			break
		}

		cliLogger.WithFields(logrus.Fields{
			"mint":    mintURL,
			"balance": actualAmount,
		}).Info("Created drain token")
	}

	if len(drainErrors) > 0 {
		return partialDrainResponse(flags, tokens, drainErrors, totalDrained)
	}

	if len(tokens) == 0 {
		return CLIResponse{
			Success: true,
			Message: "No tokens to drain - all mint balances are zero",
			Data: WalletDrainResult{
				Success: true,
				Tokens:  []CashuToken{},
				Total:   0,
			},
			Timestamp: time.Now(),
		}
	}

	result := WalletDrainResult{
		Success: true,
		Tokens:  tokens,
		Total:   totalDrained,
	}

	// Include filename in result if requested - client will handle saving
	if filename, ok := flags["save_to_file"]; ok && filename != "" {
		return CLIResponse{
			Success: true,
			Message: fmt.Sprintf("Successfully drained %d sats from %d mints", totalDrained, len(tokens)),
			Data: map[string]interface{}{
				"tokens":       tokens,
				"total_sats":   totalDrained,
				"save_to_file": filename,
			},
			Timestamp: time.Now(),
		}
	}

	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("Successfully drained %d sats from %d mints", totalDrained, len(tokens)),
		Data:      result,
		Timestamp: time.Now(),
	}
}

// partialDrainResponse builds the explicit partial-failure result: the
// operation is not atomic, so every successfully produced token is
// reported alongside the per-mint failures. The save_to_file flag is
// honored so plain-mode clients persist whatever was drained.
func partialDrainResponse(flags map[string]string, tokens []CashuToken, drainErrors []MintDrainError, totalDrained uint64) CLIResponse {
	if tokens == nil {
		tokens = []CashuToken{}
	}

	var message string
	if len(tokens) > 0 {
		message = fmt.Sprintf("Partially drained %d sats from %d mint(s); %d mint(s) failed", totalDrained, len(tokens), len(drainErrors))
	} else {
		message = fmt.Sprintf("Failed to drain %d mint(s); no tokens produced", len(drainErrors))
	}

	// Summary error keeps the historical "Failed to drain mint %s: %v"
	// phrasing per mint, so string-matching automation keeps working.
	summaries := make([]string, len(drainErrors))
	for i, drainErr := range drainErrors {
		summaries[i] = fmt.Sprintf("Failed to drain mint %s: %s", drainErr.MintURL, drainErr.Error)
	}

	if filename, ok := flags["save_to_file"]; ok && filename != "" {
		return CLIResponse{
			Success: false,
			Message: message,
			Data: map[string]interface{}{
				"success":      false,
				"partial":      len(tokens) > 0,
				"tokens":       tokens,
				"errors":       drainErrors,
				"total_sats":   totalDrained,
				"save_to_file": filename,
			},
			Error:     strings.Join(summaries, "; "),
			Timestamp: time.Now(),
		}
	}

	return CLIResponse{
		Success: false,
		Message: message,
		Data: WalletDrainResult{
			Success: false,
			Partial: len(tokens) > 0,
			Tokens:  tokens,
			Errors:  drainErrors,
			Total:   totalDrained,
		},
		Error:     strings.Join(summaries, "; "),
		Timestamp: time.Now(),
	}
}

// handleWalletBalance returns the current wallet balance
func (s *CLIServer) handleWalletBalance() CLIResponse {
	m := s.merchantProvider.GetMerchant()
	if m == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Merchant not available",
			Timestamp: time.Now(),
		}
	}

	// Get total wallet balance from merchant
	totalBalance := m.GetBalance()

	return CLIResponse{
		Success: true,
		Message: fmt.Sprintf("Total wallet balance: %d sats", totalBalance),
		Data: WalletInfo{
			Balance: totalBalance,
		},
		Timestamp: time.Now(),
	}
}

// handleWalletInfo returns detailed wallet information
func (s *CLIServer) handleWalletInfo() CLIResponse {
	m := s.merchantProvider.GetMerchant()
	if m == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Merchant not available",
			Timestamp: time.Now(),
		}
	}

	// Get total wallet balance from merchant
	totalBalance := m.GetBalance()

	// Get ALL mints from the wallet (not just configured accepted mints)
	// This shows all mints that have funds, even if they're no longer configured
	allMintBalances := m.GetAllMintBalances()

	// Filter to only show mints with non-zero balances
	// Convert to map[string]interface{} for proper JSON serialization
	mintBalances := make(map[string]interface{})
	for mintURL, balance := range allMintBalances {
		if balance > 0 {
			mintBalances[mintURL] = balance
		}
	}

	return CLIResponse{
		Success: true,
		Message: fmt.Sprintf("Wallet info - Total: %d sats across %d mints", totalBalance, len(mintBalances)),
		Data: map[string]interface{}{
			"total_balance": totalBalance,
			"mint_count":    len(mintBalances),
			"mint_balances": mintBalances,
		},
		Timestamp: time.Now(),
	}
}

// handleWalletFund processes the wallet fund command
func (s *CLIServer) handleWalletFund(fundArgs []string, flags map[string]string) CLIResponse {
	if len(fundArgs) == 0 {
		return CLIResponse{
			Success:   false,
			Error:     "Fund command requires a cashu token argument",
			Timestamp: time.Now(),
		}
	}

	cashuToken := fundArgs[0]
	if cashuToken == "" {
		return CLIResponse{
			Success:   false,
			Error:     "Cashu token cannot be empty",
			Timestamp: time.Now(),
		}
	}

	m := s.merchantProvider.GetMerchant()
	if m == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Merchant not available",
			Timestamp: time.Now(),
		}
	}

	// Fund the wallet using the merchant interface
	cliLogger.WithField("token_length", len(cashuToken)).Debug("Attempting to fund wallet")

	amountReceived, err := m.Fund(cashuToken)
	if err != nil {
		cliLogger.WithError(err).Error("Failed to fund wallet via merchant")
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to fund wallet: %v", err),
			Timestamp: time.Now(),
		}
	}

	cliLogger.WithField("amount", amountReceived).Info("Successfully funded wallet")

	return CLIResponse{
		Success: true,
		Message: fmt.Sprintf("Successfully funded wallet with %d sats", amountReceived),
		Data: map[string]interface{}{
			"amount_received": amountReceived,
		},
		Timestamp: time.Now(),
	}
}

// handleStatusCommand returns service status
func (s *CLIServer) handleStatusCommand(args []string, flags map[string]string) CLIResponse {
	uptime := time.Since(s.startTime)

	status := ServiceStatus{
		Running:   true,
		Version:   GetVersionInfo(),
		Uptime:    uptime.String(),
		ConfigOK:  s.configManager != nil,
		WalletOK:  s.merchantProvider != nil && s.merchantProvider.GetMerchant() != nil,
		NetworkOK: s.upstreamManager != nil && s.upstreamManager.CheckConnectivity(),
	}
	// Optional-interface assertion (#824): MerchantDegraded (and only it)
	// carries the degraded story; a full merchant answers nothing and the
	// defaults (false, "") hold. Assertion rather than an interface method
	// so every MerchantInterface implementer needs no change.
	if s.merchantProvider != nil {
		if m := s.merchantProvider.GetMerchant(); m != nil {
			if info, ok := m.(interface {
				WalletDegradedInfo() (bool, string)
			}); ok {
				status.WalletDegraded, status.WalletReason = info.WalletDegradedInfo()
			}
		}
	}

	return CLIResponse{
		Success:   true,
		Message:   "Service status retrieved",
		Data:      status,
		Timestamp: time.Now(),
	}
}

// handleVersionCommand returns version information
func (s *CLIServer) handleVersionCommand() CLIResponse {
	return CLIResponse{
		Success:   true,
		Message:   GetFormattedVersionInfo(),
		Data:      GetFullVersionInfo(),
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleHealthCommand() CLIResponse {
	walletOK := false
	degraded, reason := false, ""
	if s.merchantProvider != nil {
		if m := s.merchantProvider.GetMerchant(); m != nil {
			walletOK = true
			// Same optional-interface assertion as `status`: a degraded
			// merchant is present but cannot sell, and `health` must say so.
			if info, ok := m.(interface {
				WalletDegradedInfo() (bool, string)
			}); ok {
				degraded, reason = info.WalletDegradedInfo()
			}
		}
	}

	status, message := "ok", "healthy"
	if degraded {
		status = "degraded"
		message = "degraded: " + reason
	}

	health := map[string]interface{}{
		"status":          status,
		"version":         GetVersionInfo(),
		"config_ok":       s.configManager != nil,
		"wallet_ok":       walletOK, // unchanged: the merchant object exists
		"wallet_degraded": degraded,
		"wallet_reason":   reason,
		"uptime":          time.Since(s.startTime).String(),
	}
	return CLIResponse{
		Success:   true,
		Message:   message,
		Data:      health,
		Timestamp: time.Now(),
	}
}

// sendResponse sends a CLIResponse back to the client
func (s *CLIServer) sendResponse(conn net.Conn, response CLIResponse) {
	data, err := json.Marshal(response)
	if err != nil {
		cliLogger.WithError(err).Error("Failed to marshal response")
		return
	}

	conn.Write(data)
	conn.Write([]byte("\n"))
}

func (s *CLIServer) sendProgress(conn net.Conn, step, message string) {
	s.sendResponse(conn, CLIResponse{
		Progress:  step + " " + message,
		Timestamp: time.Now(),
	})
}

// sendError sends an error response to the client
func (s *CLIServer) sendError(conn net.Conn, errorMsg string) {
	response := CLIResponse{
		Success:   false,
		Error:     errorMsg,
		Timestamp: time.Now(),
	}
	s.sendResponse(conn, response)
}

func (s *CLIServer) handleUpstreamCommand(args []string, flags map[string]string) CLIResponse {
	if len(args) == 0 {
		return CLIResponse{
			Success:   false,
			Error:     "Upstream command requires a subcommand (scan, connect, list, remove)",
			Timestamp: time.Now(),
		}
	}

	if s.connector == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Gateway manager not available",
			Timestamp: time.Now(),
		}
	}

	subcommand := args[0]
	switch subcommand {
	case "scan":
		return s.handleUpstreamScan()
	case "discover":
		return s.handleUpstreamDiscover()
	case "publish":
		return s.handleUpstreamPublish(args[1:])
	case "explain":
		return s.handleUpstreamExplain(args[1:])
	case "retract":
		return s.handleUpstreamRetract(args[1:])
	case "connect":
		return s.handleUpstreamConnect(args[1:])
	case "list-upstream":
		return s.handleUpstreamList()
	case "remove-upstream":
		if len(args) < 2 {
			return CLIResponse{
				Success:   false,
				Error:     "remove-upstream requires an SSID argument",
				Timestamp: time.Now(),
			}
		}
		return s.handleUpstreamRemove(args[1])
	case "known":
		return s.handleUpstreamKnown()
	default:
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Unknown upstream subcommand: %s (supported: scan, connect, list-upstream, remove-upstream, known)", subcommand),
			Timestamp: time.Now(),
		}
	}
}

// handleUpstreamRetract asks relays to delete previously published entries.
//
// This is the only remedy the protocol offers and it is best-effort: a relay
// may ignore a deletion, and may already have served the event. The response
// says so rather than implying the publication is gone.
func (s *CLIServer) handleUpstreamRetract(args []string) CLIResponse {
	ids := make([]string, 0, len(args))
	for _, a := range args {
		if id := strings.TrimSpace(a); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return CLIResponse{Success: false, Error: "retract requires at least one event id", Timestamp: time.Now()}
	}
	cfg := s.configManager.GetConfig()
	if cfg == nil {
		return CLIResponse{Success: false, Error: "no configuration", Timestamp: time.Now()}
	}
	relays := cfg.UpstreamWifi.DiscoveryRelays
	if len(relays) == 0 {
		return CLIResponse{Success: false, Error: "retraction is disabled: upstream_wifi.discovery_relays is empty", Timestamp: time.Now()}
	}
	sk, err := s.publishKey()
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ev, err := retractEntry(ctx, sk, relays, ids, time.Now())
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}
	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("Asked %d relay(s) to delete %d entry/entries; relays may ignore it", len(relays), len(ids)),
		Data:      map[string]string{"event_id": ev.ID, "pubkey": ev.PubKey},
		Timestamp: time.Now(),
	}
}

// handleUpstreamExplain answers "would this venue be admitted, and why" with
// the same rule the candidate filter uses. Read-only: it joins nothing, writes
// nothing, and fetches only the consent record the manifest names.
func (s *CLIServer) handleUpstreamExplain(args []string) CLIResponse {
	ssid := ""
	if len(args) > 0 {
		ssid = strings.TrimSpace(args[0])
	}
	if ssid == "" {
		return CLIResponse{Success: false, Error: "explain requires an SSID argument", Timestamp: time.Now()}
	}
	if s.upstreamManager == nil {
		return CLIResponse{Success: false, Error: "upstream manager not available", Timestamp: time.Now()}
	}
	admitted, reason := s.upstreamManager.ExplainVenue(ssid, "none")
	return CLIResponse{
		Success: true,
		Message: ssid,
		Data: map[string]interface{}{
			"ssid":     ssid,
			"admitted": admitted,
			"reason":   reason,
		},
		Timestamp: time.Now(),
	}
}

// handleUpstreamPublish announces the operator's own network on the map.
//
// Only an open network can be published here, and only one the operator names:
// the guard refuses the management SSID, and the entry builder has no field
// for a password. Publishing an upstream venue's credential is a different
// path that requires the venue's explicit consent.
func (s *CLIServer) handleUpstreamPublish(args []string) CLIResponse {
	ssid := ""
	if len(args) > 0 {
		ssid = strings.TrimSpace(args[0])
	}
	if ssid == "" {
		// No argument means "my guest network", which is the only network this
		// path may publish without an operator naming something else.
		ssid = resolveGuestSSID(getUCIValue)
	}
	if ssid == "" {
		return CLIResponse{Success: false, Error: "publish requires an SSID argument", Timestamp: time.Now()}
	}
	cfg := s.configManager.GetConfig()
	if cfg == nil {
		return CLIResponse{Success: false, Error: "no configuration", Timestamp: time.Now()}
	}
	// The management SSID is a device fact, not a config field: config's
	// private_ssid is empty by default and means "keep what the router has",
	// so the authoritative name is the one the private radio broadcasts. A
	// hardware run published the management SSID before this was fixed.
	privateSSID := resolvePrivateSSID(cfg.PrivateSSID, getUCIValue)
	if isManagementSSID(ssid, privateSSID) {
		return CLIResponse{Success: false, Error: "refusing to publish the management network", Timestamp: time.Now()}
	}
	geohash := strings.TrimSpace(cfg.UpstreamWifi.LocationGeohash)
	if geohash == "" {
		return CLIResponse{Success: false, Error: "publishing is disabled: upstream_wifi.location_geohash is empty", Timestamp: time.Now()}
	}
	relays := cfg.UpstreamWifi.DiscoveryRelays
	if len(relays) == 0 {
		return CLIResponse{Success: false, Error: "publishing is disabled: upstream_wifi.discovery_relays is empty", Timestamp: time.Now()}
	}
	sk, err := s.publishKey()
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}

	entry := openwifi_source.PublishEntry{
		SSID:     ssid,
		Geohash:  geohash,
		Security: "None",
		Captive:  true,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ev, err := publishEntry(ctx, sk, relays, entry, time.Now())
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}
	return CLIResponse{
		Success: true,
		Message: fmt.Sprintf("Published '%s' as an open network", ssid),
		Data: map[string]string{
			"event_id": ev.ID,
			"pubkey":   ev.PubKey,
		},
		Timestamp: time.Now(),
	}
}

// publishKey returns the key that signs the operator's own announcements. The
// owner identity is preferred; any owned identity with a key is a fallback.
func (s *CLIServer) publishKey() (string, error) {
	ids := s.configManager.GetIdentities()
	if ids != nil {
		for _, id := range ids.OwnedIdentities {
			if id.Name == "owner" && strings.TrimSpace(id.PrivateKey) != "" {
				return id.PrivateKey, nil
			}
		}
		for _, id := range ids.OwnedIdentities {
			if strings.TrimSpace(id.PrivateKey) != "" {
				return id.PrivateKey, nil
			}
		}
	}
	return "", fmt.Errorf("publish: no owned identity with a private key")
}

// handleUpstreamDiscover runs one map subscription and returns suggestions for
// networks the operator already declared. It writes nothing and adopts
// nothing: an entry the manifest does not name is not even returned.
func (s *CLIServer) handleUpstreamDiscover() CLIResponse {
	cfg := s.configManager.GetConfig()
	if cfg == nil {
		return CLIResponse{Success: false, Error: "no configuration", Timestamp: time.Now()}
	}

	view := &configView{
		Location: cfg.UpstreamWifi.LocationGeohash,
		Relays:   cfg.UpstreamWifi.DiscoveryRelays,
	}
	for _, entry := range cfg.UpstreamWifi.ConsentManifest {
		view.Manifest = append(view.Manifest, entry.Match)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	suggestions, err := discoverVenues(ctx, view, time.Now())
	if err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}
	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("%d suggestion(s)", len(suggestions)),
		Data:      suggestions,
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleUpstreamScan() CLIResponse {
	networks, err := s.scanner.ScanAllRadios()
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to scan networks: %v", err),
			Timestamp: time.Now(),
		}
	}

	var result []UpstreamNetwork
	for _, net := range networks {
		result = append(result, UpstreamNetwork{
			SSID:                   net.SSID,
			Signal:                 net.Signal,
			Encryption:             net.Encryption,
			BSSID:                  net.BSSID,
			Radio:                  net.Radio,
			Band:                   net.Band,
			IsTollGate:             net.IsTollGate,
			AdvertisedPricePerStep: net.AdvertisedPricePerStep,
			AdvertisedStepSize:     net.AdvertisedStepSize,
			IsReseller:             net.IsReseller,
			HasInternet:            net.HasInternet,
			OpenNetwork:            net.OpenNetwork,
			MintURL:                net.MintURL,
			Pubkey:                 hex.EncodeToString(net.Pubkey),
		})
	}

	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("Found %d network(s)", len(result)),
		Data:      result,
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleUpstreamKnown() CLIResponse {
	if s.upstreamManager == nil || s.upstreamManager.DiscoveryLog == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Discovery logging not available",
			Timestamp: time.Now(),
		}
	}

	summary := s.upstreamManager.DiscoveryLog.Summary()
	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("%d TollGates discovered across %d scans", summary.TollGateCount, summary.TotalScans),
		Data:      summary,
		Timestamp: time.Now(),
	}
}

// bestBSSIDForSSID returns the strongest scanned BSSID for ssid (optionally
// restricted to a radio), or "" when the scan carried no BSSIDs. A manual
// connect pins the same upstream the scan ranked best: one SSID can be served
// by several BSSIDs across different upstream networks, some without internet.
func bestBSSIDForSSID(networks []wireless_gateway_manager.NetworkInfo, ssid, radio string) string {
	best := ""
	bestSignal := -1 << 30
	for _, n := range networks {
		if n.SSID != ssid || n.BSSID == "" {
			continue
		}
		if radio != "" && n.Radio != radio {
			continue
		}
		if n.Signal > bestSignal {
			bestSignal = n.Signal
			best = n.BSSID
		}
	}
	return best
}

// savedUpstreamPassphrase resolves exactly one personal/open STA on wwan.
// Keep UCI output and errors private: callers receive fixed diagnostic text.
func (s *CLIServer) savedUpstreamPassphrase(ssid string, sections []wireless_gateway_manager.STASection) (string, error) {
	var saved *wireless_gateway_manager.STASection
	for i := range sections {
		if sections[i].SSID != ssid {
			continue
		}
		if saved != nil {
			return "", errors.New("saved upstream is ambiguous; enter a passphrase explicitly")
		}
		saved = &sections[i]
	}
	if saved == nil {
		return "", errors.New("no saved upstream credential; enter a passphrase")
	}
	if !saved.Disabled {
		return "", errors.New("saved upstream is active; switch away before reconnecting it")
	}
	switch strings.SplitN(saved.Encryption, "+", 2)[0] {
	case "none", "psk", "psk2", "psk-mixed", "sae", "sae-mixed":
	default:
		return "", errors.New("saved upstream encryption does not support passphrase reuse")
	}
	network, err := s.connector.ExecuteUCI("get", "wireless."+saved.Name+".network")
	if err != nil || strings.TrimSpace(network) != "wwan" {
		return "", errors.New("saved upstream is not exclusively on wwan")
	}
	if saved.Encryption == "none" {
		return "", nil
	}
	key, err := s.connector.ExecuteUCI("get", "wireless."+saved.Name+".key")
	if err != nil {
		return "", errors.New("saved upstream credential is unavailable")
	}
	// UCI appends a newline. Preserve spaces in a valid passphrase.
	key = strings.TrimSuffix(key, "\n")
	if key == "" || strings.ContainsAny(key, "\r\n\x00") {
		return "", errors.New("saved upstream credential is unavailable")
	}
	return key, nil
}

func upstreamConnectError(message string, err error, usingSavedCredential bool, passphrase string) string {
	if usingSavedCredential {
		return message + " using the saved profile"
	}
	detail := err.Error()
	if passphrase != "" {
		detail = strings.ReplaceAll(detail, passphrase, "[redacted]")
	}
	return fmt.Sprintf("%s: %s", message, detail)
}

func (s *CLIServer) resolveUpstreamPassphrase(ssid, passphrase, encryption string) (string, bool, error) {
	key, _, saved, err := s.resolveUpstreamCredentials(ssid, passphrase, encryption)
	return key, saved, err
}

// Bind omitted credentials to the saved security mode, never to an arbitrary
// same-SSID advertisement. Preserve configured cipher restrictions on reuse.
func (s *CLIServer) resolveUpstreamCredentials(ssid, passphrase, encryption string) (string, string, bool, error) {
	if passphrase != "" {
		if encryption == "none" {
			return "", "", false, errors.New("open network does not accept a passphrase")
		}
		return passphrase, encryption, false, nil
	}
	sections, err := s.connector.GetSTASections()
	if err != nil {
		return "", "", false, errors.New("saved upstream profiles are unavailable; enter a passphrase")
	}
	var saved *wireless_gateway_manager.STASection
	for i := range sections {
		if sections[i].SSID != ssid {
			continue
		}
		if saved != nil {
			return "", "", false, errors.New("saved upstream is ambiguous; remove duplicate profiles first")
		}
		saved = &sections[i]
	}
	if saved == nil {
		if encryption == "none" {
			return "", encryption, false, nil
		}
		return "", "", false, errors.New("no saved upstream credential; enter a passphrase")
	}
	if strings.SplitN(saved.Encryption, "+", 2)[0] != strings.SplitN(encryption, "+", 2)[0] {
		return "", "", false, errors.New("saved upstream security differs from scan")
	}
	key, err := s.savedUpstreamPassphrase(ssid, sections)
	if err != nil {
		return "", "", false, err
	}
	return key, saved.Encryption, true, nil
}

// Encryption must describe the exact AP selected on this radio, just as the
// BSSID pin does. The first same-SSID entry can belong to another network.
func encryptionForSelectedUpstream(networks []wireless_gateway_manager.NetworkInfo, ssid, radio string) string {
	bssid := bestBSSIDForSSID(networks, ssid, radio)
	for _, n := range networks {
		if n.SSID == ssid && n.Radio == radio && (bssid == "" || n.BSSID == bssid) {
			return n.Encryption
		}
	}
	return ""
}

func (s *CLIServer) handleUpstreamConnect(connectArgs []string) CLIResponse {
	if len(connectArgs) < 1 {
		return CLIResponse{
			Success:   false,
			Error:     "connect requires an SSID argument",
			Timestamp: time.Now(),
		}
	}

	ssid := connectArgs[0]
	var passphrase string
	if len(connectArgs) > 1 {
		passphrase = connectArgs[1]
	}

	if s.upstreamManager != nil {
		writer := s.upstreamManager.BeginManualWriter()
		defer writer.End()
	}

	if err := s.connector.EnsureRadiosEnabled(); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to enable radios: %v", err),
			Timestamp: time.Now(),
		}
	}

	networks, err := s.scanner.ScanAllRadios()
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to scan networks: %v", err),
			Timestamp: time.Now(),
		}
	}

	bestRadio, err := s.scanner.FindBestRadioForSSID(ssid, networks)
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("SSID '%s' not found in scan", ssid),
			Timestamp: time.Now(),
		}
	}

	encryptionStr := encryptionForSelectedUpstream(networks, ssid, bestRadio)

	uciEnc := s.scanner.DetectEncryption(encryptionStr)

	passphrase, uciEnc, usingSavedCredential, err := s.resolveUpstreamCredentials(ssid, passphrase, uciEnc)
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     err.Error(),
			Timestamp: time.Now(),
		}
	}

	if err := s.connector.EnsureWWANSetup(); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to setup wwan: %v", err),
			Timestamp: time.Now(),
		}
	}

	ifaceName, err := s.connector.FindOrCreateSTAForSSID(ssid, passphrase, uciEnc, bestRadio)
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     upstreamConnectError("Failed to create STA interface", err, usingSavedCredential, passphrase),
			Timestamp: time.Now(),
		}
	}

	activeIface := ""
	activeSTA, _ := s.connector.GetActiveSTA()
	if activeSTA != nil {
		activeIface = activeSTA.Name
	}

	// #880: pause the auto-manager BEFORE the switch. SwitchUpstream parks
	// for the whole DHCP wait (up to dhcp_timeout_seconds), and an unpaused
	// fast-check tick that reads the mid-join radio as not-associated
	// counter-switches to a disabled section — undoing both the join and
	// the competitor sweep inside the switch (#848). The pause also covers
	// the failure/revert path deliberately: the radio has just churned, and
	// an immediate manager scan would race the revert the same way.
	if s.upstreamManager != nil {
		s.upstreamManager.PauseConnectivityChecks(s.manualPauseDuration())
	}

	if err := s.connector.SwitchUpstream(activeIface, ifaceName, ssid, bestBSSIDForSSID(networks, ssid, bestRadio)); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     upstreamConnectError("Failed to connect", err, usingSavedCredential, passphrase),
			Timestamp: time.Now(),
		}
	}

	if s.upstreamManager != nil {
		s.upstreamManager.ClearSavedNetworkFailure(ssid, bestBSSIDForSSID(networks, ssid, bestRadio))
	}

	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("Connected to '%s'", ssid),
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleUpstreamConnectStreaming(conn net.Conn, msg CLIMessage) {
	connectArgs := msg.Args[1:]

	if len(connectArgs) < 1 {
		s.sendResponse(conn, CLIResponse{Success: false, Error: "connect requires an SSID argument", Timestamp: time.Now()})
		return
	}

	ssid := connectArgs[0]
	var passphrase string
	if len(connectArgs) > 1 {
		passphrase = connectArgs[1]
	}

	if s.upstreamManager != nil {
		writer := s.upstreamManager.BeginManualWriter()
		defer writer.End()
	}

	totalSteps := 7
	step := 0

	step++
	s.sendProgress(conn, fmt.Sprintf("[%d/%d]", step, totalSteps), "Enabling radios...")
	if err := s.connector.EnsureRadiosEnabled(); err != nil {
		s.sendResponse(conn, CLIResponse{Success: false, Error: fmt.Sprintf("Failed to enable radios: %v", err), Timestamp: time.Now()})
		return
	}

	step++
	s.sendProgress(conn, fmt.Sprintf("[%d/%d]", step, totalSteps), fmt.Sprintf("Scanning for '%s'...", ssid))
	networks, err := s.scanner.ScanAllRadios()
	if err != nil {
		s.sendResponse(conn, CLIResponse{Success: false, Error: fmt.Sprintf("Failed to scan networks: %v", err), Timestamp: time.Now()})
		return
	}

	bestRadio, err := s.scanner.FindBestRadioForSSID(ssid, networks)
	if err != nil {
		s.sendResponse(conn, CLIResponse{Success: false, Error: fmt.Sprintf("SSID '%s' not found in scan", ssid), Timestamp: time.Now()})
		return
	}

	var signalStr string
	for _, net := range networks {
		if net.SSID == ssid && net.Radio == bestRadio {
			signalStr = fmt.Sprintf(" (%d dBm on %s)", net.Signal, bestRadio)
			break
		}
	}

	encryptionStr := encryptionForSelectedUpstream(networks, ssid, bestRadio)
	uciEnc := s.scanner.DetectEncryption(encryptionStr)

	passphrase, uciEnc, usingSavedCredential, err := s.resolveUpstreamCredentials(ssid, passphrase, uciEnc)
	if err != nil {
		s.sendResponse(conn, CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()})
		return
	}

	step++
	s.sendProgress(conn, fmt.Sprintf("[%d/%d]", step, totalSteps), fmt.Sprintf("Found '%s'%s encryption=%s", ssid, signalStr, uciEnc))

	step++
	s.sendProgress(conn, fmt.Sprintf("[%d/%d]", step, totalSteps), "Setting up wwan interface...")
	if err := s.connector.EnsureWWANSetup(); err != nil {
		s.sendResponse(conn, CLIResponse{Success: false, Error: fmt.Sprintf("Failed to setup wwan: %v", err), Timestamp: time.Now()})
		return
	}

	ifaceName := "upstream_" + strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, strings.ToLower(ssid))
	if len(ifaceName) > 40 {
		ifaceName = ifaceName[:40]
	}

	step++
	s.sendProgress(conn, fmt.Sprintf("[%d/%d]", step, totalSteps), fmt.Sprintf("Creating STA %s on %s...", ifaceName, bestRadio))

	staIface, err := s.connector.FindOrCreateSTAForSSID(ssid, passphrase, uciEnc, bestRadio)
	if err != nil {
		s.sendResponse(conn, CLIResponse{Success: false, Error: upstreamConnectError("Failed to create STA interface", err, usingSavedCredential, passphrase), Timestamp: time.Now()})
		return
	}

	activeIface := ""
	activeSTA, _ := s.connector.GetActiveSTA()
	if activeSTA != nil {
		activeIface = activeSTA.Name
	}

	// #880: pause the auto-manager BEFORE the switch — see the matching
	// comment in handleUpstreamConnect. The streaming handler's DHCP wait
	// is the window the bench timeline caught the manager switching in.
	if s.upstreamManager != nil {
		s.upstreamManager.PauseConnectivityChecks(s.manualPauseDuration())
	}

	step++
	s.sendProgress(conn, fmt.Sprintf("[%d/%d]", step, totalSteps), "Switching upstream... waiting for DHCP")
	if err := s.connector.SwitchUpstream(activeIface, staIface, ssid, bestBSSIDForSSID(networks, ssid, bestRadio)); err != nil {
		s.sendResponse(conn, CLIResponse{Success: false, Error: upstreamConnectError("Failed to connect", err, usingSavedCredential, passphrase), Timestamp: time.Now()})
		return
	}

	if s.upstreamManager != nil {
		s.upstreamManager.ClearSavedNetworkFailure(ssid, bestBSSIDForSSID(networks, ssid, bestRadio))
	}

	step++
	s.sendResponse(conn, CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("Connected to '%s' via %s%s", ssid, staIface, signalStr),
		Timestamp: time.Now(),
	})
}

func (s *CLIServer) handleUpstreamList() CLIResponse {
	sections, err := s.connector.GetSTASections()
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to list upstreams: %v", err),
			Timestamp: time.Now(),
		}
	}

	var result []UpstreamSTA
	for _, section := range sections {
		status := "disabled"
		if !section.Disabled {
			status = "ACTIVE"
		}
		_, credentialErr := s.savedUpstreamPassphrase(section.SSID, sections)
		result = append(result, UpstreamSTA{
			CanReconnect: credentialErr == nil,
			SSID:         section.SSID,
			Status:       status,
			Radio:        section.Device,
			Encryption:   section.Encryption,
		})
	}

	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("%d upstream STA(s) configured", len(result)),
		Data:      result,
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleUpstreamRemove(ssid string) CLIResponse {
	if s.upstreamManager != nil {
		writer := s.upstreamManager.BeginManualWriter()
		defer writer.End()
	}

	if err := s.connector.RemoveDisabledSTA(ssid); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to remove upstream: %v", err),
			Timestamp: time.Now(),
		}
	}

	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("Removed upstream '%s'", ssid),
		Timestamp: time.Now(),
	}
}
