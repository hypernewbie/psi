package app

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

func mcpRemoveReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func mcpRemoveAssertBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got := mcpRemoveReadFile(t, path)
	if !bytes.Equal(got, want) {
		t.Fatalf("%s changed: got %s, want %s", path, got, want)
	}
}

type mcpRemoveOverlapSetup struct {
	r                *runtime
	userEP           *mcpPanelEndpoint
	projectEP        *mcpPanelEndpoint
	userPath         string
	projectPath      string
	preferencePath   string
	userBaseline     []byte
	projectBaseline  []byte
	preferenceBefore mcpNamedFileSnapshot
}

func setupMCPRemoveOverlap(t *testing.T) *mcpRemoveOverlapSetup {
	t.Helper()
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	fixture := newMCPPanelHTTPFixture(t)
	userEP := fixture.Endpoint("/user-overlap")
	projectEP := fixture.Endpoint("/project-overlap")
	r.projectTrust = approvedProject(t, r.store.Cwd())
	userPath := filepath.Join(r.agentDir, "mcp.json")
	projectPath := filepath.Join(r.store.Cwd(), ".pi", "mcp.json")
	userBaseline := []byte(`{"mcpServers":{` + fixture.ServerEntry("overlap", "/user-overlap") + `}}`)
	projectBaseline := []byte(`{"mcpServers":{` + fixture.ServerEntry("overlap", "/project-overlap") + `}}`)
	writeAppFile(t, userPath, string(userBaseline))
	writeAppFile(t, projectPath, string(projectBaseline))
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	projectEP.WaitInitialize(t, 1)
	if got := userEP.initializes.Load(); got != 0 {
		t.Fatalf("user overlap initialized %d times while project override was effective", got)
	}
	var namedOutput bytes.Buffer
	if quit, err := r.handleMCPCommand("disable overlap", &namedOutput); err != nil || quit {
		t.Fatalf("disable overlap: quit=%v err=%v", quit, err)
	}
	if !strings.Contains(namedOutput.String(), "disabled for this project") {
		t.Fatalf("disable overlap output = %q", namedOutput.String())
	}
	preferencePath := filepath.Join(r.agentDir, "mcp-disabled.json")
	preferenceBefore := captureMCPNamedFile(t, preferencePath)
	if !preferenceBefore.exists {
		t.Fatal("disable did not create a preference")
	}
	entries := readMCPDisabledEntries(t, preferencePath)
	if names := entries[canonicalTrustPath(r.store.Cwd())]; len(names) != 1 || names[0] != "overlap" {
		t.Fatalf("preference entries = %#v, want overlap", entries)
	}
	return &mcpRemoveOverlapSetup{
		r: r, userEP: userEP, projectEP: projectEP,
		userPath: userPath, projectPath: projectPath, preferencePath: preferencePath,
		userBaseline: userBaseline, projectBaseline: projectBaseline,
		preferenceBefore: preferenceBefore,
	}
}

func mcpRemoveOpenList(t *testing.T, r *runtime) (*mcpPanelScreen, func(string), func()) {
	t.Helper()
	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)
	send("/mcp\r")
	return screen, send, finish
}

func mcpRemoveWaitDisabledOverlap(t *testing.T, screen *mcpPanelScreen, source string) {
	t.Helper()
	waitMCPPanelScreen(t, screen, "disabled overlap row", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "overlap")
		return ok && strings.Contains(line, "overlap · disabled · disabled for this project") &&
			strings.Contains(line, source+" ·")
	})
}

