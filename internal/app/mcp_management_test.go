package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/terminal"
)

func TestMCPManagementHelpIsVisible(t *testing.T) {
	help := helpText("test")
	for _, want := range []string{"psi mcp or psi mcp list", "Servers disabled for this project are not checked", "psi mcp add --scope user|project --transport stdio", "psi mcp add --scope user|project --transport http", "psi mcp remove --scope user|project", "/mcp opens the server list", "/mcp status", "/mcp add and /mcp remove", "/mcp enable|disable <name>", "/mcp reconnect <name|all>", "<agentDir>/mcp-disabled.json", "enabled:false wins as a hard off", "Use --name=<name>"} {
		if !strings.Contains(help, want) {
			t.Errorf("help text missing %q", want)
		}
	}
}

func TestMCPManagementCLIAddRemove(t *testing.T) {
	agentDir, cwd, other := t.TempDir(), t.TempDir(), t.TempDir()
	t.Chdir(cwd)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	args := []string{"mcp", "add", "--scope", "user", "--transport", "stdio", "--name=-demo", "--", "/fixture/server", "--literal", "two words"}
	handled, err := runMCPCLI(args, "test", io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("add handled=%v err=%v", handled, err)
	}
	path := filepath.Join(agentDir, "mcp.json")
	cfg, err := mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "-demo" || cfg.Servers[0].Command != "/fixture/server" || len(cfg.Servers[0].Args) != 2 || cfg.Servers[0].Args[0] != "--literal" || cfg.Servers[0].Args[1] != "two words" {
		t.Fatalf("saved server = %+v", cfg.Servers)
	}
	store := newMCPDisabledStore(agentDir)
	for _, seed := range []struct {
		cwd, name string
	}{
		{cwd, "-demo"}, {cwd, "keep"}, {other, "-demo"},
	} {
		if err := store.set(seed.cwd, seed.name, true); err != nil {
			t.Fatalf("seed preference %s %s: %v", seed.cwd, seed.name, err)
		}
	}
	handled, err = runMCPCLI([]string{"mcp", "remove", "--scope=user", "--name=-demo"}, "test", io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("remove handled=%v err=%v", handled, err)
	}
	cleaned, err := store.list(cwd)
	if err != nil || len(cleaned) != 1 || !cleaned["keep"] {
		t.Fatalf("current cwd preference after remove = %#v, err %v; want keep only", cleaned, err)
	}
	otherNames, err := store.list(other)
	if err != nil || len(otherNames) != 1 || !otherNames["-demo"] {
		t.Fatalf("other cwd preference after remove = %#v, err %v; want -demo", otherNames, err)
	}
	cfg, err = mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 0 {
		t.Fatalf("servers after remove = %+v", cfg.Servers)
	}
	const endpoint = "https://example.test/mcp"
	handled, err = runMCPCLI([]string{"mcp", "add", "--scope=user", "--transport=http", "--name=-http", endpoint}, "test", io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("HTTP add handled=%v err=%v", handled, err)
	}
	cfg, err = mcp.LoadConfig(path, "", false)
	if err != nil || len(cfg.Servers) != 1 || cfg.Servers[0].Name != "-http" || cfg.Servers[0].URL != endpoint {
		t.Fatalf("saved HTTP config = %+v, err = %v", cfg, err)
	}

	handled, err = runMCPCLI([]string{"mcp", "add", "--scope=user", "--transport=stdio", "--name=-cleanfail", "--", "/fixture/server"}, "test", io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("cleanup fixture add handled=%v err=%v", handled, err)
	}
	if err := store.set(cwd, "-cleanfail", true); err != nil {
		t.Fatal(err)
	}
	preferencePath := filepath.Join(agentDir, "mcp-disabled.json")
	before, err := os.ReadFile(preferencePath)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := preferencePath + ".lock"
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	handled, err = runMCPCLI([]string{"mcp", "remove", "--scope=user", "--name=-cleanfail"}, "test", &stdout, &stderr)
	if !handled || err != nil {
		t.Fatalf("remove with cleanup failure handled=%v err=%v", handled, err)
	}
	if !strings.Contains(stdout.String(), "Removed MCP server -cleanfail") {
		t.Fatalf("remove output = %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), mcpPreferenceCleanupWarn) {
		t.Fatalf("cleanup warning = %q, want %q", stderr.String(), mcpPreferenceCleanupWarn)
	}
	after, err := os.ReadFile(preferencePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("failed cleanup rewrote preference: got %q, want %q", after, before)
	}
	stillSet, err := store.list(cwd)
	if err != nil || !stillSet["-cleanfail"] {
		t.Fatalf("failed cleanup cleared preference: %#v, %v", stillSet, err)
	}
	cfg, err = mcp.LoadConfig(path, "", false)
	if err != nil || len(cfg.Servers) != 1 || cfg.Servers[0].Name != "-http" {
		t.Fatalf("config after failed cleanup remove = %+v, %v", cfg.Servers, err)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}

	handled, err = runMCPCLI([]string{"mcp", "add", "--scope=user", "--transport=stdio", "opaque", "--", "fixture", "--", ""}, "test", io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("opaque tail add handled=%v err=%v", handled, err)
	}
	cfg, err = mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	opaqueSaved := false
	for _, server := range cfg.Servers {
		if server.Name != "opaque" {
			continue
		}
		opaqueSaved = true
		if server.Command != "fixture" || !slices.Equal(server.Args, []string{"--", ""}) {
			t.Fatalf("opaque child arguments = %q, %q; want fixture, [--, empty]", server.Command, server.Args)
		}
	}
	if !opaqueSaved {
		t.Fatalf("opaque server not saved: %+v", cfg.Servers)
	}
}

func TestMCPManagementCLIRejectsBadSyntax(t *testing.T) {
	const privateArgument = "fixture-private-value"
	cwd := t.TempDir()
	t.Chdir(cwd)
	agentDir := filepath.Join(t.TempDir(), "agent")
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	for _, args := range [][]string{
		{"mcp", "add", "--scope", "user", "--transport", "stdio", "demo"},
		{"mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--no-mcp"},
		{"mcp", "remove", "--scope", "user", "demo", "--no-mcp"},
		{"mcp", "remove", "--scope", "user", "demo", "--headers=" + privateArgument},
		{"mcp", "remove", "--scope", "user", "demo", "--transport="},
		{"mcp", "remove", "--scope", "user", "--name=demo", "other"},
		{"mcp", "add", "--scope=", "--scope=user", "--transport", "stdio", "demo", "--", "fixture"},
		{"mcp", "add", "-scope", "user", "--transport", "stdio", "demo", "--", "fixture"},
		{"mcp", "remove", "-name=demo"},
		{"mcp", "remove", "--scope", "user", "--name=demo", "--name=" + privateArgument},
		{"mcp", "add", "--scope", "project", "--transport", "http", "demo", "https://example.test/mcp", "--"},
		{"mcp", "remove", "--scope", "user", "demo", "--"},
		{"mcp", "add", "--scope", "project", "--transport", "stdio", "--=" + privateArgument},
		{"mcp", "add", "--scope", "user", "--transport", "stdio", "---" + privateArgument},
	} {
		handled, err := runMCPCLI(args, "test", io.Discard, io.Discard)
		if !handled || err == nil || !strings.Contains(err.Error(), mcpManagementUsage) {
			t.Errorf("args %q: handled=%v err=%v, want usage error", args, handled, err)
		}
		if err != nil && strings.Contains(err.Error(), privateArgument) {
			t.Error("usage error exposed an unrecognized option's value")
		}
		if _, err := os.Stat(agentDir); !os.IsNotExist(err) {
			t.Errorf("args %q: invalid invocation touched the agent directory: %v", args, err)
		}
		if _, err := os.Stat(filepath.Join(cwd, ".pi")); !os.IsNotExist(err) {
			t.Errorf("args %q: invalid invocation touched the project config directory: %v", args, err)
		}
	}
}

func TestMCPRemovalConfirmationRechecksSizeAfterResize(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out := &notifyingBuffer{notify: make(chan struct{}, 1)}
	console := terminal.NewConsole(inR, out)
	var width atomic.Int32
	width.Store(100)
	console.SizeFunc = func() (int, int) { return int(width.Load()), 24 }
	t.Cleanup(func() {
		_ = inW.Close()
		console.Close()
		_ = inR.Close()
	})
	r := &runtime{lifecycle: &terminalLifecycle{console: console, signals: make(chan os.Signal, 1)}}
	type result struct {
		confirmed bool
		notice    string
		err       error
	}
	done := make(chan result, 1)
	go func() {
		confirmed, notice, err := r.confirmMCPRemoval("user", "target")
		done <- result{confirmed: confirmed, notice: notice, err: err}
	}()
	waitAppOutput(t, out, "Remove target?")
	width.Store(20)
	if _, err := inW.Write([]byte("\x1b[A\r")); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case got := <-done:
		if got.err != nil || got.confirmed || got.notice != mcpRemovalTooSmallNotice {
			t.Fatalf("resized confirmation = %+v, want refusal with %q", got, mcpRemovalTooSmallNotice)
		}
	case <-timer.C:
		t.Fatal("confirmation did not settle after resize and Enter")
	}
}

