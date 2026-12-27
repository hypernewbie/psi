package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/hypernewbie/psi/internal/i18n"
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

func mcpConfigDisabledReason(language string, status mcp.ServerStatus) string {
	return mcpText(language, "status.config-disabled", mcpScopeName(status.EnabledSource))
}

func mcpFailureReason(language, class string) string {
	if class == "session-lost" {
		class = "connection"
	}
	key := i18n.Key("failure." + class)
	if _, ok := mcpCatalog[key]; !ok {
		key = "failure.other"
	}
	return mcpText(language, key)
}

// mcpServerReason returns the short explanation shown beside an inactive row.
func mcpServerReason(language string, status mcp.ServerStatus) string {
	if !status.ConfigEnabled {
		return mcpConfigDisabledReason(language, status)
	}
	if status.ProjectDisabled {
		return mcpText(language, "status.project-disabled")
	}
	switch status.State {
	case "connecting", "reconnecting":
		return mcpText(language, "status.connecting")
	case "disabled":
		return mcpText(language, "status.disabled")
	case "failed":
		return mcpFailureReason(language, status.ErrorClass)
	}
	if status.ErrorClass == "tool-name-collision" {
		return mcpFailureReason(language, status.ErrorClass)
	}
	if status.State == "ready" {
		if status.Discovered == 0 {
			return mcpText(language, "status.no-tools")
		}
		if status.Exposed == 0 && status.Deferred+status.Hidden > 0 {
			return mcpText(language, "status.all-withheld")
		}
	}
	return ""
}

func mcpServerRowLabel(language string, status mcp.ServerStatus) string {
	label := status.Name + " · " + status.State
	if reason := mcpServerReason(language, status); reason != "" {
		label += " · " + reason
	}
	return terminal.SanitizeStatusRow(label)
}

func mcpServerRowDescription(language string, status mcp.ServerStatus) string {
	return terminal.SanitizeStatusRow(mcpText(language, "status.row-counts", mcpScopeName(status.Source), status.Exposed, status.Discovered))
}

func mcpServerDetailLines(language string, detail mcp.ServerDetail) []string {
	status := detail.Status
	lines := make([]string, 0, 10)
	if reason := mcpServerReason(language, status); reason != "" {
		lines = append(lines, terminal.SanitizeStatusRow(reason))
	}
	lines = append(lines, mcpText(language, "status.definition", mcpScopeName(status.Source)))
	enabled := mcpText(language, "status.no")
	if status.ConfigEnabled {
		enabled = mcpText(language, "status.yes")
	}
	lines = append(lines, mcpText(language, "status.enabled-in", enabled, mcpScopeName(status.EnabledSource)))
	preference := mcpText(language, "status.enabled")
	if status.ProjectDisabled {
		preference = mcpText(language, "status.disabled")
	}
	lines = append(lines, mcpText(language, "status.preference", preference))
	lines = append(lines, mcpText(language, "status.tools", status.Discovered, status.Exposed, status.Deferred, status.Hidden))
	lines = append(lines, terminal.SanitizeStatusRow(mcpText(language, "status.state", status.State)))
	if status.Auth != "" {
		lines = append(lines, mcpText(language, "status.auth", status.Auth))
	}
	if status.ErrorDetail != "" {
		lines = append(lines, terminal.SanitizeStatusRow(mcpText(language, "status.detail", status.ErrorDetail)))
	}
	if status.RefreshWarning != "" {
		lines = append(lines, terminal.SanitizeStatusRow(mcpText(language, "status.refresh-failed", status.RefreshWarning)))
	}
	if status.NotificationsUnavailable {
		lines = append(lines, mcpText(language, "status.listener-unavailable"))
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
		notes = append(notes, r.mcpUI("status.preference-read"))
	}
	if r != nil && !r.projectTrust.allowsMCP() && projectPresent {
		if r.projectTrust == projectPromptSkipped {
			notes = append(notes, r.mcpUI("status.project-skipped"))
		} else {
			notes = append(notes, r.mcpUI("status.project-untrusted"))
		}
	}
	if snapshot != nil {
		notes = append(notes, snapshot.Warnings...)
		if snapshot.ReloadError != "" {
			line := r.mcpUI("status.reload-error", snapshot.ReloadError)
			if snapshot.ReloadDetail != "" {
				line += ": " + snapshot.ReloadDetail
			}
			notes = append(notes, line)
		}
	}
	if snapshot != nil && len(snapshot.Tools) > 0 {
		notes = append(notes, r.mcpUI("status.next-request"))
	}
	notes = append(notes, r.mcpUI("status.add-hint"))
	notes = append(notes, r.mcpUI("status.reload-hint"))
	return notes
}

