package app

import (
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/mcp"
)

func TestMCPPanelSelection(t *testing.T) {
	r := &runtime{}
	makeStatus := func(name, source string) mcp.ServerStatus {
		return mcp.ServerStatus{
			Name: name, Transport: "http", State: "ready", Source: source,
			ConfigEnabled: true, Discovered: 1, Exposed: 1,
		}
	}
	v1 := &mcp.Snapshot{Revision: 7, Servers: []mcp.ServerStatus{
		makeStatus("alpha", "user"),
		makeStatus("beta", "user"),
		makeStatus("Back", "user"),
	}}
	picker, choices := r.mcpListPicker(v1, "", "", 0, "", false)
	if picker.Selected != 0 || choices[0].name != "alpha" {
		t.Fatalf("initial selection = %d/%q", picker.Selected, choices[picker.Selected].name)
	}
	if len(choices) != 5 || choices[2].name != "Back" || choices[2].action != "" {
		t.Fatalf("Back server and actions missing from choices: %+v", choices)
	}
	if choices[3].action != "reload" || choices[4].action != "back" {
		t.Fatalf("top-level actions = %+v, want reload/back not sentinel server names", choices[3:])
	}
	picker.Move(1)
	selectedName := choices[picker.Selected].name
	if selectedName != "beta" {
		t.Fatalf("selected name = %q, want beta", selectedName)
	}

	// Same Revision, reordered rows: selection follows the raw name.
	v2 := &mcp.Snapshot{Revision: 7, Servers: []mcp.ServerStatus{
		makeStatus("Back", "user"),
		makeStatus("alpha", "user"),
		makeStatus("beta", "user"),
	}}
	reordered, reorderedChoices := r.mcpListPicker(v2, selectedName, "", picker.Selected, "", false)
	if reordered.Selected != 2 || reorderedChoices[reordered.Selected].name != "beta" {
		t.Fatalf("reordered selection = %d/%q, want index 2 beta", reordered.Selected, reorderedChoices[reordered.Selected].name)
	}

	// Removing the selected row clamps the fallback index.
	v3 := &mcp.Snapshot{Revision: 7, Servers: []mcp.ServerStatus{
		makeStatus("Back", "user"),
		makeStatus("alpha", "user"),
	}}
	clamped, clampedChoices := r.mcpListPicker(v3, "beta", "", reordered.Selected, "", false)
	if clamped.Selected != 2 || clampedChoices[clamped.Selected].action != "reload" {
		t.Fatalf("clamped selection = %d/%+v, want clamped action row reload", clamped.Selected, clampedChoices[clamped.Selected])
	}

	backDetail := mcp.ServerDetail{
		Status: makeStatus("Back", "user"),
		Tools:  []mcp.ToolSummary{{Name: "echo", Exposure: mcp.ExposureDirect}},
	}
	actionPicker, actions := r.mcpActionPicker(backDetail)
	if len(actions) != 4 || actions[0] != "disable" || actions[1] != "tools" || actions[2] != "remove" || actions[3] != "back" {
		t.Fatalf("Back server actions = %v, want disable/tools/remove/back", actions)
	}
	if !strings.Contains(actionPicker.Title, "Back") {
		t.Fatalf("Back server action title = %q", actionPicker.Title)
	}
	if mcpReservedTargetName("Back") {
		t.Fatal("panel-only Back display was treated as a reserved named target")
	}

	chosen := choices[1] // beta, source user
	manager := mcp.NewManager(mcp.Options{})
	t.Cleanup(manager.Stop)
	replacement := mcp.NewManager(mcp.Options{})
	t.Cleanup(replacement.Stop)
	if !mcpPanelActionAllowed(v1, chosen, "disable", manager, manager) {
		t.Fatal("fresh action was refused")
	}
	if mcpPanelActionAllowed(v1, chosen, "disable", manager, replacement) {
		t.Fatal("action was allowed after the manager was replaced")
	}
	scopeChanged := &mcp.Snapshot{Revision: 7, Servers: []mcp.ServerStatus{
		makeStatus("alpha", "user"),
		makeStatus("beta", "project"),
		makeStatus("Back", "user"),
	}}
	if _, ok := mcpPanelStatusMatches(scopeChanged, chosen); ok {
		t.Fatal("scope change kept the displayed choice valid")
	}
	if mcpPanelActionAllowed(scopeChanged, chosen, "disable", manager, manager) {
		t.Fatal("stale action was allowed after the server scope changed")
	}
	removed := &mcp.Snapshot{Revision: 7, Servers: []mcp.ServerStatus{
		makeStatus("alpha", "user"),
		makeStatus("Back", "user"),
	}}
	if mcpPanelActionAllowed(removed, chosen, "disable", manager, manager) {
		t.Fatal("stale action was allowed after the server disappeared")
	}
	configOff := makeStatus("beta", "user")
	configOff.ConfigEnabled = false
	configOff.State = "disabled"
	configOffSnapshot := &mcp.Snapshot{Revision: 7, Servers: []mcp.ServerStatus{
		makeStatus("alpha", "user"), configOff, makeStatus("Back", "user"),
	}}
	if mcpPanelActionAllowed(configOffSnapshot, chosen, "disable", manager, manager) {
		t.Fatal("stale disable action was allowed after config disabled the server")
	}
	preferenceOff := makeStatus("beta", "user")
	preferenceOff.ProjectDisabled = true
	preferenceOff.State = "disabled"
	preferenceSnapshot := &mcp.Snapshot{Revision: 7, Servers: []mcp.ServerStatus{
		makeStatus("alpha", "user"), preferenceOff, makeStatus("Back", "user"),
	}}
	if mcpPanelActionAllowed(preferenceSnapshot, chosen, "disable", manager, manager) {
		t.Fatal("stale disable action was allowed after the project disabled the server")
	}
}
