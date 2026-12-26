package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/mcp"
)

func mcpNamedFlags(manager *mcp.Manager) map[string]mcp.ServerStatus {
	flags := map[string]mcp.ServerStatus{}
	snapshot := manager.Snapshot()
	if snapshot == nil {
		return flags
	}
	for _, status := range snapshot.Servers {
		flags[status.Name] = status
	}
	return flags
}

type mcpNamedFileSnapshot struct {
	exists bool
	data   []byte
	info   os.FileInfo
}

func captureMCPNamedFile(t *testing.T, path string) mcpNamedFileSnapshot {
	t.Helper()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return mcpNamedFileSnapshot{}
	}
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return mcpNamedFileSnapshot{exists: true, data: data, info: info}
}

func assertMCPNamedFileUnchanged(t *testing.T, path string, before mcpNamedFileSnapshot) {
	t.Helper()
	after := captureMCPNamedFile(t, path)
	if before.exists != after.exists || !bytes.Equal(before.data, after.data) {
		t.Fatalf("preference bytes changed: got %q (exists=%v), want %q (exists=%v)", after.data, after.exists, before.data, before.exists)
	}
	if before.exists && !os.SameFile(before.info, after.info) {
		t.Fatal("refusal replaced the preference file")
	}
}

func TestMCPNamedToggle(t *testing.T) {
	fixture := newMCPPanelHTTPFixture(t)
	dash := fixture.Endpoint("/dash")
	reserved := fixture.Endpoint("/reserved")
	fixture.Endpoint("/off")
	r := testRuntime(t)
	config := `{"mcpServers":{` +
		fixture.ServerEntry("-dash", "/dash") + `,` +
		fixture.ServerEntry("status", "/reserved") + `,` +
		fixture.ServerEntry("add", "/reserved") + `,` +
		fixture.ServerEntry("remove", "/reserved") + `,` +
		fixture.ServerEntry("enable", "/reserved") + `,` +
		fixture.ServerEntry("disable", "/reserved") + `,` +
		fixture.ServerEntry("reconnect", "/reserved") + `,` +
		`"off":{"type":"http","url":` + mcpDisabledJSONKey(t, fixture.URLFor("/off")) + `,"exposure":"direct","timeout":300,"enabled":false}` +
		`}}`
	writeAppFile(t, filepath.Join(r.agentDir, "mcp.json"), config)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	dash.WaitInitialize(t, 1)
	reserved.WaitInitialize(t, 6)
	manager := r.mcpManager()
	if manager == nil {
		t.Fatal("MCP manager was not started")
	}
	preferencePath := filepath.Join(r.agentDir, "mcp-disabled.json")
	waitFlags := mcpNamedFlags(manager)
	if len(waitFlags) != 8 {
		t.Fatalf("initial snapshot has %d servers, want 8: %#v", len(waitFlags), waitFlags)
	}

	runTolerant := func(arg string) string {
		t.Helper()
		var out bytes.Buffer
		quit, err := r.handleMCPCommand(arg, &out)
		if err != nil || quit {
			t.Fatalf("handle %q: quit=%v err=%v", arg, quit, err)
		}
		return out.String()
	}
	assertRefused := func(arg string) {
		t.Helper()
		beforeDisk := captureMCPNamedFile(t, preferencePath)
		beforeFlags := mcpNamedFlags(manager)
		output := runTolerant(arg)
		if strings.Contains(output, "secret-canary") || strings.Contains(output, "ghost") || strings.Contains(output, "-DASH") {
			t.Fatalf("refusal for %q echoed input: %q", arg, output)
		}
		assertMCPNamedFileUnchanged(t, preferencePath, beforeDisk)
		afterFlags := mcpNamedFlags(manager)
		if len(afterFlags) != len(beforeFlags) {
			t.Fatalf("refusal for %q changed server count: %d, want %d", arg, len(afterFlags), len(beforeFlags))
		}
		for name, before := range beforeFlags {
			after, ok := afterFlags[name]
			if !ok || after.ConfigEnabled != before.ConfigEnabled || after.ProjectDisabled != before.ProjectDisabled ||
				after.EnabledSource != before.EnabledSource || after.Source != before.Source {
				t.Fatalf("refusal for %q changed live flags for %q: got %+v, want %+v", arg, name, after, before)
			}
		}
	}

	for _, arg := range []string{
		"enable",
		"disable",
		"enable -dash extra",
		"disable -dash extra",
		"enable ghost",
		"disable secret-canary",
		"enable -DASH",
		"disable -DASH",
		"Disable -dash",
	} {
		assertRefused(arg)
	}
	for _, reservedName := range []string{"status", "add", "remove", "enable", "disable", "reconnect"} {
		for _, action := range []string{"enable", "disable", "login", "logout"} {
			assertRefused(action + " " + reservedName)
		}
	}
	for _, arg := range []string{"enable off", "disable off"} {
		output := runTolerant(arg)
		if !strings.Contains(output, "disabled in the user mcp.json") {
			t.Fatalf("%q output = %q, want config scope reason", arg, output)
		}
	}
	assertRefused("enable off")
	assertRefused("disable off")

	r.mcpEditPending = true
	for _, arg := range []string{"disable -dash", "enable -dash", "login -dash", "logout -dash"} {
		output := runTolerant(arg)
		if !strings.Contains(output, mcpPendingEditNotice) {
			t.Fatalf("%q output = %q, want pending edit notice", arg, output)
		}
		assertRefused(arg)
	}
	r.mcpEditPending = false

	noManager := testRuntime(t)
	var noOut bytes.Buffer
	if quit, err := noManager.handleMCPCommand("disable -dash", &noOut); err != nil || quit {
		t.Fatalf("absent manager: quit=%v err=%v", quit, err)
	}
	if !strings.Contains(noOut.String(), "mcp: not started") {
		t.Fatalf("absent manager output = %q", noOut.String())
	}
	if noManager.mcpManager() != nil {
		t.Fatal("absent manager command started a manager")
	}
	if _, err := os.Stat(filepath.Join(noManager.agentDir, "mcp-disabled.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent manager command wrote preference: %v", err)
	}

	output := runTolerant("disable -dash")
	if strings.TrimSpace(output) != "disabled for this project" {
		t.Fatalf("disable -dash output = %q", output)
	}
	entries := readMCPDisabledEntries(t, preferencePath)
	canonicalWork := canonicalTrustPath(r.store.Cwd())
	if len(entries) != 1 || len(entries[canonicalWork]) != 1 || entries[canonicalWork][0] != "-dash" {
		t.Fatalf("preference after disable = %#v, want %q -> [-dash]", entries, canonicalWork)
	}
	status := mcpNamedFlags(manager)["-dash"]
	if !status.ConfigEnabled || !status.ProjectDisabled || status.State != "disabled" {
		t.Fatalf("-dash after disable = %+v, want project-disabled", status)
	}
	if got := dash.initializes.Load(); got != 1 {
		t.Fatalf("dash initialize count after disable = %d, want 1", got)
	}

	for _, arg := range []string{"disable -dash extra", "enable ghost", "enable status", "enable off"} {
		assertRefused(arg)
	}
	r.mcpEditPending = true
	assertRefused("disable -dash")
	r.mcpEditPending = false

	if err := newMCPDisabledStore(r.agentDir).set(r.store.Cwd(), "-dash", false); err != nil {
		t.Fatalf("second store clear: %v", err)
	}
	entries = readMCPDisabledEntries(t, preferencePath)
	if len(entries) != 0 {
		t.Fatalf("second store did not clear preference: %#v", entries)
	}
	status = mcpNamedFlags(manager)["-dash"]
	if !status.ConfigEnabled || !status.ProjectDisabled || status.State != "disabled" {
		t.Fatalf("live -dash changed by another store: %+v", status)
	}

	output = runTolerant("disable -dash")
	if strings.TrimSpace(output) != "disabled for this project" {
		t.Fatalf("repeat disable output = %q", output)
	}
	entries = readMCPDisabledEntries(t, preferencePath)
	if len(entries) != 1 || len(entries[canonicalWork]) != 1 || entries[canonicalWork][0] != "-dash" {
		t.Fatalf("repaired preference = %#v, want %q -> [-dash]", entries, canonicalWork)
	}
	status = mcpNamedFlags(manager)["-dash"]
	if !status.ProjectDisabled || status.State != "disabled" {
		t.Fatalf("-dash after repair = %+v, want still disabled", status)
	}
	if got := dash.initializes.Load(); got != 1 {
		t.Fatalf("repairing disk state started %d initialize requests, want 1", got)
	}

	output = runTolerant("enable -dash")
	if strings.TrimSpace(output) != "enabled for this project" {
		t.Fatalf("enable -dash output = %q", output)
	}
	dash.WaitInitialize(t, 2)
	if got := dash.initializes.Load(); got != 2 {
		t.Fatalf("dash initialize count after enable = %d, want 2", got)
	}
	entries = readMCPDisabledEntries(t, preferencePath)
	if len(entries) != 0 {
		t.Fatalf("preference after enable = %#v, want pruned {}", entries)
	}
	status = mcpNamedFlags(manager)["-dash"]
	if !status.ConfigEnabled || status.ProjectDisabled {
		t.Fatalf("-dash after enable = %+v, want preference cleared", status)
	}
}

