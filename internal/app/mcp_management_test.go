package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/terminal"
)

func TestMCPManagementHelpIsVisible(t *testing.T) {
	help := helpText("test")
	for _, want := range []string{
		"psi mcp or psi mcp list", "Servers disabled for this project are not checked", "Use --name=<name>",
		"psi mcp add --scope user|project --transport stdio", "psi mcp add --scope user|project --transport http",
		"psi mcp remove --scope user|project", "psi mcp add --scope user --transport http --oauth",
		"psi mcp login <name>", "psi mcp logout <name>", "/mcp login <name>", "/mcp logout <name>",
		"/mcp opens the server list", "/mcp status", "/mcp add and /mcp remove",
		"/mcp enable|disable <name>", "/mcp reconnect <name|all>", "<agentDir>/mcp-disabled.json", "enabled:false wins as a hard off",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("help text missing %q", want)
		}
	}
}

func TestMCPManagementCLIAddRemove(t *testing.T) {
	agentDir, cwd, other := t.TempDir(), t.TempDir(), t.TempDir()
	t.Chdir(cwd)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	childArgs := []string{"--literal", "two words", "--", ""}
	args := append([]string{"mcp", "add", "--scope", "user", "--transport", "stdio", "--name=-demo", "--", "/fixture/server"}, childArgs...)
	handled, err := runMCPCLI(args, "test", io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("add handled=%v err=%v", handled, err)
	}
	path := filepath.Join(agentDir, "mcp.json")
	cfg, err := mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "-demo" || cfg.Servers[0].Command != "/fixture/server" || !slices.Equal(cfg.Servers[0].Args, childArgs) {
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
}

func TestMCPManagementCLIOAuthFlag(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	t.Chdir(dir)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	handled, err := runMCPCLI([]string{"mcp", "add", "--scope=user", "--transport=http", "--oauth", "demo", "http://127.0.0.1:4321/mcp"}, "test", io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("oauth add handled=%v err=%v", handled, err)
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	if err != nil || !strings.Contains(string(data), `"oauth":{}`) {
		t.Fatalf("saved OAuth config = %s, %v", data, err)
	}
	for _, args := range [][]string{
		{"mcp", "add", "--scope=project", "--transport=http", "--oauth", "demo", "http://127.0.0.1:4321/mcp"},
		{"mcp", "add", "--scope=user", "--transport=stdio", "--oauth", "demo", "--", "fixture"},
		{"mcp", "login", "--oauth", "demo"},
		{"mcp", "logout", "--scope=user", "demo"},
	} {
		handled, err := runMCPCLI(args, "test", io.Discard, io.Discard)
		if !handled || err == nil {
			t.Fatalf("args %q: handled=%t, want an error", args, handled)
		}
	}
}

func TestMCPOAuthCancelSettlesWorker(t *testing.T) {
	for _, tc := range []struct {
		name   string
		keys   string
		result error
	}{
		{name: "saved during cancel", keys: "\x03"},
		{name: "failed during submission", keys: "draft\r\x03", result: errors.New("grant save failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			console := authCommandConsole(t)
			console.Pause()
			keys := tc.keys
			if goruntime.GOOS == "windows" {
				// Ctrl+Z must not pause input on a system without job control.
				keys = "\x1a" + keys
			}
			inputs := make(chan terminal.Input, len(keys))
			for _, key := range []byte(keys) {
				inputs <- terminal.Input{Key: []byte{key}}
			}
			close(inputs)
			console.Inputs = inputs
			login := func(ctx context.Context, _ string, _ mcp.OAuthInteraction) error {
				// A save already in progress can settle after the cancel request.
				<-ctx.Done()
				return tc.result
			}
			var out bytes.Buffer
			lifecycle := &terminalLifecycle{console: console}
			if err := runMCPOAuthConsent("en", lifecycle, "demo", login, &out, (config.MCPOAuthTimeouts{}).WithDefaults()); !errors.Is(err, tc.result) {
				t.Fatalf("sign-in returned %v, want worker result %v", err, tc.result)
			}
			if confirmed := out.String() == "Signed in to MCP server demo.\n"; confirmed != (tc.result == nil) {
				t.Fatalf("sign-in confirmation = %v, worker result = %v", confirmed, tc.result)
			}
		})
	}
}

func TestMCPOAuthStopsWaitingForUnresponsiveWorker(t *testing.T) {
	for _, cancelInput := range []bool{true, false} {
		name := "consent timeout"
		if cancelInput {
			name = "explicit cancellation"
		}
		t.Run(name, func(t *testing.T) {
			console := authCommandConsole(t)
			console.Pause()
			synctest.Test(t, func(t *testing.T) {
				inputs := make(chan terminal.Input, 1)
				if cancelInput {
					inputs <- terminal.Input{Key: []byte("\x03")}
				}
				console.Inputs = inputs
				release := make(chan struct{})
				defer close(release)
				login := func(ctx context.Context, _ string, _ mcp.OAuthInteraction) error {
					<-ctx.Done()
					<-release
					return nil // Do not report success if this result arrives too late.
				}
				timeouts := config.MCPOAuthTimeouts{Consent: 2 * time.Second, Cleanup: 3 * time.Second}
				start := time.Now()
				var out bytes.Buffer
				err := runMCPOAuthConsent("zh", &terminalLifecycle{console: console}, "demo", login, &out, timeouts)
				if !errors.Is(err, errMCPOAuthUnconfirmed) || err.Error() != "MCP 登录未完成清理；结果尚未确认" || out.Len() != 0 {
					t.Fatalf("unresponsive login returned %v, confirmation = %t", err, out.Len() != 0)
				}
				want := timeouts.Cleanup
				if !cancelInput {
					want += timeouts.Consent
				}
				if elapsed := time.Since(start); elapsed != want {
					t.Fatalf("synthetic elapsed time = %v, want %v", elapsed, want)
				}
			})
		})
	}
}

func TestMCPManagementCLILogoutWithoutGrant(t *testing.T) {
	agentDir := filepath.Join(t.TempDir(), "agent")
	t.Chdir(t.TempDir())
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	writeAppFile(t, filepath.Join(agentDir, "mcp.json"), `{"mcpServers":{"demo":{"url":"https://example.test/mcp","oauth":{}}}}`)

	var out bytes.Buffer
	handled, err := runMCPCLI([]string{"mcp", "logout", "demo"}, "test", &out, io.Discard)
	if !handled || err != nil {
		t.Fatalf("logout handled=%v err=%v", handled, err)
	}
	if want := "MCP server demo is already signed out.\n"; out.String() != want {
		t.Fatalf("logout output = %q, want %q", out.String(), want)
	}
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh"}`)
	out.Reset()
	handled, err = runMCPCLI([]string{"mcp", "logout", "demo"}, "test", &out, io.Discard)
	if !handled || err != nil || out.String() != "MCP 服务器 demo 已退出登录。\n" {
		t.Fatalf("Chinese logout handled=%v err=%v output=%q", handled, err, out.String())
	}
	if _, err := os.Stat(filepath.Join(agentDir, "mcp-auth.json")); !os.IsNotExist(err) {
		t.Fatalf("logout must not create a missing grant store: %v", err)
	}
}

func TestMCPOAuthSlashLogoutRoutesWithoutConsole(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "agent")
	input := newUserMCPInput(t.TempDir(), profile, config.Settings{})
	writeAppFile(t, input.UserPath, `{"mcpServers":{"demo":{"url":"https://example.test/mcp","enabled":false,"oauth":{}}}}`)
	manager := mcp.NewManager(mcp.Options{Input: input})
	t.Cleanup(manager.Stop)
	if err := manager.PrepareLogout("demo"); err != nil {
		t.Fatal(err)
	}

	r := &runtime{mcpAccount: &mcpAccount{current: manager}}
	var out bytes.Buffer
	quit, err := r.handleMCPCommand("logout demo", &out)
	if err != nil || quit || out.String() != "MCP server demo is already signed out.\n" {
		t.Fatalf("/mcp logout: quit=%v, err=%v, output=%q", quit, err, out.String())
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
		{"mcp", "remove", "--scope", "user", "--name", "--no-mcp"},
		{"mcp", "remove", "--scope", "user", "demo", "--headers=" + privateArgument},
		{"mcp", "remove", "--scope", "user", "demo", "--transport="},
		{"mcp", "remove", "--scope", "user", "--name=demo", "other"},
		{"mcp", "add", "--scope=user", "--transport=stdio", "--name=", "demo", "--", "fixture"},
		{"mcp", "add", "--scope=user", "--transport=stdio", "-name=demo", "--", "fixture"},
		{"mcp", "add", "--scope=user", "--transport=stdio", "--name=demo", "--name=" + privateArgument, "--", "fixture"},
		{"mcp", "add", "--scope", "project", "--transport", "http", "demo", "https://example.test/mcp", "--"},
		{"mcp", "remove", "--scope", "user", "demo", "--"},
		{"mcp", "add", "--scope=project", "--transport=stdio", "demo", "--=" + privateArgument, "--", "fixture"},
		{"mcp", "remove", "--scope=user", ""},
		{"mcp", "add", "--scope=user", "--transport=stdio", "", "--", "fixture"},
		{"mcp", "add", "--scope=user", "--transport=stdio", "demo", "--", "", privateArgument},
		{"mcp", "add", "--scope=project", "--transport=http", "demo", ""},
	} {
		handled, err := runMCPCLI(args, "test", io.Discard, io.Discard)
		if !handled || err == nil || !strings.Contains(err.Error(), mcpManagementUsage) {
			t.Errorf("args %q: handled=%v err=%v, want usage error", args, handled, err)
		}
		if err != nil && strings.Contains(err.Error(), privateArgument) {
			t.Error("usage error exposed a supplied value")
		}
		if _, err := os.Stat(agentDir); !os.IsNotExist(err) {
			t.Fatalf("args %q: invalid invocation touched the agent directory: %v", args, err)
		}
		if _, err := os.Stat(filepath.Join(cwd, ".pi")); !os.IsNotExist(err) {
			t.Fatalf("args %q: invalid invocation touched the project config directory: %v", args, err)
		}
	}
	t.Run("saved Chinese preference", func(t *testing.T) {
		agentDir := filepath.Join(t.TempDir(), "agent")
		t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
		settingsPath := filepath.Join(agentDir, "settings.json")
		configPath := filepath.Join(agentDir, "mcp.json")
		const settings = `{"language":"zh"}`
		const servers = `{"mcpServers":{}}`
		writeAppFile(t, settingsPath, settings)
		writeAppFile(t, configPath, servers)
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"mcp", "remove", "--scope=project", "fixture", "--headers=" + privateArgument}, "MCP 管理参数无效"},
			{[]string{"mcp", "add", "--scope=user", "--transport=stdio", "fixture"}, "添加 stdio 服务器需要名称和 -- command [args...]"},
		} {
			var stdout, stderr bytes.Buffer
			handled, err := runMCPCLI(tc.args, "test", &stdout, &stderr)
			if !handled || err == nil || !strings.HasPrefix(err.Error(), tc.want+"\n用法：\n") {
				t.Fatal("expected a fixed Chinese syntax diagnostic and usage")
			}
			if strings.Contains(err.Error(), privateArgument) || stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatal("invalid invocation exposed input or wrote an output stream")
			}
		}
		for path, want := range map[string]string{settingsPath: settings, configPath: servers} {
			if got, err := os.ReadFile(path); err != nil || string(got) != want {
				t.Fatalf("invalid invocation changed %s: %v", filepath.Base(path), err)
			}
		}
		if _, err := os.Stat(filepath.Join(cwd, ".pi")); !os.IsNotExist(err) {
			t.Fatalf("invalid invocation touched the project config directory: %v", err)
		}
	})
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
