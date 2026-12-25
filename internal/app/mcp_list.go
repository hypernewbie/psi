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

func printMCPList(print func(string), input mcp.Input, snapshot *mcp.Snapshot) {
	rows, warnings, err := mcp.DisplayRows(input, snapshot)
	if err != nil {
		print("mcp: configuration error (" + mcp.ErrorClass(err) + ")")
		return
	}
	if len(rows) != 0 {
		print("mcp:")
	} else if len(warnings) == 0 && snapshot.ReloadError == "" {
		print("mcp: no servers configured")
	}
	for _, row := range rows {
		state := row.State
		if state == mcp.StateUntrusted {
			state += " (not checked)"
		} else if row.ErrorClass != "" {
			state += " (" + row.ErrorClass + ")"
		}
		line := fmt.Sprintf("  %-8s %-20s %-6s ", row.Source, row.Name, row.Transport)
		if snapshot.ConfigLoaded && row.State != mcp.StateUntrusted {
			line += fmt.Sprintf("%-21s %d discovered, %d exposed", state, row.Discovered, row.Exposed)
		} else {
			line += state
		}
		if row.Auth != "" {
			line += " [auth: " + row.Auth + "]"
		}
		if row.RefreshWarning != "" {
			line += " [refresh: " + row.RefreshWarning + "]"
		}
		if row.NotificationsUnavailable {
			line += " [notifications unavailable]"
		}
		print(line)
		if row.State == "disabled" {
			print("    reason: " + mcpServerReason(row))
		}
	}
	for _, warning := range warnings {
		print("mcp: " + warning)
	}
	if snapshot.ReloadError != "" {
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
	input := newMCPInput(cwd, agentDir, trust, settings.Settings.MCPAllowProjectCommands)
	if ctx.Err() != nil {
		return interrupted()
	}
	print("mcp: checking server health...")
	if writeErr != nil {
		return writeErr
	}
	disabled, err := newMCPDisabledStore(agentDir).list(cwd)
	if err != nil {
		print("mcp: " + mcpPreferenceReadWarning)
		if writeErr != nil {
			return writeErr
		}
	}
	manager := mcp.NewManager(mcp.Options{
		Input: input, Version: version, SetupBudget: mcpCheckSetupBudget, ProjectDisabled: disabled,
	})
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
	printMCPList(print, input, snapshot)
	return writeErr
}
