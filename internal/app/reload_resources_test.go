package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/session"
)

func TestReloadResourcesRefreshesInstructionsAndSkills(t *testing.T) {
	// The global .agents fallback must not leak into the fixture.
	t.Setenv("HOME", t.TempDir())
	cwd, agentDir := t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: cwd, AgentDir: agentDir, Persist: false})
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{store: store, agentDir: agentDir, projectTrust: projectTrusted, settings: config.Settings{DefaultTools: []string{"read"}}}
	skillDir := filepath.Join(cwd, ".pi", "skills", "fresh")
	if err := os.MkdirAll(skillDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("new instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: fresh\ndescription: fresh skill\n---\ncontent\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.prompt, "new instructions") || !strings.Contains(r.prompt, "fresh") || len(r.skills) != 1 || r.cfg.System != r.prompt {
		t.Fatalf("resources not refreshed: skills=%v prompt=%s", r.skills, r.prompt)
	}
	r.projectTrust = projectUntrusted
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	if len(r.skills) != 0 {
		t.Fatalf("untrusted project skill loaded: %v", r.skills)
	}
}

func TestReloadResourcesHonorsDisabledOptions(t *testing.T) {
	cwd, agentDir := t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: cwd, AgentDir: agentDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("disabled instruction"), 0600); err != nil {
		t.Fatal(err)
	}
	r := &runtime{store: store, agentDir: agentDir, options: Options{NoContextFiles: true, NoSkills: true}}
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.prompt, "disabled instruction") || len(r.skills) != 0 {
		t.Fatalf("disabled resources loaded: %s", r.prompt)
	}
}

func TestReloadResourcesInstallsMCPPolicyTransactionally(t *testing.T) {
	cwd, agentDir := t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: cwd, AgentDir: agentDir})
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{store: store, agentDir: agentDir, projectTrust: projectTrusted, settings: config.Settings{DefaultTools: []string{"read"}}}
	settingsPath := filepath.Join(agentDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"mcp":{"allowProjectCommands":true},"timeouts":{"mcpOAuth":{"cleanup":2.5}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	if !r.settings.MCPAllowProjectCommands || r.mcpInput().OAuthTimeouts.Cleanup != 2500*time.Millisecond {
		t.Fatal("MCP policy was not installed")
	}
	if err := os.WriteFile(settingsPath, []byte(`{"mcp":{"allowProjectCommands":false},"timeouts":{"mcpOAuth":{"cleanup":0}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.reloadResources(); err == nil {
		t.Fatal("malformed settings must fail the reload")
	}
	if !r.settings.MCPAllowProjectCommands || r.mcpInput().OAuthTimeouts.Cleanup != 2500*time.Millisecond {
		t.Fatal("failed reload changed the MCP policy")
	}
}

func TestReloadResourcesAppliesQueueModes(t *testing.T) {
	cwd, agentDir := t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: cwd, AgentDir: agentDir})
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{store: store, agentDir: agentDir, projectTrust: projectTrusted, settings: config.Settings{
		DefaultTools: []string{"read"}, SteeringMode: "one-at-a-time", FollowUpMode: "one-at-a-time",
	}}
	settingsPath := filepath.Join(agentDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"steeringMode":"all","followUpMode":"all"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	if r.settings.SteeringMode != "all" || r.settings.FollowUpMode != "all" {
		t.Fatalf("queue modes not reloaded: steering=%q followUp=%q", r.settings.SteeringMode, r.settings.FollowUpMode)
	}
	// A failed reload keeps the last valid modes instead of reverting to defaults.
	if err := os.WriteFile(settingsPath, []byte(`{"steeringMode":`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.reloadResources(); err == nil {
		t.Fatal("malformed settings must fail the reload")
	}
	if r.settings.SteeringMode != "all" || r.settings.FollowUpMode != "all" {
		t.Fatalf("failed reload changed queue modes: steering=%q followUp=%q", r.settings.SteeringMode, r.settings.FollowUpMode)
	}
}
