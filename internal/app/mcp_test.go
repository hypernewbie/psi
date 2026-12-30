package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/session"
)

func TestMCPCommandStatusIsSnapshotOnly(t *testing.T) {
	var out bytes.Buffer
	r := &runtime{options: Options{NoMCP: true}}
	if _, err := r.handleMCPCommand("", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "disabled by --no-mcp") {
		t.Fatalf("disabled status = %q", out.String())
	}
	out.Reset()
	r = &runtime{}
	if _, err := r.handleMCPCommand("", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "not started") {
		t.Fatalf("unstarted status = %q", out.String())
	}
	out.Reset()
	if _, err := r.handleMCPCommand("reconnect", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "usage: /mcp [status|add|remove|enable|disable|reconnect|login|logout]") {
		t.Fatalf("argument status = %q", out.String())
	}
	out.Reset()
	r = &runtime{options: Options{NoMCP: true}}
	if _, err := r.handleMCPCommand("add", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "disabled by --no-mcp") {
		t.Fatalf("management action under --no-mcp = %q", out.String())
	}
}

func TestMCPSectionsSuppressedForCustomPrompt(t *testing.T) {
	toolsAtRequest := []mcp.Tool{{Name: "mcp__s__t"}}
	base := []config.PromptSection{{Name: "docs", Body: "docs"}}
	sections := mcpSections(base, toolsAtRequest, config.LanguageChinese)
	if len(sections) != 2 || sections[1].Name != "mcp" || !strings.Contains(sections[1].Body, "不要自动再次调用") {
		t.Fatalf("automatic prompt sections = %+v", sections)
	}
	custom := []config.PromptSection{{Name: "preamble", Body: "custom"}}
	sections = mcpSections(custom, toolsAtRequest, config.LanguageChinese)
	if len(sections) != 1 || sections[0] != custom[0] {
		t.Fatalf("custom prompt gained MCP guidance: %+v", sections)
	}
	sections = mcpSections(base, nil, config.LanguageChinese)
	if len(sections) != 1 {
		t.Fatalf("unavailable MCP gained guidance: %+v", sections)
	}
}

