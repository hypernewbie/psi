package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/terminal"
)

const (
	mcpSlashUsage            = "usage: /mcp [status|add|remove|enable|disable|reconnect|login|logout]"
	mcpPendingEditNotice     = "MCP management edit already in progress."
	mcpPreferenceWriteError  = "cannot save MCP project disable preference"
	mcpSavedNotAppliedNotice = "preference saved, not applied"
	mcpRetryScheduledNotice  = "reconnect scheduled; a retry can rerun this target's !command"
	mcpReloadScheduledNotice = "MCP config reload scheduled; both scopes reread, !command may rerun"
	mcpPreferenceCleanupWarn = "warning: MCP server removed; project disable preference not cleared"
	mcpRemovalTooSmallNotice = "Terminal too small to confirm MCP server removal; enlarge the terminal."
	mcpRemovalStaleNotice    = "MCP server changed; removal refused."
	mcpRemovalStartError     = "MCP removal could not start."
	// maxMCPListNotes bounds the live list context. Longer diagnostics stay in
	// the text status command.
	maxMCPListNotes = 3
)

func mcpReservedTargetName(name string) bool {
	switch name {
	case "status", "add", "remove", "enable", "disable", "reconnect":
		return true
	default:
		return false
	}
}

func mcpScopeName(scope string) string {
	switch scope {
	case "user", "project":
		return scope
	default:
		return "unknown"
	}
}

func mcpConfigDisabledReason(status mcp.ServerStatus) string {
	return "disabled in the " + mcpScopeName(status.EnabledSource) + " mcp.json"
}

func mcpFailureReason(class string) string {
	switch class {
	case "permission":
		return "blocked by policy; the project is untrusted or project commands are disabled"
	case "auth":
		return "the server rejected authentication"
	case "login-required":
		return "OAuth sign-in required; use /mcp login <name>"
	case "certificate":
		return "TLS certificate verification failed"
	case "timeout":
		return "setup timed out"
	case "cancelled":
		return "setup was cancelled; retry the connection"
	case "missing-env":
		return "a required environment variable is not set"
	case "config":
		return "the server definition is invalid"
	case "json":
		return "the MCP config is invalid"
	case "io":
		return "the MCP config could not be read"
	case "command":
		return "a !command interpolation failed"
	case "limit":
		return "a size limit was exceeded"
	case "catalog":
		return "the server returned an invalid tool catalog"
	case "schema":
		return "the server returned an invalid tool schema"
	case "listener":
		return "the server rejected the notification listener"
	case "connection", "session-lost":
		return "the connection was lost; retry or reload"
	case "rate-limit":
		return "the server rate-limited the request; retry later"
	case "server":
		return "the server reported an error"
	case "unsupported":
		return "the server selected an unsupported protocol"
	case "tool-name-collision":
		return "tool names collide with another server; colliding routes are withheld"
	default:
		return "setup failed"
	}
}

// mcpServerReason returns the short explanation shown beside an inactive row.
func mcpServerReason(status mcp.ServerStatus) string {
	if !status.ConfigEnabled {
		return mcpConfigDisabledReason(status)
	}
	if status.ProjectDisabled {
		return "disabled for this project"
	}
	switch status.State {
	case "connecting", "reconnecting":
		return "setup in progress"
	case "disabled":
		return "disabled"
	case "failed":
		return mcpFailureReason(status.ErrorClass)
	}
	if status.ErrorClass == "tool-name-collision" {
		return mcpFailureReason("tool-name-collision")
	}
	if status.State == "ready" {
		if status.Discovered == 0 {
			return "connected; the server reports no tools"
		}
		if status.Exposed == 0 && status.Deferred+status.Hidden > 0 {
			return "all tools are withheld by exposure rules"
		}
	}
	return ""
}

func mcpServerRowLabel(status mcp.ServerStatus) string {
	label := status.Name + " · " + status.State
	if reason := mcpServerReason(status); reason != "" {
		label += " · " + reason
	}
	return terminal.SanitizeStatusRow(label)
}

func mcpServerRowDescription(status mcp.ServerStatus) string {
	description := fmt.Sprintf("%s · %d exposed / %d discovered", mcpScopeName(status.Source), status.Exposed, status.Discovered)
	return terminal.SanitizeStatusRow(description)
}

