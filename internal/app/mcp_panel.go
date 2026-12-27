package app

import (
	"io"
	"slices"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/terminal"
)

const mcpPanelTitle = "MCP servers"

type mcpPanelChoice struct {
	name   string
	status mcp.ServerStatus
	// action is "reload" or "back" for top-level action rows. Server rows
	// leave action empty and keep their raw name as the lookup key.
	action string
}

func (r *runtime) mcpListContext(snapshot *mcp.Snapshot, notice string, projectPresent bool) string {
	notes := r.mcpGlobalNotes(snapshot, projectPresent)
	lines := make([]string, 0, maxMCPListNotes+3)
	if notice != "" {
		for _, line := range strings.Split(notice, "\n") {
			lines = append(lines, terminal.SanitizeStatusRow(line))
		}
	}
	if len(notes) > maxMCPListNotes {
		for _, note := range notes[:maxMCPListNotes-1] {
			lines = append(lines, terminal.SanitizeStatusRow(note))
		}
		lines = append(lines, r.mcpUI("panel.more-diagnostics"))
	} else {
		for _, note := range notes {
			lines = append(lines, terminal.SanitizeStatusRow(note))
		}
	}
	return strings.Join(lines, "\n")
}

func (r *runtime) mcpListPicker(snapshot *mcp.Snapshot, selectedName, selectedAction string, fallbackIndex int, notice string, projectPresent bool) (*terminal.ChoicePicker, []mcpPanelChoice) {
	serverCount := 0
	if snapshot != nil {
		serverCount = len(snapshot.Servers)
	}
	choices := make([]mcpPanelChoice, 0, serverCount+2)
	options := make([]terminal.ChoiceOption, 0, serverCount+2)
	selected := -1
	language := r.mcpLanguage()
	if snapshot != nil {
		for _, status := range snapshot.Servers {
			choices = append(choices, mcpPanelChoice{name: status.Name, status: status})
			options = append(options, terminal.ChoiceOption{
				Label:       mcpServerRowLabel(language, status),
				Description: mcpServerRowDescription(language, status),
			})
			if selectedName != "" && status.Name == selectedName {
				selected = len(choices) - 1
			}
		}
	}
	actionLabels := []struct {
		action      string
		label       string
		description string
	}{
		{action: "reload", label: r.mcpUI("panel.reload"), description: r.mcpUI("panel.reload-detail")},
		{action: "back", label: r.mcpUI("panel.back")},
	}
	for _, action := range actionLabels {
		choices = append(choices, mcpPanelChoice{action: action.action})
		options = append(options, terminal.ChoiceOption{Label: action.label, Description: action.description})
		if selectedAction != "" && selectedAction == action.action {
			selected = len(choices) - 1
		}
	}
	if selected < 0 {
		selected = fallbackIndex
	}
	selected = min(max(selected, 0), len(choices)-1)
	picker := &terminal.ChoicePicker{
		Language: language,
		Title:    r.mcpUI("panel.title"),
		Context:  r.mcpListContext(snapshot, notice, projectPresent),
		Options:  options,
		Selected: selected,
	}
	return picker, choices
}

// mcpActionPicker returns the action picker for one server and the aligned
// action names. The applicable toggle comes first, then later actions, with
// Back always last.
func (r *runtime) mcpActionPicker(detail mcp.ServerDetail) (*terminal.ChoicePicker, []string) {
	status := detail.Status
	actions := make([]string, 0, 4)
	options := make([]terminal.ChoiceOption, 0, 4)
	if status.ConfigEnabled {
		if status.ProjectDisabled {
			actions = append(actions, "enable")
			options = append(options, terminal.ChoiceOption{Label: r.mcpUI("panel.enable")})
		} else {
			actions = append(actions, "disable")
			options = append(options, terminal.ChoiceOption{Label: r.mcpUI("panel.disable")})
		}
	}
	if detail.CanRetry {
		actions = append(actions, "retry")
		options = append(options, terminal.ChoiceOption{Label: r.mcpUI("panel.retry"), Description: r.mcpUI("panel.retry-detail")})
	}
	if len(detail.Tools) > 0 {
		actions = append(actions, "tools")
		options = append(options, terminal.ChoiceOption{Label: r.mcpUI("panel.tools")})
	}
	if mcpRemovalScopeValid(status.Source) {
		actions = append(actions, "remove")
		options = append(options, terminal.ChoiceOption{Label: r.mcpUI("panel.remove"), Description: r.mcpUI("panel.remove-source", status.Source)})
	}
	actions = append(actions, "back")
	options = append(options, terminal.ChoiceOption{Label: r.mcpUI("panel.back")})

	picker := &terminal.ChoicePicker{
		Language: r.mcpLanguage(),
		Title:    r.mcpUI("panel.server-title", terminal.SanitizeStatusRow(status.Name)),
		Context:  strings.Join(mcpServerDetailLines(r.mcpLanguage(), detail), "\n"),
		Options:  options,
		Selected: 0,
	}
	return picker, actions
}

