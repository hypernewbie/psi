package app

import (
	"context"
	"errors"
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

func printMCPList(print func(string), input mcp.Input, snapshot *mcp.Snapshot, language string) {
	rows, warnings, err := mcp.DisplayRows(input, snapshot)
	if err != nil {
		print(mcpText(language, "list.configuration-error", mcp.ErrorClass(err)))
		return
	}
	if len(rows) != 0 {
		print("mcp:")
	} else if len(warnings) == 0 && snapshot.ReloadError == "" {
		print(mcpText(language, "list.empty"))
	}
	for _, row := range rows {
		state := row.State
		if state == mcp.StateUntrusted {
			state += mcpText(language, "list.not-checked")
		} else if row.ErrorClass != "" {
			state += " (" + row.ErrorClass + ")"
		}
		line := fmt.Sprintf("  %-8s %-20s %-6s ", row.Source, row.Name, row.Transport)
		if snapshot.ConfigLoaded && row.State != mcp.StateUntrusted {
			line += mcpText(language, "list.counts", state, row.Discovered, row.Exposed)
		} else {
			line += state
		}
		if row.Auth != "" {
			line += mcpText(language, "list.auth", row.Auth)
		}
		if row.RefreshWarning != "" {
			line += mcpText(language, "list.refresh", row.RefreshWarning)
		}
		if row.NotificationsUnavailable {
			line += mcpText(language, "list.no-notifications")
		}
		print(line)
		if row.State == "disabled" {
			print(mcpText(language, "list.reason", mcpServerReason(language, row)))
		}
	}
	for _, warning := range warnings {
		print(mcpText(language, "status.prefix", warning))
	}
	if snapshot.ReloadError != "" {
		print(mcpText(language, "list.reload-error", snapshot.ReloadError))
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
	settings, err := config.LoadSettings(filepath.Join(agentDir, "settings.json"), "", false)
	if err != nil {
		return errors.New(mcpText(config.LanguageEnglish, "list.settings-error"))
	}
	language := settings.Settings.Language
	interrupted := func() error {
		print(mcpText(language, "list.health-incomplete"))
		return errors.New(mcpText(language, "list.check-interrupted"))
	}
	trust, err := resolveProjectTrust(Options{}, cwd, agentDir, settings.Settings.DefaultProjectTrust, nil, nil)
	if err != nil {
		return err
	}
	input := newMCPInput(cwd, agentDir, trust, settings.Settings)
	if ctx.Err() != nil {
		return interrupted()
	}
	print(mcpText(language, "list.checking"))
	if writeErr != nil {
		return writeErr
	}
	disabled, err := newMCPDisabledStore(agentDir).list(cwd)
	if err != nil {
		print(mcpText(language, "status.prefix", mcpText(language, "status.preference-read")))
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
		return errors.New(mcpText(language, "list.configuration-error", snapshot.ReloadError))
	}
	printMCPList(print, input, snapshot, language)
	return writeErr
}