func mcpServerDetailLines(detail mcp.ServerDetail) []string {
	status := detail.Status
	lines := make([]string, 0, 10)
	if reason := mcpServerReason(status); reason != "" {
		lines = append(lines, terminal.SanitizeStatusRow(reason))
	}
	lines = append(lines, terminal.SanitizeStatusRow("definition: "+mcpScopeName(status.Source)+" mcp.json"))
	enabled := "no"
	if status.ConfigEnabled {
		enabled = "yes"
	}
	lines = append(lines, terminal.SanitizeStatusRow("enabled: "+enabled+" · enabled key: "+mcpScopeName(status.EnabledSource)))
	preference := "enabled"
	if status.ProjectDisabled {
		preference = "disabled"
	}
	lines = append(lines, terminal.SanitizeStatusRow("project preference: "+preference))
	lines = append(lines, terminal.SanitizeStatusRow(fmt.Sprintf("tools: %d discovered · %d exposed · %d deferred · %d hidden",
		status.Discovered, status.Exposed, status.Deferred, status.Hidden)))
	lines = append(lines, terminal.SanitizeStatusRow("state: "+status.State))
	if status.Auth != "" {
		lines = append(lines, "auth: "+status.Auth)
	}
	if status.ErrorDetail != "" {
		lines = append(lines, terminal.SanitizeStatusRow("detail: "+status.ErrorDetail))
	}
	if status.RefreshWarning != "" {
		lines = append(lines, terminal.SanitizeStatusRow("refresh: failed ("+status.RefreshWarning+")"))
	}
	if status.NotificationsUnavailable {
		lines = append(lines, terminal.SanitizeStatusRow("notifications: listener unavailable"))
	}
	return lines
}

// mcpProjectConfigPresent checks only whether .pi/mcp.json exists. It never
// reads contents and never calls mcpInput with a missing store.
func (r *runtime) mcpProjectConfigPresent() bool {
	if r == nil || r.store == nil {
		return false
	}
	_, err := os.Stat(filepath.Join(r.store.Cwd(), ".pi", "mcp.json"))
	return err == nil
}

// mcpGlobalNotes is shared by the text status and the live list context.
func (r *runtime) mcpGlobalNotes(snapshot *mcp.Snapshot, projectPresent bool) []string {
	notes := make([]string, 0, 8)
	if r != nil && r.mcpPreferenceWarning != "" {
		notes = append(notes, r.mcpPreferenceWarning)
	}
	if r != nil && !r.projectTrust.allowsResources() && projectPresent {
		if r.projectTrust == projectPromptSkipped {
			notes = append(notes, ".pi/mcp.json is present, but this project was not approved at startup; approve the project and restart psi to load it")
		} else {
			notes = append(notes, ".pi/mcp.json is present, but project MCP servers are not trusted in this session; approve the project and restart psi to load it")
		}
	}
	if snapshot != nil {
		notes = append(notes, snapshot.Warnings...)
		if snapshot.ReloadError != "" {
			line := "reload error (" + snapshot.ReloadError + ")"
			if snapshot.ReloadDetail != "" {
				line += ": " + snapshot.ReloadDetail
			}
			notes = append(notes, line)
		}
	}
	if snapshot != nil && len(snapshot.Tools) > 0 {
		notes = append(notes, "MCP tools become available to the model on the next request")
	}
	notes = append(notes, "Use /mcp add to add a server")
	notes = append(notes, "Run /reload to apply external mcp.json edits")
	return notes
}

func (r *runtime) printMCPGlobalNotes(print func(string), notes []string) {
	for _, note := range notes {
		print("mcp: " + terminal.SanitizeStatusRow(note))
	}
}

// printMCPStatus prints the text status used by /mcp status, /mcp, and
// non-interactive fallbacks.
func (r *runtime) printMCPStatus(out io.Writer) {
	print := func(s string) { fmt.Fprintln(out, terminal.Sanitize(s)) }
	if r.options.NoMCP {
		print("mcp: disabled by --no-mcp")
		return
	}
	projectPresent := r.mcpProjectConfigPresent()
	manager := r.mcpManager()
	if manager == nil {
		print("mcp: not started")
		r.printMCPGlobalNotes(print, r.mcpGlobalNotes(nil, projectPresent))
		return
	}
	snapshot := manager.Snapshot()
	if snapshot == nil || len(snapshot.Servers) == 0 {
		switch {
		case snapshot == nil || !snapshot.ConfigLoaded:
			print("mcp: loading configuration")
		case snapshot.ReloadError == "":
			print("mcp: no servers configured")
		}
		r.printMCPGlobalNotes(print, r.mcpGlobalNotes(snapshot, projectPresent))
		return
	}
	print("mcp:")
	for _, server := range snapshot.Servers {
		line := fmt.Sprintf("  %-8s %-20s %-6s %-12s %d discovered, %d exposed", mcpScopeName(server.Source), server.Name, server.Transport, server.State, server.Discovered, server.Exposed)
		if server.ErrorClass != "" {
			line += " (" + server.ErrorClass + ")"
		}
		if server.Auth != "" {
			line += " [auth: " + server.Auth + "]"
		}
		if server.RefreshWarning != "" {
			line += " [refresh: " + server.RefreshWarning + "]"
		}
		if server.NotificationsUnavailable {
			line += " [notifications unavailable]"
		}
		print(line)
		if reason := mcpServerReason(server); reason != "" {
			print("    reason: " + terminal.SanitizeStatusRow(reason))
		}
		if server.ErrorDetail != "" {
			print("    detail: " + terminal.SanitizeStatusRow(server.ErrorDetail))
		}
	}
	r.printMCPGlobalNotes(print, r.mcpGlobalNotes(snapshot, projectPresent))
}

