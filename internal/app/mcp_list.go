package app

import (
	"context"
	"fmt"
	"io"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/terminal"
)

// mcpCheckSetupBudget bounds one server's initial setup during
// `psi mcp list`. A server with a shorter configured timeout keeps that
// shorter bound. The check answers whether a server works with the same
// policy the interactive app uses, without letting one slow server hold the
// command indefinitely.
const mcpCheckSetupBudget = 30 * time.Second

// Configured-only states shown before a live check or before the manager's
// first configuration read publishes.
const (
	mcpRowConfigured = "configured"
	mcpRowUntrusted  = "untrusted"
)

// mcpListRow is one server row shared by `psi mcp list` and /mcp.
type mcpListRow struct {
	Name        string
	Scope       string
	Transport   string
	State       string
	ErrorClass  string
	Discovered  int
	Exposed     int
	CountsKnown bool
	// Untrusted marks a project entry shown for information only. psi did
	// not load it for execution, interpolate it, or start it.
	Untrusted                bool
	RefreshWarning           string
	NotificationsUnavailable bool
}

// mcpRowsFromSnapshot converts the manager's live view. Snapshot statuses
// never include scope-dependent commands, arguments, URLs, headers, or
// environment values.
func mcpRowsFromSnapshot(snapshot *mcp.Snapshot) []mcpListRow {
	if snapshot == nil {
		return nil
	}
	rows := make([]mcpListRow, 0, len(snapshot.Servers))
	for _, server := range snapshot.Servers {
		rows = append(rows, mcpListRow{
			Name:                     server.Name,
			Scope:                    server.Source,
			Transport:                server.Transport,
			State:                    server.State,
			ErrorClass:               server.ErrorClass,
			Discovered:               server.Discovered,
			Exposed:                  server.Exposed,
			CountsKnown:              true,
			RefreshWarning:           server.RefreshWarning,
			NotificationsUnavailable: server.NotificationsUnavailable,
		})
	}
	return rows
}

// mcpRowsFromConfig lists saved entries without connecting. The scope comes
// from the entry's effective connection source. An untrusted project entry is
// marked and never resolved or started.
func mcpRowsFromConfig(servers []mcp.Server, untrusted bool) []mcpListRow {
	rows := make([]mcpListRow, 0, len(servers))
	for _, server := range servers {
		state := mcpRowConfigured
		switch {
		case untrusted:
			state = mcpRowUntrusted
		case !server.Enabled:
			state = "disabled"
		}
		rows = append(rows, mcpListRow{
			Name:      server.Name,
			Scope:     server.Source,
			Transport: string(server.Transport),
			State:     state,
			Untrusted: untrusted,
		})
	}
	return rows
}

func summarizeMCPConfigWarnings(warnings []string) []string {
	if len(warnings) == 0 {
		return nil
	}
	return []string{"configuration contains invalid entries"}
}

func appendMCPWarnings(current, additional []string) []string {
	seen := make(map[string]struct{}, len(current))
	for _, warning := range current {
		seen[warning] = struct{}{}
	}
	for _, warning := range additional {
		if _, exists := seen[warning]; exists {
			continue
		}
		current = append(current, warning)
		seen[warning] = struct{}{}
	}
	return current
}

func printMCPRows(print func(string), rows []mcpListRow) {
	for _, row := range rows {
		state := row.State
		if row.Untrusted {
			state += " (not checked)"
		} else if row.ErrorClass != "" {
			state += " (" + row.ErrorClass + ")"
		}
		line := fmt.Sprintf("  %-8s %-20s %-6s %-22s", row.Scope, row.Name, row.Transport, state)
		if !row.Untrusted {
			if row.CountsKnown {
				line += fmt.Sprintf("%d discovered, %d exposed", row.Discovered, row.Exposed)
			}
			if row.RefreshWarning != "" {
				line += " [refresh: " + row.RefreshWarning + "]"
			}
			if row.NotificationsUnavailable {
				line += " [notifications unavailable]"
			}
		}
		print(line)
	}
}