func mcpToolDisplayName(language, raw string) string {
	if len(raw) == 0 || len(raw) > 128 {
		return mcpText(language, "panel.invalid-tool-name")
	}
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-' {
			continue
		}
		return mcpText(language, "panel.invalid-tool-name")
	}
	return terminal.SanitizeStatusRow(raw)
}

func (r *runtime) runMCPToolsPicker(name string, detail mcp.ServerDetail) error {
	options := make([]terminal.ChoiceOption, 0, len(detail.Tools)+1)
	for _, tool := range detail.Tools {
		options = append(options, terminal.ChoiceOption{
			Label:       mcpToolDisplayName(r.mcpLanguage(), tool.Name),
			Description: terminal.SanitizeStatusRow(string(tool.Exposure)),
		})
	}
	options = append(options, terminal.ChoiceOption{Label: r.mcpUI("panel.back")})
	context := r.mcpUI("panel.tools-count", len(detail.Tools))
	if detail.Remaining > 0 {
		context = r.mcpUI("panel.tools-truncated",
			len(detail.Tools), len(detail.Tools)+detail.Remaining, detail.Remaining)
	}
	picker := &terminal.ChoicePicker{
		Language: r.mcpLanguage(),
		Title:    r.mcpUI("panel.tools-title", terminal.SanitizeStatusRow(name)),
		Context:  terminal.SanitizeStatusRow(context),
		Options:  options,
		Selected: 0,
	}
	_, _, err := runChoicePickerWithViewport(r.lifecycle.console, r.lifecycle, picker, true)
	return err
}

func (r *runtime) mcpToggleNotice(name string, disabled bool) string {
	return terminal.SanitizeStatusRow(name) + ": " + r.setMCPProjectDisabled(name, disabled)
}

func (r *runtime) runMCPListPicker(console *terminal.Console, picker *terminal.ChoicePicker, refresh func() bool) (int, bool, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	return runChoicePickerLive(console, r.lifecycle, picker, true, ticker.C, refresh)
}

