package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func runSocketDisplay(command string, args []string) error {
	if jsonOutput {
		return sendCommandRaw(command, args, nil)
	}
	return sendCommandAndDisplay(command, args, nil)
}

var transportCmd = &cobra.Command{
	Use:   "transport [status]",
	Short: "Show transport mode, feasibility and safe fallback",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) > 1 || (len(args) == 1 && args[0] != "status") {
			return fmt.Errorf("usage: tollgate network transport status")
		}
		return runSocketDisplay("network", []string{"transport", "status"})
	},
}

var stealthCmd = &cobra.Command{
	Use:   "stealth [status|suggest [count]|apply <ssid>]",
	Short: "Suggestion-only blend-in SSID UX and explicit apply",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			args = []string{"status"}
		}
		return runSocketDisplay("network", append([]string{"stealth"}, args...))
	},
}

var publishCmd = &cobra.Command{
	Use:   "publish [status|profile|milestone|heartbeat|wifistr]",
	Short: "Opt-in rate-limited brag/wifistr publishing",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			args = []string{"status"}
		}
		return runSocketDisplay("publish", args)
	},
}

var capabilitiesCmd = &cobra.Command{
	Use:   "capabilities",
	Short: "Show the canonical admin/ContextVM capability registry",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSocketDisplay("capabilities", []string{})
	},
}

func init() {
	networkCmd.AddCommand(stealthCmd, transportCmd)
	rootCmd.AddCommand(publishCmd, capabilitiesCmd)
}
