package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/tools"
)

// mcpAccount owns completion accounting across session replacements. It is a
// pointer field on runtime, so shallow candidate copies share the same
// account without copying a mutex.
type mcpAccount struct {
	mu      sync.Mutex
	current *mcp.Manager
	stopped bool
	wg      sync.WaitGroup
}

// replace stops the old manager and starts a fresh one without waiting for
// old cleanup. It returns immediately.
func (a *mcpAccount) replace(next *mcp.Manager) {
	a.mu.Lock()
	old := a.current
	if a.stopped {
		a.current = nil
		a.mu.Unlock()
		if next != nil {
			next.Stop()
		}
		return
	}
	a.current = next
	if next != nil {
		a.wg.Add(1)
	}
	a.mu.Unlock()
	if old != nil {
		old.Stop()
	}
	if next != nil {
		next.Start()
		go func() {
			next.Wait()
			a.wg.Done()
		}()
	}
}

// stop unpublishes the current manager immediately.
func (a *mcpAccount) stop() {
	a.mu.Lock()
	manager := a.current
	a.current = nil
	a.stopped = true
	a.mu.Unlock()
	if manager != nil {
		manager.Stop()
	}
}

func (a *mcpAccount) manager() *mcp.Manager {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current
}

func (r *runtime) mcpManager() *mcp.Manager {
	if r == nil || r.mcpAccount == nil {
		return nil
	}
	return r.mcpAccount.manager()
}

// mcpInput captures immutable policy for one manager generation.
func (r *runtime) mcpInput() mcp.Input {
	input := newMCPInput(r.store.Cwd(), r.agentDir, r.projectTrust, r.settings)
	input.ReadAvailable = slices.Contains(r.settings.DefaultTools, tools.Read)
	return input
}

func newMCPInput(cwd, agentDir string, trust projectTrustDecision, settings config.Settings) mcp.Input {
	input := newUserMCPInput(cwd, agentDir, settings)
	input.ProjectPath = filepath.Join(cwd, ".pi", "mcp.json")
	input.ProjectTrusted = trust.allowsMCP()
	input.AllowProjectCommands = settings.MCPAllowProjectCommands
	return input
}

func newUserMCPInput(cwd, agentDir string, settings config.Settings) mcp.Input {
	return mcp.Input{
		UserPath:      filepath.Join(agentDir, "mcp.json"),
		AuthPath:      filepath.Join(agentDir, "mcp-auth.json"),
		Cwd:           cwd,
		OAuthTimeouts: settings.MCPOAuthTimeouts.WithDefaults(),
	}
}

// Skipping the prompt for a folder without protected resources is not
// consent to activate a project MCP file added later.
func (d projectTrustDecision) allowsMCP() bool { return d == projectTrusted }

// mcpPreferenceReadWarning is fixed so file contents and paths never reach
// diagnostics.
const mcpPreferenceReadWarning = "saved project disables were not applied: cannot read MCP disable preferences"

// newMCPManager creates a manager with this exact project's saved disables.
// A bad read keeps the server definitions running without preferences and
// retains a fixed warning until a later manager creation succeeds.
func (r *runtime) newMCPManager() *mcp.Manager {
	options := mcp.Options{Input: r.mcpInput(), Version: r.version}
	store := newMCPDisabledStore(r.agentDir)
	disabled, err := store.list(r.store.Cwd())
	if err != nil {
		r.mcpPreferenceWarning = mcpPreferenceReadWarning
	} else {
		r.mcpPreferenceWarning = ""
		options.ProjectDisabled = disabled
	}
	return mcp.NewManager(options)
}

// startMCP begins background loading only after the session and trust policy
// are resolved.
func (r *runtime) startMCP() {
	r.mcpEnabled = true
	if r.options.NoMCP {
		return
	}
	if r.mcpAccount == nil {
		r.mcpAccount = &mcpAccount{}
	}
	r.mcpAccount.replace(r.newMCPManager())
}

// restartMCP drops the old manager and starts an empty one for the committed
// session. The old manager cleans up outside the terminal loop.
func (r *runtime) restartMCP() {
	if !r.mcpEnabled || r.mcpAccount == nil {
		return
	}
	if r.options.NoMCP {
		r.mcpAccount.replace(nil)
		return
	}
	r.mcpAccount.replace(r.newMCPManager())
}

func (r *runtime) stopMCP() {
	if r.mcpAccount != nil {
		r.mcpAccount.stop()
	}
}

func (r *runtime) waitMCP(budget time.Duration) {
	if r.mcpAccount == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		r.mcpAccount.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(budget):
	}
}