// readMCPConfigRows lists the effective configuration without connecting. An
// untrusted project definition is appended for display by scope, name, and
// transport only. No value is interpolated and no server process starts.
func readMCPConfigRows(input mcp.Input) ([]mcpListRow, []string, error) {
	if !input.ProjectTrusted {
		userConfig, projectServers, warnings, err := mcp.LoadProjectConfigForDisplay(input.UserPath, input.Cwd)
		if err != nil {
			return nil, nil, err
		}
		rows := mcpRowsFromConfig(userConfig.Servers, false)
		for _, server := range projectServers {
			rows = append(rows, mcpRowsFromConfig([]mcp.Server{server}, true)...)
		}
		return rows, warnings, nil
	}
	loaded, err := mcp.LoadConfig(input.UserPath, input.ProjectPath, true)
	if err != nil {
		return nil, nil, err
	}
	return mcpRowsFromConfig(loaded.Servers, false), summarizeMCPConfigWarnings(loaded.Warnings), nil
}

// readMCPProjectRows reads an untrusted project's own definitions for display
// only. It merges against the user file so a partial project override is not
// reported as a broken entry, but it lists only entries whose effective
// connection came from the project. The manager never loads these entries for
// execution, but a listing must still show what is installed there, as Claude
// Code does with its pending-approval state.
func readMCPProjectRows(userPath, projectRoot string) ([]mcpListRow, []string) {
	if projectRoot == "" {
		return nil, nil
	}
	_, projectServers, warnings, err := mcp.LoadProjectConfigForDisplay(userPath, projectRoot)
	if err != nil {
		return nil, []string{"project configuration warning (" + mcp.ErrorClass(err) + ")"}
	}
	rows := make([]mcpListRow, 0, len(projectServers))
	for _, server := range projectServers {
		rows = append(rows, mcpRowsFromConfig([]mcp.Server{server}, true)...)
	}
	return rows, warnings
}

// runMCPListCLI checks every saved server and prints the result. Configuration
// values are resolved with the same trust and command-interpolation policy as
// the interactive app. A failed server does not fail the command; a
// configuration read error does.
func runMCPListCLI(cwd, agentDir, version string, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), cliSignals()...)
	defer stop()
	return runMCPListCLIContext(ctx, cwd, agentDir, version, out)
}

// runMCPListCLIContext runs one listing with its caller-owned cancellation
// context. Production installs signal handling in runMCPListCLI; tests can
// cancel this boundary without sending a signal to the test process.
func runMCPListCLIContext(ctx context.Context, cwd, agentDir, version string, out io.Writer) error {
	print := func(s string) { fmt.Fprintln(out, terminal.Sanitize(s)) }
	settings, err := config.LoadSettings(filepath.Join(agentDir, "settings.json"), "", false)
	if err != nil {
		return err
	}
	trust, err := resolveProjectTrust(Options{}, cwd, agentDir, settings.Settings.DefaultProjectTrust, nil, nil)
	if err != nil {
		return err
	}
	input := mcp.Input{
		UserPath:             filepath.Join(agentDir, "mcp.json"),
		ProjectPath:          filepath.Join(cwd, ".pi", "mcp.json"),
		ProjectTrusted:       trust == projectTrusted,
		AllowProjectCommands: settings.Settings.MCPAllowProjectCommands,
		Cwd:                  cwd,
	}
	print("mcp: checking server health...")
	manager := mcp.NewManager(mcp.Options{Input: input, Version: version, SetupBudget: mcpCheckSetupBudget})
	manager.Start()
	snapshot, settled := manager.WaitSettled(ctx)
	manager.Stop()
	manager.Wait()

	if snapshot != nil && snapshot.ReloadError != "" {
		return fmt.Errorf("mcp: configuration error (%s)", snapshot.ReloadError)
	}
	if !settled {
		print("mcp: health check incomplete")
		return fmt.Errorf("mcp: check interrupted before every server settled")
	}
	rows := mcpRowsFromSnapshot(snapshot)
	var warnings []string
	if snapshot != nil {
		warnings = append(warnings, summarizeMCPConfigWarnings(snapshot.Warnings)...)
	}
	if !input.ProjectTrusted {
		projectRows, projectWarnings := readMCPProjectRows(input.UserPath, input.Cwd)
		rows = append(rows, projectRows...)
		warnings = appendMCPWarnings(warnings, projectWarnings)
	}
	if len(rows) == 0 {
		print("mcp: no servers configured")
	} else {
		print("mcp:")
		printMCPRows(print, rows)
	}
	for _, warning := range warnings {
		print("mcp: " + warning)
	}
	return nil
}