func TestMCPRemovalPickerShowsTheSelectedServer(t *testing.T) {
	r := testRuntime(t)
	path := filepath.Join(r.agentDir, "mcp.json")
	// More entries than the fixed-height console can display. Disable the
	// fixtures so the test needs no servers or network activity.
	const entries = 32
	servers := make(map[string]any, entries)
	for i := range entries {
		servers[fmt.Sprintf("demo-%02d", i)] = map[string]any{"command": "fixture", "enabled": false}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, path, string(data))
	r.startMCP()
	t.Cleanup(func() { r.waitMCP(5 * time.Second) })
	_, out, send, finish := startBumpREPL(t, r)
	send("/mcp remove\r")
	waitAppOutput(t, out, "MCP configuration scope")
	send("\r")
	waitAppOutput(t, out, "Remove MCP server from user scope")
	send(strings.Repeat("\x1b[6~", 7)) // Page Down, clamped at the last entry.
	waitAppOutput(t, out, "demo-31")
	send("\r")
	waitAppOutput(t, out, "Remove demo-31?")
	send("\x1b[A\r")
	waitAppOutput(t, out, "Saved. MCP live configuration is updating")
	names, err := mcp.ConfigServerNames(path)
	if err != nil || len(names) != entries-1 || slices.Contains(names, "demo-31") {
		t.Fatalf("remove after navigating the clipped list: names=%v err=%v", names, err)
	}
	send("/quit\r")
	finish()
}