func mcpRemoveNavigateToConfirmation(t *testing.T, screen *mcpPanelScreen, send func(string)) {
	t.Helper()
	send("\r")
	waitMCPPanelScreen(t, screen, "overlap action menu", func(text string) bool {
		return strings.Contains(text, "MCP server overlap") && mcpPanelSelectedOption(text, "Enable for this project")
	})
	send("\x1b[B")
	waitMCPPanelScreen(t, screen, "remove option selected", func(text string) bool {
		return strings.Contains(text, "MCP server overlap") && mcpPanelSelectedOption(text, "Remove")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "remove confirmation", func(text string) bool {
		return strings.Contains(text, "Remove overlap?") &&
			mcpPanelSelectedOption(text, "Cancel") &&
			strings.Contains(text, "scope: project mcp.json") &&
			strings.Contains(text, "same-name server in another scope can become active")
	})
}

func TestMCPPanelRemoveConfirmed(t *testing.T) {
	setup := setupMCPRemoveOverlap(t)
	screen, send, finish := mcpRemoveOpenList(t, setup.r)
	mcpRemoveWaitDisabledOverlap(t, screen, "project")
	mcpRemoveNavigateToConfirmation(t, screen, send)

	send("\r") // Cancel is selected first.
	waitMCPPanelScreen(t, screen, "list after cancel", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelTextHasRow(text, "overlap · disabled · disabled for this project")
	})
	if setup.r.mcpEditPending {
		t.Fatal("cancel left an edit pending")
	}
	mcpRemoveAssertBytes(t, setup.userPath, setup.userBaseline)
	mcpRemoveAssertBytes(t, setup.projectPath, setup.projectBaseline)
	assertMCPNamedFileUnchanged(t, setup.preferencePath, setup.preferenceBefore)
	if got := setup.userEP.initializes.Load(); got != 0 {
		t.Fatalf("cancel started user initialize: %d", got)
	}

	mcpRemoveNavigateToConfirmation(t, screen, send)
	send("\x1b[A") // Cancel -> Remove.
	waitMCPPanelScreen(t, screen, "confirm remove selected", func(text string) bool {
		return strings.Contains(text, "Remove overlap?") && mcpPanelSelectedOption(text, "Remove")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "completion notice in list", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && strings.Contains(text, "Saved. MCP live configuration is updating")
	})
	setup.userEP.WaitInitialize(t, 1)
	waitMCPPanelScreen(t, screen, "user fallback ready row", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelTextLineHas(text, "overlap · ready", "user ·")
	})
	if got := setup.projectEP.initializes.Load(); got != 1 {
		t.Fatalf("project initialize count after removal = %d, want 1", got)
	}
	mcpRemoveAssertBytes(t, setup.userPath, setup.userBaseline)
	if names, err := mcp.ConfigServerNames(setup.projectPath); err != nil || len(names) != 0 {
		t.Fatalf("project definitions after removal = %v, err %v; want empty", names, err)
	}
	entries := readMCPDisabledEntries(t, setup.preferencePath)
	if len(entries) != 0 {
		t.Fatalf("preference after successful cleanup = %#v, want pruned", entries)
	}

	// The list still owns input: select the fallback and open its actions.
	send("\x1b[A")
	waitMCPPanelScreen(t, screen, "fallback selected", func(text string) bool {
		line, ok := mcpPanelSelectedLine(text, "overlap")
		return ok && strings.Contains(line, "overlap · ready") && strings.Contains(line, "user ·")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "next action in same list", func(text string) bool {
		return strings.Contains(text, "MCP server overlap") &&
			strings.Contains(text, "definition: user mcp.json") &&
			mcpPanelSelectedOption(text, "Disable for this project") &&
			strings.Contains(text, "Tools")
	})
	send("\x1b")
	waitMCPPanelScreen(t, screen, "list after action check", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle)
	})
	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor before quit", func(string) bool {
		return semanticEditorReady(screen.model)
	})
	send("/quit\r")
	finish()
}