func mcpFindStatus(snapshot *mcp.Snapshot, name string) (mcp.ServerStatus, bool) {
	if snapshot == nil {
		return mcp.ServerStatus{}, false
	}
	for _, status := range snapshot.Servers {
		if status.Name == name {
			return status, true
		}
	}
	return mcp.ServerStatus{}, false
}

func mcpActionEligible(action string, manager *mcp.Manager, name string, status mcp.ServerStatus) bool {
	switch action {
	case "enable":
		return status.ConfigEnabled && status.ProjectDisabled
	case "disable":
		return status.ConfigEnabled && !status.ProjectDisabled
	case "retry":
		return status.ConfigEnabled && !status.ProjectDisabled && status.State == "failed"
	case "tools":
		detail, ok := manager.ServerDetail(name)
		return ok && len(detail.Tools) > 0
	case "remove":
		return mcpRemovalScopeValid(status.Source)
	default:
		return true
	}
}

func (r *runtime) reconnectMCPTarget(name string) string {
	if r == nil || r.mcpEditPending {
		return mcpPendingEditNotice
	}
	manager := r.mcpManager()
	if manager == nil || r.store == nil {
		return "mcp: not started"
	}
	if manager.Retry(name, r.mcpInput()) {
		return mcpRetryScheduledNotice
	}
	status, ok := mcpFindStatus(manager.Snapshot(), name)
	if !ok {
		return "unknown MCP server"
	}
	if !status.ConfigEnabled {
		return mcpConfigDisabledReason(status)
	}
	if status.ProjectDisabled {
		return "disabled for this project"
	}
	return "MCP server is not retryable"
}

func (r *runtime) reconnectMCPAll() string {
	if r == nil || r.mcpEditPending {
		return mcpPendingEditNotice
	}
	manager := r.mcpManager()
	if manager == nil || r.store == nil {
		return "mcp: not started"
	}
	manager.Reload(r.mcpInput())
	return mcpReloadScheduledNotice
}

// mcpPanelStatusMatches verifies that a displayed choice still names the same
// server in the same definition scope.
func mcpPanelStatusMatches(snapshot *mcp.Snapshot, chosen mcpPanelChoice) (mcp.ServerStatus, bool) {
	status, ok := mcpFindStatus(snapshot, chosen.name)
	if !ok || status.Source != chosen.status.Source {
		return mcp.ServerStatus{}, false
	}
	return status, true
}

// mcpPanelActionAllowed rechecks the displayed manager, choice scope, and
// action eligibility against a new snapshot before dispatch.
func mcpPanelActionAllowed(snapshot *mcp.Snapshot, chosen mcpPanelChoice, action string, displayedManager, manager *mcp.Manager) bool {
	if displayedManager == nil || manager != displayedManager {
		return false
	}
	status, ok := mcpPanelStatusMatches(snapshot, chosen)
	if !ok {
		return false
	}
	return mcpActionEligible(action, manager, chosen.name, status)
}

// setMCPProjectDisabled writes one preference to disk first, then applies it
// to the same manager. It returns a fixed or preference-state notice.
func (r *runtime) setMCPProjectDisabled(name string, disabled bool) string {
	if r == nil || r.mcpEditPending {
		return mcpPendingEditNotice
	}
	manager := r.mcpManager()
	if manager == nil || r.store == nil {
		return "mcp: not started"
	}
	if r.agentDir == "" {
		return mcpPreferenceWriteError
	}
	snapshot := manager.Snapshot()
	status, ok := mcpFindStatus(snapshot, name)
	if !ok {
		return "unknown MCP server"
	}
	if !status.ConfigEnabled {
		return mcpConfigDisabledReason(status)
	}
	cwd := r.store.Cwd()
	sessionID := r.store.Header().ID
	store := newMCPDisabledStore(r.agentDir)
	if err := store.set(cwd, name, disabled); err != nil {
		return mcpPreferenceWriteError
	}
	if r.mcpManager() != manager || r.store == nil || r.store.Cwd() != cwd || r.store.Header().ID != sessionID {
		return mcpSavedNotAppliedNotice
	}
	if !manager.SetProjectDisabled(name, disabled) {
		return mcpSavedNotAppliedNotice
	}
	if disabled {
		return "disabled for this project"
	}
	return "enabled for this project"
}