// reloadMCP enqueues a fresh config read with the current immutable policy.
func (r *runtime) reloadMCP() {
	if !r.mcpEnabled || r.options.NoMCP {
		return
	}
	manager := r.mcpManager()
	if manager == nil {
		r.startMCP()
		return
	}
	manager.Reload(r.mcpInput())
}

// requestMCPSnapshot returns the current declarations. Callers must only use
// it from the agent coordinator while preparing one request.
func requestMCPSnapshot(manager *mcp.Manager) ([]mcp.Tool, []provider.ToolDef) {
	if manager == nil {
		return nil, nil
	}
	snapshot := manager.Snapshot()
	if snapshot == nil {
		return nil, nil
	}
	return snapshot.Tools, snapshot.Definitions()
}

// concurrentMCPTool captures one route for the duration of a request.
func concurrentMCPTool(manager *mcp.Manager, toolsAtRequest []mcp.Tool, name string) (agent.InternalToolHandler, bool) {
	if manager == nil {
		return nil, false
	}
	for _, tool := range toolsAtRequest {
		if tool.Name != name {
			continue
		}
		captured := tool
		return func(ctx context.Context, invocation tools.Invocation) tools.Result {
			return manager.Call(ctx, captured, invocation)
		}, true
	}
	return nil, false
}

// mcpSections appends availability guidance without mutating shared slices.
// A custom system prompt suppresses automatic guidance, so the MCP section is
// omitted there even when MCP declarations remain in the request.
func (r *runtime) mcpSections(sections []config.PromptSection, toolsAtRequest []mcp.Tool) []config.PromptSection {
	if len(toolsAtRequest) == 0 {
		return sections
	}
	automatic := false
	for _, section := range r.sections {
		if section.Name == "docs" {
			automatic = true
			break
		}
	}
	if !automatic {
		return sections
	}
	out := append([]config.PromptSection(nil), sections...)
	out = append(out, config.MCPPromptSection())
	return out
}

func (r *runtime) handleMCPCommand(arg string, out io.Writer) (bool, error) {
	if r.options.NoMCP {
		fmt.Fprintln(out, terminal.Sanitize("mcp: disabled by --no-mcp"))
		return false, nil
	}
	parts := strings.Fields(arg)
	if len(parts) > 0 {
		switch parts[0] {
		case "status":
			if len(parts) != 1 {
				fmt.Fprintln(out, mcpSlashUsage)
				return false, nil
			}
			r.printMCPStatus(out)
			return false, nil
		case "add", "remove":
			if len(parts) != 1 {
				fmt.Fprintln(out, mcpSlashUsage)
				return false, nil
			}
			quit, err := r.runMCPPanel(parts[0], out)
			if errors.Is(err, errTerminalShutdown) {
				return true, nil
			}
			return quit, err
		case "enable", "disable":
			if len(parts) != 2 {
				fmt.Fprintln(out, mcpSlashUsage)
				return false, nil
			}
			if mcpReservedTargetName(parts[1]) {
				fmt.Fprintln(out, "MCP server name is reserved for an /mcp subcommand.")
				return false, nil
			}
			notice := r.setMCPProjectDisabled(parts[1], parts[0] == "disable")
			fmt.Fprintln(out, terminal.Sanitize(notice))
			return false, nil
		case "reconnect":
			if len(parts) != 2 {
				fmt.Fprintln(out, mcpSlashUsage)
				return false, nil
			}
			if parts[1] == "all" {
				fmt.Fprintln(out, terminal.Sanitize(r.reconnectMCPAll()))
				return false, nil
			}
			if mcpReservedTargetName(parts[1]) {
				fmt.Fprintln(out, "MCP server name is reserved for an /mcp subcommand.")
				return false, nil
			}
			fmt.Fprintln(out, terminal.Sanitize(r.reconnectMCPTarget(parts[1])))
			return false, nil
		default:
			fmt.Fprintln(out, mcpSlashUsage)
			return false, nil
		}
	}
	manager := r.mcpManager()
	var snapshot *mcp.Snapshot
	if manager != nil {
		snapshot = manager.Snapshot()
	}
	consoleAvailable := r.lifecycle != nil && r.lifecycle.console != nil
	if !consoleAvailable || manager == nil || snapshot == nil || len(snapshot.Servers) == 0 {
		r.printMCPStatus(out)
		return false, nil
	}
	if r.mcpEditPending {
		fmt.Fprintln(out, mcpPendingEditNotice)
		return false, nil
	}
	if err := r.runMCPListPanel(out); err != nil {
		if errors.Is(err, errTerminalShutdown) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}