func TestMCPPanelRemoveCleanupFailure(t *testing.T) {
	setup := setupMCPRemoveOverlap(t)
	screen, send, finish := mcpRemoveOpenList(t, setup.r)
	mcpRemoveWaitDisabledOverlap(t, screen, "project")
	mcpRemoveNavigateToConfirmation(t, screen, send)

	lockPath := setup.preferencePath + ".lock"
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	send("\x1b[A")
	waitMCPPanelScreen(t, screen, "confirm remove selected", func(text string) bool {
		return strings.Contains(text, "Remove overlap?") && mcpPanelSelectedOption(text, "Remove")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "cleanup warning and outcome", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) || !strings.Contains(text, mcpPreferenceCleanupWarn) ||
			!strings.Contains(text, "Saved. MCP live configuration is updating") {
			return false
		}
		frame := screen.text()
		return strings.Index(frame, mcpPreferenceCleanupWarn) < strings.Index(frame, "Saved. MCP live configuration is updating")
	})
	waitMCPPanelScreen(t, screen, "accepted disabled user fallback", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) &&
			mcpPanelTextLineHas(text, "overlap · disabled · disabled for this project", "user ·")
	})
	if got := setup.userEP.initializes.Load(); got != 0 {
		t.Fatalf("failed cleanup initialized the disabled user fallback: %d", got)
	}
	if got := setup.projectEP.initializes.Load(); got != 1 {
		t.Fatalf("project initialize count after cleanup failure = %d, want 1", got)
	}
	assertMCPNamedFileUnchanged(t, setup.preferencePath, setup.preferenceBefore)
	entries := readMCPDisabledEntries(t, setup.preferencePath)
	canonical := canonicalTrustPath(setup.r.store.Cwd())
	if len(entries[canonical]) != 1 || entries[canonical][0] != "overlap" {
		t.Fatalf("preference after cleanup failure = %#v, want overlap", entries)
	}
	mcpRemoveAssertBytes(t, setup.userPath, setup.userBaseline)
	if names, err := mcp.ConfigServerNames(setup.projectPath); err != nil || len(names) != 0 {
		t.Fatalf("project definitions after cleanup failure = %v, err %v; want empty", names, err)
	}
	if info, err := os.Stat(lockPath); err != nil || !info.IsDir() {
		t.Fatalf("occupied preference lock changed: %v, %v", info, err)
	}

	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor after cleanup failure", func(string) bool {
		return semanticEditorReady(screen.model)
	})
	send("/quit\r")
	finish()
}

func TestMCPPanelRemoveEditFailure(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	r.projectTrust = approvedProject(t, r.store.Cwd())
	fixture := newMCPPanelHTTPFixture(t)
	target := fixture.Endpoint("/target")
	configPath := filepath.Join(r.agentDir, "mcp.json")
	writeAppFile(t, configPath, `{"mcpServers":{`+fixture.ServerEntry("target", "/target")+`}}`)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	target.WaitInitialize(t, 1)
	var namedOutput bytes.Buffer
	if quit, err := r.handleMCPCommand("disable target", &namedOutput); err != nil || quit {
		t.Fatalf("disable target: quit=%v err=%v", quit, err)
	}
	preferencePath := filepath.Join(r.agentDir, "mcp-disabled.json")
	preferenceBefore := captureMCPNamedFile(t, preferencePath)

	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)
	send("/mcp\r")
	waitMCPPanelScreen(t, screen, "disabled target list", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelTextHasRow(text, "target · disabled · disabled for this project")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "target action menu", func(text string) bool {
		return strings.Contains(text, "MCP server target") && mcpPanelSelectedOption(text, "Enable for this project")
	})
	send("\x1b[B")
	waitMCPPanelScreen(t, screen, "target remove selected", func(text string) bool {
		return strings.Contains(text, "MCP server target") && mcpPanelSelectedOption(text, "Remove")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "target remove confirmation", func(text string) bool {
		return strings.Contains(text, "Remove target?") && strings.Contains(text, "scope: user mcp.json")
	})
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	send("\x1b[A")
	waitMCPPanelScreen(t, screen, "confirm remove target", func(text string) bool {
		return strings.Contains(text, "Remove target?") && mcpPanelSelectedOption(text, "Remove")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "edit failure notice and retained row", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) &&
			strings.Contains(text, "MCP config edit failed (missing).") &&
			mcpPanelTextHasRow(text, "target · disabled · disabled for this project")
	})
	if r.mcpEditPending {
		t.Fatal("failed edit left pending set")
	}
	if _, err := os.Stat(configPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed edit recreated config: %v", err)
	}
	assertMCPNamedFileUnchanged(t, preferencePath, preferenceBefore)
	entries := readMCPDisabledEntries(t, preferencePath)
	if names := entries[canonicalTrustPath(r.store.Cwd())]; len(names) != 1 || names[0] != "target" {
		t.Fatalf("failed config edit ran preference cleanup: %#v", entries)
	}
	if got := target.initializes.Load(); got != 1 {
		t.Fatalf("failed config edit triggered reload/setup: initialize count %d", got)
	}

	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor after edit failure", func(string) bool {
		return semanticEditorReady(screen.model)
	})
	send("/quit\r")
	finish()
}