func TestMCPNamedWriteFailure(t *testing.T) {
	fixture := newMCPPanelHTTPFixture(t)
	target := fixture.Endpoint("/target")
	target.HoldFirstInitialize(t)
	r := testRuntime(t)
	config := `{"mcpServers":{` + fixture.ServerEntry("target", "/target") + `}}`
	writeAppFile(t, filepath.Join(r.agentDir, "mcp.json"), config)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	target.WaitInitializeHeld(t)
	if got := target.initializes.Load(); got != 1 {
		t.Fatalf("held initialize count = %d, want 1", got)
	}
	manager := r.mcpManager()
	if manager == nil {
		t.Fatal("MCP manager was not started")
	}
	preferencePath := filepath.Join(r.agentDir, "mcp-disabled.json")
	beforeDisk := captureMCPNamedFile(t, preferencePath)
	beforeFlags := mcpNamedFlags(manager)["target"]
	if beforeFlags.ProjectDisabled || !beforeFlags.ConfigEnabled || beforeFlags.State != "connecting" {
		t.Fatalf("live target before disable = %+v", beforeFlags)
	}
	if err := os.MkdirAll(preferencePath+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if quit, err := r.handleMCPCommand("disable target", &out); err != nil || quit {
		t.Fatalf("disable target: quit=%v err=%v", quit, err)
	}
	if strings.TrimSpace(out.String()) != mcpPreferenceWriteError {
		t.Fatalf("write failure output = %q, want fixed error %q", out.String(), mcpPreferenceWriteError)
	}
	assertMCPNamedFileUnchanged(t, preferencePath, beforeDisk)
	afterFlags := mcpNamedFlags(manager)["target"]
	if afterFlags.ProjectDisabled || !afterFlags.ConfigEnabled || afterFlags.State != "connecting" {
		t.Fatalf("live target after failed write = %+v, want unchanged", afterFlags)
	}

	target.ReleaseInitializeGate()
	target.WaitToolList(t, 1)
	if got := target.initializes.Load(); got != 1 {
		t.Fatalf("initialize count after released setup = %d, want 1", got)
	}

	t.Run("no-mcp ignores bad store", func(t *testing.T) {
		noMCP := testRuntime(t)
		noMCP.options.NoMCP = true
		badPath := filepath.Join(noMCP.agentDir, "mcp-disabled.json")
		writeAppFile(t, badPath, `{"mcpServers":`)
		before := captureMCPNamedFile(t, badPath)
		noMCP.startMCP()
		if noMCP.mcpManager() != nil || noMCP.mcpAccount != nil {
			t.Fatal("--no-mcp started a manager")
		}
		if noMCP.mcpPreferenceWarning != "" {
			t.Fatalf("--no-mcp retained load warning %q", noMCP.mcpPreferenceWarning)
		}
		var statusOut bytes.Buffer
		if quit, err := noMCP.handleMCPCommand("status", &statusOut); err != nil || quit {
			t.Fatalf("status: quit=%v err=%v", quit, err)
		}
		if !strings.Contains(statusOut.String(), "disabled by --no-mcp") || strings.Contains(statusOut.String(), mcpPreferenceReadWarning) {
			t.Fatalf("--no-mcp status output = %q", statusOut.String())
		}
		var toggleOut bytes.Buffer
		if quit, err := noMCP.handleMCPCommand("disable target", &toggleOut); err != nil || quit {
			t.Fatalf("disable: quit=%v err=%v", quit, err)
		}
		if !strings.Contains(toggleOut.String(), "disabled by --no-mcp") {
			t.Fatalf("--no-mcp toggle output = %q", toggleOut.String())
		}
		assertMCPNamedFileUnchanged(t, badPath, before)
		if noMCP.mcpPreferenceWarning != "" {
			t.Fatalf("--no-mcp commands set load warning %q", noMCP.mcpPreferenceWarning)
		}
	})
}
