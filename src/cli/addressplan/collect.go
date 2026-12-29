package addressplan

import (
	"os/exec"
	"strings"
)

// commandRunner is replaceable in tests; production always shells out to
// uci/ip with a short bounded argument list.
var commandRunner = func(name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// Collect reads the live router configuration/runtime and builds the address
// plan. Missing commands (for example on a development host) yield empty
// inputs and a clear plan rather than an error.
func Collect() Plan {
	raw := RawData{
		UCINetwork:  commandRunner("uci", "-q", "show", "network"),
		UCIDHCP:     commandRunner("uci", "-q", "show", "dhcp"),
		UCITollgate: commandRunner("uci", "-q", "show", "tollgate"),
		IPAddr:      commandRunner("ip", "-4", "-o", "addr", "show"),
		IPRoute:     commandRunner("ip", "route", "show", "default"),
		IP6Addr:     commandRunner("ip", "-6", "-o", "addr", "show"),
		IP6Route:    commandRunner("ip", "-6", "route", "show", "default"),
	}
	return Build(raw)
}

// ParseReservedList splits a whitespace/comma-separated reservation option.
func ParseReservedList(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ',' || r == ';'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