func TestMCPPanelRemoveClippedTarget(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	r.projectTrust = approvedProject(t, r.store.Cwd())
	fixture := newMCPPanelHTTPFixture(t)
	endpoint := fixture.EmptyEndpoint("/long")
	longName := "long-" + strings.Repeat("a", 70)
	configPath := filepath.Join(r.agentDir, "mcp.json")
	baseline := []byte(`{"mcpServers":{` + fixture.ServerEntry(longName, "/long") + `}}`)
	writeAppFile(t, configPath, string(baseline))
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	endpoint.WaitInitialize(t, 1)

	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)
	send("/mcp\r")
	waitMCPPanelScreen(t, screen, "clipped server row", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "→") && strings.Contains(line, longName[:16]) {
				return true
			}
		}
		return false
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "clipped target actions", func(text string) bool {
		return mcpPanelSelectedOption(text, "Disable for this project")
	})
	send("\x1b[B")
	waitMCPPanelScreen(t, screen, "clipped target remove selected", func(text string) bool {
		return mcpPanelSelectedOption(text, "Remove") && !strings.Contains(text, "Tools")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "clipped confirmation refused", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && strings.Contains(text, mcpRemovalTooSmallNotice)
	})
	if r.mcpEditPending {
		t.Fatal("clipped removal started an edit")
	}
	mcpRemoveAssertBytes(t, configPath, baseline)
	if got := endpoint.initializes.Load(); got != 1 {
		t.Fatalf("clipped removal triggered setup: initialize count %d", got)
	}
	if _, err := os.Stat(filepath.Join(r.agentDir, "mcp-disabled.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clipped removal touched preferences: %v", err)
	}

	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor after clipped removal", func(string) bool {
		return semanticEditorReady(screen.model)
	})
	send("/quit\r")
	finish()
}

func TestMCPPanelRemoveExitLeavesResultForREPL(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	r.projectTrust = approvedProject(t, r.store.Cwd())
	fixture := newMCPPanelHTTPFixture(t)
	endpoint := fixture.Endpoint("/direct")
	writeAppFile(t, filepath.Join(r.agentDir, "mcp.json"), `{"mcpServers":{`+fixture.ServerEntry("row", "/direct")+`}}`)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	endpoint.WaitInitialize(t, 1)

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	console := terminal.NewConsole(inR, io.Discard)
	console.SizeFunc = func() (int, int) { return 80, 24 }
	t.Cleanup(func() {
		_ = inW.Close()
		console.Close()
		_ = inR.Close()
	})
	lifecycle := &terminalLifecycle{console: console, signals: make(chan os.Signal, 4)}
	r.lifecycle = lifecycle
	r.mcpEditResults = make(chan mcpManagementResult, 1)
	entered := make(chan struct{})
	r.mcpPanelEntered = func() {
		r.mcpEditPending = true
		close(entered)
	}
	done := make(chan error, 1)
	go func() { done <- r.runMCPListPanel(io.Discard) }()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case <-entered:
	case <-timer.C:
		t.Fatal("list panel did not enter")
	}
	if _, err := inW.Write([]byte("\x1b")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("list panel exit error: %v", err)
		}
	case <-timer.C:
		t.Fatal("list panel did not return after Esc")
	}
	if !r.mcpEditPending {
		t.Fatal("list exit cleared pending edit")
	}
	result := mcpManagementResult{
		manager: r.mcpManager(), session: r.store.Header().ID, cwd: r.store.Cwd(),
		scope: "user", name: "row", remove: true, preferenceCleared: true,
	}
	r.mcpEditResults <- result
	select {
	case got := <-r.mcpEditResults:
		if got != result {
			t.Fatalf("buffered result changed: %+v", got)
		}
	default:
		t.Fatal("result delivered after list exit was not available to the REPL")
	}
	if !r.mcpEditPending {
		t.Fatal("delivering a result after list exit cleared pending outside the REPL")
	}
	r.mcpEditPending = false
}