func (r *runtime) printMCPGlobalNotes(print func(string), notes []string) {
	for _, note := range notes {
		print(r.mcpUI("status.prefix", terminal.SanitizeStatusRow(note)))
	}
}

// printMCPStatus prints the text status used by /mcp status, /mcp, and
// non-interactive fallbacks.
func (r *runtime) printMCPStatus(out io.Writer) {
	print := func(s string) { fmt.Fprintln(out, terminal.Sanitize(s)) }
	if r.options.NoMCP {
		print(r.mcpUI("panel.disabled"))
		return
	}
	projectPresent := r.mcpProjectConfigPresent()
	manager := r.mcpManager()
	if manager == nil {
		print(r.mcpUI("status.not-started"))
		r.printMCPGlobalNotes(print, r.mcpGlobalNotes(nil, projectPresent))
		return
	}
	snapshot := manager.Snapshot()
	if snapshot == nil || len(snapshot.Servers) == 0 {
		switch {
		case snapshot == nil || !snapshot.ConfigLoaded:
			print(r.mcpUI("status.loading"))
		case snapshot.ReloadError == "":
			print(r.mcpUI("list.empty"))
		}
		r.printMCPGlobalNotes(print, r.mcpGlobalNotes(snapshot, projectPresent))
		return
	}
	print("mcp:")
	for _, server := range snapshot.Servers {
		line := fmt.Sprintf("  %-8s %-20s %-6s %-12s %s", mcpScopeName(server.Source), server.Name, server.Transport, server.State, r.mcpUI("status.counts", server.Discovered, server.Exposed))
		if server.ErrorClass != "" {
			line += " (" + server.ErrorClass + ")"
		}
		if server.Auth != "" {
			line += r.mcpUI("list.auth", server.Auth)
		}
		if server.RefreshWarning != "" {
			line += r.mcpUI("list.refresh", server.RefreshWarning)
		}
		if server.NotificationsUnavailable {
			line += r.mcpUI("list.no-notifications")
		}
		print(line)
		if reason := mcpServerReason(r.mcpLanguage(), server); reason != "" {
			print(r.mcpUI("list.reason", terminal.SanitizeStatusRow(reason)))
		}
		if server.ErrorDetail != "" {
			print("    " + r.mcpUI("status.detail", terminal.SanitizeStatusRow(server.ErrorDetail)))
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
		return r.mcpUI("panel.edit-pending")
	}
	manager := r.mcpManager()
	if manager == nil || r.store == nil {
		return r.mcpUI("status.not-started")
	}
	if manager.Retry(name, r.mcpInput()) {
		return r.mcpUI("status.retry-scheduled")
	}
	status, ok := mcpFindStatus(manager.Snapshot(), name)
	if !ok {
		return r.mcpUI("status.unknown-server")
	}
	if !status.ConfigEnabled {
		return mcpConfigDisabledReason(r.mcpLanguage(), status)
	}
	if status.ProjectDisabled {
		return r.mcpUI("status.project-disabled")
	}
	return r.mcpUI("status.not-retryable")
}

func (r *runtime) reconnectMCPAll() string {
	if r == nil || r.mcpEditPending {
		return r.mcpUI("panel.edit-pending")
	}
	manager := r.mcpManager()
	if manager == nil || r.store == nil {
		return r.mcpUI("status.not-started")
	}
	manager.Reload(r.mcpInput())
	return r.mcpUI("status.reload-scheduled")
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
		return r.mcpUI("panel.edit-pending")
	}
	manager := r.mcpManager()
	if manager == nil || r.store == nil {
		return r.mcpUI("status.not-started")
	}
	if r.agentDir == "" {
		return r.mcpUI("status.preference-write")
	}
	snapshot := manager.Snapshot()
	status, ok := mcpFindStatus(snapshot, name)
	if !ok {
		return r.mcpUI("status.unknown-server")
	}
	if !status.ConfigEnabled {
		return mcpConfigDisabledReason(r.mcpLanguage(), status)
	}
	cwd := r.store.Cwd()
	sessionID := r.store.Header().ID
	store := newMCPDisabledStore(r.agentDir)
	if err := store.set(cwd, name, disabled); err != nil {
		return r.mcpUI("status.preference-write")
	}
	if r.mcpManager() != manager || r.store == nil || r.store.Cwd() != cwd || r.store.Header().ID != sessionID {
		return r.mcpUI("status.preference-not-applied")
	}
	if !manager.SetProjectDisabled(name, disabled) {
		return r.mcpUI("status.preference-not-applied")
	}
	if disabled {
		return r.mcpUI("status.project-disabled")
	}
	return r.mcpUI("status.project-enabled")
}