// runMCPListPanel owns the interactive server list until Esc or Back returns
// to the editor or a terminal shutdown error propagates to the slash-command
// boundary.
func (r *runtime) runMCPListPanel(out io.Writer) error {
	console := r.lifecycle.console
	projectPresent := r.mcpProjectConfigPresent()
	notice := ""
	selectedName := ""
	selectedAction := ""
	entered := false
listLoop:
	for {
		manager := r.mcpManager()
		if manager == nil {
			r.printMCPStatus(out)
			return nil
		}
		snapshot := manager.Snapshot()
		if snapshot == nil {
			snapshot = &mcp.Snapshot{}
		}
		picker, choices := r.mcpListPicker(snapshot, selectedName, selectedAction, 0, notice, projectPresent)
		displayed := choices
		displayedManager := manager
		refresh := func() bool {
			resultHandled := false
			if r.mcpEditResults != nil {
				select {
				case result := <-r.mcpEditResults:
					_, text := r.settleMCPEdit(result)
					notice = text
					resultHandled = true
				default:
				}
			}
			currentManager := r.mcpManager()
			if currentManager == nil {
				return false
			}
			currentSnapshot := currentManager.Snapshot()
			if currentSnapshot == nil {
				currentSnapshot = &mcp.Snapshot{}
			}
			currentName, currentAction := "", ""
			if picker.Selected >= 0 && picker.Selected < len(displayed) {
				currentName = displayed[picker.Selected].name
				currentAction = displayed[picker.Selected].action
			}
			newPicker, newChoices := r.mcpListPicker(currentSnapshot, currentName, currentAction, picker.Selected, notice, projectPresent)
			managerChanged := currentManager != displayedManager
			unchanged := !resultHandled && !managerChanged &&
				picker.Title == newPicker.Title &&
				picker.Context == newPicker.Context &&
				picker.Selected == newPicker.Selected &&
				slices.Equal(picker.Options, newPicker.Options)
			displayed = newChoices
			displayedManager = currentManager
			if unchanged {
				return false
			}
			picker.Title = newPicker.Title
			picker.Context = newPicker.Context
			picker.Options = newPicker.Options
			picker.Selected = newPicker.Selected
			return true
		}
		if !entered {
			entered = true
			if hook := r.mcpPanelEntered; hook != nil {
				r.mcpPanelEntered = nil
				hook()
			}
		}
		index, cancelled, err := r.runMCPListPicker(console, picker, refresh)
		if err != nil {
			return err
		}
		if cancelled || index < 0 || index >= len(displayed) {
			return nil
		}
		chosen := displayed[index]
		currentManager := r.mcpManager()
		if currentManager == nil {
			r.printMCPStatus(out)
			return nil
		}
		if currentManager != displayedManager {
			notice = ""
			continue listLoop
		}
		if chosen.action == "back" {
			return nil
		}
		if chosen.action == "reload" {
			selectedName, selectedAction = "", "reload"
			if r.mcpEditPending {
				notice = r.mcpUI("panel.edit-pending")
				continue listLoop
			}
			if r.store == nil {
				notice = r.mcpUI("status.not-started")
				continue listLoop
			}
			currentManager.Reload(r.mcpInput())
			projectPresent = r.mcpProjectConfigPresent()
			notice = r.mcpUI("status.reload-scheduled")
			continue listLoop
		}
		currentSnapshot := currentManager.Snapshot()
		if _, ok := mcpPanelStatusMatches(currentSnapshot, chosen); !ok {
			notice = ""
			continue listLoop
		}
		selectedName = chosen.name
		selectedAction = ""
		if r.mcpEditPending {
			notice = r.mcpUI("panel.edit-pending")
			continue listLoop
		}

	actionLoop:
		for {
			liveManager := r.mcpManager()
			if liveManager == nil {
				notice = ""
				break actionLoop
			}
			if liveManager != currentManager {
				notice = ""
				break actionLoop
			}
			liveSnapshot := liveManager.Snapshot()
			if _, ok := mcpPanelStatusMatches(liveSnapshot, chosen); !ok {
				notice = ""
				break actionLoop
			}
			if r.mcpEditPending {
				notice = r.mcpUI("panel.edit-pending")
				break actionLoop
			}
			detail, ok := currentManager.ServerDetail(chosen.name)
			if !ok {
				notice = ""
				break actionLoop
			}
			actionPicker, actions := r.mcpActionPicker(detail)
			actionIndex, actionCancelled, err := runChoicePickerWithViewport(console, r.lifecycle, actionPicker, true)
			if err != nil {
				return err
			}
			if actionCancelled || actionIndex < 0 || actionIndex >= len(actions) {
				notice = ""
				break actionLoop
			}
			action := actions[actionIndex]
			freshManager := r.mcpManager()
			if freshManager == nil {
				notice = ""
				break actionLoop
			}
			freshSnapshot := freshManager.Snapshot()
			if !mcpPanelActionAllowed(freshSnapshot, chosen, action, currentManager, freshManager) {
				notice = ""
				break actionLoop
			}
			switch action {
			case "disable":
				notice = r.mcpToggleNotice(chosen.name, true)
				break actionLoop
			case "enable":
				notice = r.mcpToggleNotice(chosen.name, false)
				break actionLoop
			case "retry":
				if r.mcpEditPending {
					notice = r.mcpUI("panel.edit-pending")
					break actionLoop
				}
				if r.store == nil {
					notice = r.mcpUI("status.not-started")
					break actionLoop
				}
				if !freshManager.RetryFailed(chosen.name, detail.Epoch, r.mcpInput()) {
					notice = ""
					break actionLoop
				}
				notice = terminal.SanitizeStatusRow(chosen.name) + ": " + r.mcpUI("status.retry-scheduled")
				break actionLoop
			case "tools":
				detail, ok := freshManager.ServerDetail(chosen.name)
				if !ok || len(detail.Tools) == 0 {
					notice = ""
					break actionLoop
				}
				if err := r.runMCPToolsPicker(chosen.name, detail); err != nil {
					return err
				}
				currentManager = freshManager
				continue actionLoop
			case "remove":
				freshStatus, ok := mcpPanelStatusMatches(freshSnapshot, chosen)
				if !ok || !mcpRemovalScopeValid(freshStatus.Source) {
					notice = r.mcpUI("panel.remove-stale")
					break actionLoop
				}
				confirmed, confirmNotice, err := r.confirmMCPRemoval(freshStatus.Source, chosen.name)
				if err != nil {
					return err
				}
				if confirmNotice != "" {
					notice = confirmNotice
					break actionLoop
				}
				if !confirmed {
					notice = ""
					break actionLoop
				}
				if r.mcpEditPending {
					notice = r.mcpUI("panel.edit-pending")
					break actionLoop
				}
				latestManager := r.mcpManager()
				if latestManager == nil || latestManager != freshManager || r.store == nil {
					notice = r.mcpUI("panel.remove-stale")
					break actionLoop
				}
				latestSnapshot := latestManager.Snapshot()
				latestStatus, ok := mcpPanelStatusMatches(latestSnapshot, chosen)
				if !ok || latestStatus.Source != freshStatus.Source || !mcpRemovalScopeValid(latestStatus.Source) {
					notice = r.mcpUI("panel.remove-stale")
					break actionLoop
				}
				if err := r.startMCPManagementEdit(latestStatus.Source, chosen.name, mcp.Server{}, true); err != nil {
					notice = r.mcpUI("panel.remove-failed")
					break actionLoop
				}
				notice = ""
				break actionLoop
			default:
				notice = ""
				break actionLoop
			}
		}
	}
}