func TestMCPPanelRemoveStaleResult(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	r.projectTrust = approvedProject(t, r.store.Cwd())
	fixture := newMCPPanelHTTPFixture(t)
	keepEndpoint := fixture.Endpoint("/keep")
	userPath := filepath.Join(r.agentDir, "mcp.json")
	writeAppFile(t, userPath, `{"mcpServers":{`+
		`"target":{"command":"fixture","enabled":false},`+
		fixture.ServerEntry("keep", "/keep")+`}}`)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	keepEndpoint.WaitInitialize(t, 1)

	currentCwd := r.store.Cwd()
	otherCwd := t.TempDir()
	store := newMCPDisabledStore(r.agentDir)
	if err := store.set(currentCwd, "target", true); err != nil {
		t.Fatal(err)
	}
	if err := store.set(currentCwd, "other-name", true); err != nil {
		t.Fatal(err)
	}
	if err := store.set(otherCwd, "elsewhere", true); err != nil {
		t.Fatal(err)
	}
	r.mcpEditResults = make(chan mcpManagementResult, 1)
	if err := r.startMCPManagementEdit("user", "target", mcp.Server{}, true); err != nil {
		t.Fatal(err)
	}
	var result mcpManagementResult
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case result = <-r.mcpEditResults:
	case <-timer.C:
		t.Fatal("remove worker did not return a result")
	}
	if result.err != nil || !result.remove || !result.preferenceCleared {
		t.Fatalf("remove result = %+v, want success with cleanup", result)
	}
	if names, err := mcp.ConfigServerNames(userPath); err != nil || len(names) != 1 || names[0] != "keep" {
		t.Fatalf("config after remove = %v, err %v; want keep only", names, err)
	}

	next, err := session.New(session.OpenOptions{Cwd: currentCwd, SessionDir: t.TempDir(), AgentDir: r.agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.replace(next); err != nil {
		t.Fatalf("replace session: %v", err)
	}
	keepEndpoint.WaitInitialize(t, 2)
	newManager := r.mcpManager()
	if newManager == nil || newManager == result.manager {
		t.Fatal("session replacement did not install a fresh manager")
	}
	before := newManager.Snapshot()
	if before == nil {
		t.Fatal("fresh manager has no snapshot")
	}

	kind, text := r.settleMCPEdit(result)
	if r.mcpEditPending {
		t.Fatal("settling the stale result left pending set")
	}
	if kind != terminal.NoticeInfo || !strings.Contains(text, "Saved, not activated: the session changed before the edit completed.") {
		t.Fatalf("stale settlement = kind %v text %q", kind, text)
	}
	if r.mcpManager() != newManager {
		t.Fatal("stale result replaced the fresh manager")
	}
	after := newManager.Snapshot()
	if after == nil || after.Revision != before.Revision {
		t.Fatalf("stale result reloaded the fresh manager: revision %v -> %v", before, after)
	}
	keepFound := false
	targetFound := false
	for _, status := range after.Servers {
		if status.Name == "keep" {
			keepFound = true
		}
		if status.Name == "target" {
			targetFound = true
		}
	}
	if !keepFound || targetFound {
		t.Fatalf("fresh manager snapshot after stale settle = %+v, want keep only", after.Servers)
	}
	otherNames, err := store.list(otherCwd)
	if err != nil || len(otherNames) != 1 || !otherNames["elsewhere"] {
		t.Fatalf("other cwd preference = %#v, err %v; want elsewhere", otherNames, err)
	}
	currentNames, err := store.list(currentCwd)
	if err != nil || len(currentNames) != 1 || !currentNames["other-name"] {
		t.Fatalf("current cwd preference = %#v, err %v; want other-name only", currentNames, err)
	}
	result.manager.Stop()
	result.manager.Wait()
}

func TestMCPPanelRemoveStaleCleanupWarning(t *testing.T) {
	r := testRuntime(t)
	manager := mcp.NewManager(mcp.Options{})
	t.Cleanup(manager.Stop)
	r.mcpAccount = &mcpAccount{current: manager}
	r.mcpEditPending = true
	before := manager.Snapshot()
	result := mcpManagementResult{
		manager: manager, session: "stale-session", cwd: r.store.Cwd(),
		scope: "user", name: "target", remove: true,
	}
	kind, text := r.settleMCPEdit(result)
	if r.mcpEditPending {
		t.Fatal("stale result left pending set")
	}
	want := mcpPreferenceCleanupWarn + "\nSaved, not activated: the session changed before the edit completed."
	if kind != terminal.NoticeInfo || text != want {
		t.Fatalf("stale cleanup warning = kind %v text %q, want %q", kind, text, want)
	}
	if manager.Snapshot() != before {
		t.Fatal("stale result reloaded the current manager")
	}
}