func TestSessionReplacementOwnsFreshMCPManager(t *testing.T) {
	r := testRuntime(t)
	fixture := newMCPPanelHTTPFixture(t)
	targetA := fixture.Endpoint("/target-a")
	targetA2 := fixture.Endpoint("/target-a2")
	siblingB := fixture.Endpoint("/sibling-b")
	siblingB2 := fixture.Endpoint("/sibling-b2")
	configPath := filepath.Join(r.agentDir, "mcp.json")
	writeConfig := func(targetPath, siblingPath string) {
		t.Helper()
		writeAppFile(t, configPath, `{"mcpServers":{`+
			fixture.ServerEntry("target", targetPath)+`,`+
			fixture.ServerEntry("sibling", siblingPath)+`}}`)
	}
	writeConfig("/target-a", "/sibling-b")
	r.mcpAccount = &mcpAccount{}
	r.startMCP()
	old := r.mcpManager()
	if old == nil {
		t.Fatal("startup manager missing")
	}
	targetA.WaitInitialize(t, 1)
	siblingB.WaitInitialize(t, 1)
	if err := newMCPDisabledStore(r.agentDir).set(r.store.Cwd(), "target", true); err != nil {
		t.Fatal(err)
	}

	writeConfig("/target-a2", "/sibling-b")
	r.reloadMCP()
	targetA2.WaitInitialize(t, 1)

	next, err := session.New(session.OpenOptions{Cwd: r.store.Cwd(), SessionDir: t.TempDir(), AgentDir: r.agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := next.TryLock(); err != nil {
		t.Fatal(err)
	}
	if err := r.replace(next); err == nil {
		t.Fatal("replace accepted a store that was already locked")
	}
	if r.mcpManager() != old {
		t.Fatal("failed replacement changed the active manager")
	}
	next.Unlock()
	writeConfig("/target-a2", "/sibling-b2")
	if err := r.replace(next); err != nil {
		t.Fatal(err)
	}
	fresh := r.mcpManager()
	if fresh == nil || fresh == old {
		t.Fatal("committed replacement did not install a fresh manager")
	}
	siblingB2.WaitInitialize(t, 1)
	if got := targetA2.initializes.Load(); got != 1 {
		t.Fatalf("fresh manager initialized the disabled target: total %d, want 1", got)
	}
	freshSnapshot := fresh.Snapshot()
	if freshSnapshot == nil {
		t.Fatal("fresh manager has no snapshot")
	}
	var targetStatus *mcp.ServerStatus
	for i := range freshSnapshot.Servers {
		if freshSnapshot.Servers[i].Name == "target" {
			targetStatus = &freshSnapshot.Servers[i]
		}
	}
	if targetStatus == nil || targetStatus.State != "disabled" || !targetStatus.ProjectDisabled || !targetStatus.ConfigEnabled {
		t.Fatalf("fresh manager target = %+v, want project-disabled", targetStatus)
	}
	if _, ok := freshSnapshot.Find("mcp__target__echo"); ok {
		t.Fatal("fresh manager published a route for the disabled target")
	}

	independentCwd := t.TempDir()
	independentChoices, err := newMCPDisabledStore(r.agentDir).list(independentCwd)
	if err != nil || len(independentChoices) != 0 {
		t.Fatalf("independent cwd inherited choices: %#v, err %v", independentChoices, err)
	}
	independent := mcp.NewManager(mcp.Options{Input: mcp.Input{UserPath: configPath, Cwd: independentCwd, ReadAvailable: true}, ProjectDisabled: independentChoices})
	independent.Start()
	targetA2.WaitInitialize(t, 2)
	independentSnapshot := independent.Snapshot()
	foundIndependent := false
	for _, status := range independentSnapshot.Servers {
		if status.Name == "target" && status.ConfigEnabled && !status.ProjectDisabled {
			foundIndependent = true
		}
	}
	if !foundIndependent {
		t.Fatalf("independent cwd did not enable the target: %+v", independentSnapshot.Servers)
	}
	independent.Stop()
	independent.Wait()

	candidate := *r
	r.adoptConfiguration(&candidate)
	if r.mcpManager() != fresh {
		t.Fatal("model/configuration install replaced the MCP manager")
	}
	r.stopMCP()
	waitManager(t, fresh, 5*time.Second)
	waitManager(t, old, 5*time.Second)
}

func TestMCPReloadOfFirstProjectConfigRequiresTrust(t *testing.T) {
	for _, tc := range []struct {
		name         string
		defaultTrust string
		wantProject  bool
		replace      bool
	}{
		{name: "undecided", defaultTrust: "ask"},
		{name: "never trust", defaultTrust: "never"},
		{name: "always trust", defaultTrust: "always", wantProject: true},
		{name: "replaced after saved approval", defaultTrust: "ask", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "project")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			options := Options{NoSkills: true, NoContextFiles: true}
			agentDir := t.TempDir()
			if tc.replace {
				before := newProjectTrustStore(agentDir).snapshotForTest(t)
				if err := before.saveChoice(projectTrustOption{savedPath: canonicalTrustPath(work), trusted: true}, "en"); err != nil {
					t.Fatal(err)
				}
			}
			trust, err := resolveProjectTrust(options, work, agentDir, config.Settings{DefaultProjectTrust: tc.defaultTrust}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			store, err := session.New(session.OpenOptions{Cwd: work, AgentDir: agentDir})
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				r := &runtime{store: store, agentDir: agentDir, options: options, projectTrust: trust}
				r.startMCP()
				manager := r.mcpManager()
				defer func() { r.stopMCP(); manager.Wait() }()
				synctest.Wait()
				before := manager.Snapshot().Revision
				if tc.replace {
					if !r.mcpInput().ProjectTrusted {
						t.Fatal("original folder must be trusted before replacement")
					}
					// Keep the old folder alive so its identity cannot be reused.
					if err := os.Rename(work, filepath.Join(filepath.Dir(work), "original")); err != nil {
						t.Fatal(err)
					}
				}
				// Disabled entries show which configs were accepted without starting a launcher.
				writeAppFile(t, filepath.Join(work, ".pi", "mcp.json"),
					`{"mcpServers":{"project":{"command":"fixture","enabled":false}}}`)
				writeAppFile(t, filepath.Join(agentDir, "mcp.json"),
					`{"mcpServers":{"user":{"command":"fixture","enabled":false}}}`)
				writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"en","theme":"dark"}`)
				writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"zh","theme":"light"}`)
				if err := r.reloadTheme(); err != nil {
					t.Fatal(err)
				}
				if err := r.reloadResources(); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				after := manager.Snapshot()
				var user, project bool
				for _, server := range after.Servers {
					user = user || server.Name == "user"
					project = project || server.Name == "project"
				}
				// All reload paths must use the same startup decision.
				wantLanguage, wantTheme := "en", "dark"
				if tc.wantProject {
					wantLanguage, wantTheme = "zh", "light"
				}
				if r.cfg.Language != wantLanguage || r.themeName != wantTheme {
					t.Errorf("reload applied language=%q theme=%q, want %q and %q", r.cfg.Language, r.themeName, wantLanguage, wantTheme)
				}
				if after.Revision <= before || !user || project != tc.wantProject {
					t.Fatalf("reloaded MCP servers = %+v, want user=true, project=%t", after.Servers, tc.wantProject)
				}
			})
		})
	}
}

func waitManager(t *testing.T, manager *mcp.Manager, budget time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		manager.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(budget):
		t.Fatal("manager cleanup did not finish")
	}
}
