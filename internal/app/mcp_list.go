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

// Limit each CLI setup after admission, not the entire listing. A server's
// shorter configured timeout still applies.
const mcpCheckSetupBudget = 30 * time.Second

// Before the first publication the editor can show saved definitions, but
// cannot claim that their servers are reachable or that tool counts are known.
func readMCPConfigRows(input mcp.Input) ([]mcp.ServerStatus, []string, error) {
	loaded, err := mcp.LoadConfig(input.UserPath, input.ProjectPath, input.ProjectTrusted)
	if err != nil {
		return nil, nil, err
	}
	var rows []mcp.ServerStatus
	for _, server := range loaded.Servers {
		state := "configured"
		if !server.Enabled {
			state = "disabled"
		}
		rows = append(rows, mcp.ServerStatus{
			Name: server.Name, Source: server.Source, Transport: string(server.Transport), State: state,
		})
	}
	rows, warnings := mcpDisplayRows(input, rows, len(loaded.Warnings) > 0)
	return rows, warnings, nil
}

// Never re-read the user file to interpret a live snapshot. The only extra
// read is for project definitions that were excluded from execution.
func mcpDisplayRows(input mcp.Input, rows []mcp.ServerStatus, hasWarnings bool) ([]mcp.ServerStatus, []string) {
	var warnings []string
	if !input.ProjectTrusted {
		project, invalid, err := mcp.UntrustedProjectStatus(input.Cwd)
		if err != nil {
			warnings = append(warnings, "project configuration warning ("+mcp.ErrorClass(err)+")")
		} else if len(project) > 0 {
			// The live slice belongs to an immutable snapshot.
			rows = append(rows[:len(rows):len(rows)], project...)
		}
		hasWarnings = hasWarnings || invalid
	}
	// Parser warnings can quote arbitrary input, including header names.
	if hasWarnings {
		warnings = append(warnings, "configuration contains invalid entries")
	}
	return rows, warnings
}

func printMCPStatus(print func(string), input mcp.Input, snapshot *mcp.Snapshot) {
	live := snapshot != nil && snapshot.ConfigLoaded
	var rows []mcp.ServerStatus
	var warnings []string
	if live {
		rows, warnings = mcpDisplayRows(input, snapshot.Servers, len(snapshot.Warnings) > 0)
	} else {
		var err error
		rows, warnings, err = readMCPConfigRows(input)
		if err != nil {
			print("mcp: configuration error (" + mcp.ErrorClass(err) + ")")
			return
		}
	}
	if len(rows) != 0 {
		print("mcp:")
	} else if len(warnings) == 0 && (!live || snapshot.ReloadError == "") {
		print("mcp: no servers configured")
	}
	for _, row := range rows {
		state := row.State
		if state == "untrusted" {
			state += " (not checked)"
		} else if row.ErrorClass != "" {
			state += " (" + row.ErrorClass + ")"
		}
		line := fmt.Sprintf("  %-8s %-20s %-6s ", row.Source, row.Name, row.Transport)
		if live && row.State != "untrusted" {
			line += fmt.Sprintf("%-21s %d discovered, %d exposed", state, row.Discovered, row.Exposed)
		} else {
			line += state
		}
		if row.RefreshWarning != "" {
			line += " [refresh: " + row.RefreshWarning + "]"
		}
		if row.NotificationsUnavailable {
			line += " [notifications unavailable]"
		}
		print(line)
	}
	for _, warning := range warnings {
		print("mcp: " + warning)
	}
	if live && snapshot.ReloadError != "" {
		print("mcp: reload error (" + snapshot.ReloadError + ")")
	}
}

func runMCPListCLI(cwd, agentDir, version string, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), cliSignals()...)
	defer stop()
	return runMCPListCLIContext(ctx, cwd, agentDir, version, out)
}

func runMCPListCLIContext(ctx context.Context, cwd, agentDir, version string, out io.Writer) error {
	var writeErr error
	print := func(s string) {
		if writeErr == nil {
			_, writeErr = fmt.Fprintln(out, terminal.Sanitize(s))
		}
	}
	interrupted := func() error {
		print("mcp: health check incomplete")
		return fmt.Errorf("mcp: check interrupted")
	}
	settings, err := config.LoadSettings(filepath.Join(agentDir, "settings.json"), "", false)
	if err != nil {
		return fmt.Errorf("mcp: cannot load user settings")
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
	if ctx.Err() != nil {
		return interrupted()
	}
	print("mcp: checking server health...")
	if writeErr != nil {
		return writeErr
	}
	manager := mcp.NewManager(mcp.Options{Input: input, Version: version, SetupBudget: mcpCheckSetupBudget})
	manager.Start()
	snapshot, settled := manager.WaitSettled(ctx)
	manager.Stop()
	manager.Wait()
	if !settled || ctx.Err() != nil {
		return interrupted()
	}
	if snapshot.ReloadError != "" {
		return fmt.Errorf("mcp: configuration error (%s)", snapshot.ReloadError)
	}
	printMCPStatus(print, input, snapshot)
	return writeErr
}
