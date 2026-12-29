//go:build acceptance && unix

package app

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpManagementFixtureArgument = "literal server argument"

// TestMCPManagementStdioFixture is also the real child process used by the
// built-binary management acceptance tests. It needs no inherited environment.
func TestMCPManagementStdioFixture(t *testing.T) {
	args := flag.Args()
	if len(args) != 1 && len(args) != 2 {
		return
	}
	if len(args) == 1 && args[0] != mcpManagementFixtureArgument && args[0] != "user server" {
		return
	}
	if len(args) == 2 && (args[0] != "project server" || args[1] == "") {
		return
	}
	if len(args) == 2 {
		if err := os.WriteFile(args[1], []byte("started"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "management-fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "echo", Description: "Return the literal fixture arguments", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "MCP_MANAGEMENT_FIXTURE|" + strings.Join(args, " ")}}}, nil
	})
	if err := server.Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		t.Fatal(err)
	}
}

type mcpManagementRequest struct {
	declared bool
	result   string
}

type mcpManagementProvider struct {
	mu          sync.Mutex
	requests    chan mcpManagementRequest
	pendingCall string
	nextCall    int
}

func newMCPManagementProvider() *mcpManagementProvider {
	return &mcpManagementProvider{requests: make(chan mcpManagementRequest, 128)}
}

func (p *mcpManagementProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	declared := false
	if tools, ok := body["tools"].([]any); ok {
		for _, raw := range tools {
			tool, _ := raw.(map[string]any)
			if tool["name"] == "mcp__demo__echo" {
				declared = true
			}
		}
	}
	p.mu.Lock()
	resultText := ""
	if p.pendingCall != "" {
		if messages, ok := body["messages"].([]any); ok {
			for _, raw := range messages {
				message, _ := raw.(map[string]any)
				if message["role"] != "user" {
					continue
				}
				content, _ := message["content"].([]any)
				for _, rawBlock := range content {
					block, _ := rawBlock.(map[string]any)
					if block["type"] == "tool_result" && block["tool_use_id"] == p.pendingCall {
						resultText = blockText(block["content"])
					}
				}
			}
		}
	}
	p.requests <- mcpManagementRequest{declared: declared, result: resultText}
	if resultText != "" {
		p.pendingCall = ""
		p.mu.Unlock()
		writeRPCProviderText(w, "MCP_MANAGEMENT_TURN_DONE")
		return
	}
	if declared {
		p.nextCall++
		callID := fmt.Sprintf("management-call-%d", p.nextCall)
		p.pendingCall = callID
		p.mu.Unlock()
		writeRPCProviderTool(w, callID, "mcp__demo__echo", map[string]any{"text": "hello"})
		return
	}
	p.mu.Unlock()
	writeRPCProviderText(w, "MCP_MANAGEMENT_TURN_DONE")
}

func TestActualAppMCPManagementStdio(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	agentDir := filepath.Join(base, "agent")
	work := filepath.Join(base, "work")
	tmp := filepath.Join(base, "tmp")
	for _, dir := range []string{home, agentDir, work, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	provider := newMCPManagementProvider()
	providerServer := httptest.NewServer(provider)
	t.Cleanup(providerServer.Close)
	writeMCPManagementProfile(t, agentDir, providerServer.URL)
	fixture, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	cliEnv := managementTestEnv(home, agentDir, tmp)
	add := exec.Command(*reviewBinary, "mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--", fixture,
		"-test.run=^TestMCPManagementStdioFixture$", "--", mcpManagementFixtureArgument)
	add.Dir, add.Env = work, cliEnv
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("CLI add failed: %v: %s", err, output)
	}
	configPath := filepath.Join(agentDir, "mcp.json")
	if data, err := os.ReadFile(configPath); err != nil || !strings.Contains(string(data), `"demo"`) {
		t.Fatalf("CLI add did not save demo: %v", err)
	}
	appArgs := []string{"--deny-project", "--no-context-files", "--no-skills", "--no-themes", "--no-session"}
	q := startManagementPTY(t, home, work, agentDir, tmp, appArgs...)
	q.prompt()
	managementTurn(t, q, provider.requests, true)
	q.write("/mcp status\r")
	q.waitScreenMatch("live MCP status", func(screen string) bool {
		return strings.Contains(strings.Join(strings.Fields(screen), " "), "user demo stdio ready")
	})
	panelRemoveMCP(t, q, "user", "demo")
	q.write("/mcp status\r")
	q.waitScreen("mcp: no servers configured")
	managementTurn(t, q, provider.requests, false)
	panelAddStdioMCP(t, q, "user", "demo", fixture, []string{"-test.run=^TestMCPManagementStdioFixture$", "--", mcpManagementFixtureArgument}, "Saved. MCP live configuration is updating")
	managementTurn(t, q, provider.requests, true)
	q.write("/quit\r")
	q.finish()
	remove := exec.Command(*reviewBinary, "mcp", "remove", "--scope", "user", "demo")
	remove.Dir, remove.Env = work, cliEnv
	if output, err := remove.CombinedOutput(); err != nil {
		t.Fatalf("CLI remove failed: %v: %s", err, output)
	}
	q = startManagementPTY(t, home, work, agentDir, tmp, appArgs...)
	q.prompt()
	managementTurn(t, q, provider.requests, false)
	q.write("/quit\r")
	q.finish()
}

func TestActualAppMCPProjectManagementTrust(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	agentDir := filepath.Join(base, "agent")
	work := filepath.Join(base, "work")
	cliWork := filepath.Join(base, "cli-project")
	tmp := filepath.Join(base, "tmp")
	for _, dir := range []string{home, agentDir, work, cliWork, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	provider := newMCPManagementProvider()
	providerServer := httptest.NewServer(provider)
	t.Cleanup(providerServer.Close)
	writeMCPManagementProfile(t, agentDir, providerServer.URL)
	fixture, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	cliEnv := managementTestEnv(home, agentDir, tmp)
	userAdd := exec.Command(*reviewBinary, "mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--", fixture,
		"-test.run=^TestMCPManagementStdioFixture$", "--", "user server")
	userAdd.Dir, userAdd.Env = work, cliEnv
	if output, err := userAdd.CombinedOutput(); err != nil {
		t.Fatalf("user CLI add failed: %v: %s", err, output)
	}
	marker := filepath.Join(base, "project-server-started")
	markerArgument := filepath.ToSlash(marker)
	appArgs := []string{"--no-context-files", "--no-skills", "--no-themes", "--no-session"}
	q := startManagementPTY(t, home, work, agentDir, tmp, appArgs...)
	prepareUntrustedMCPProjectSession(t, q)
	panelAddStdioMCP(t, q, "project", "demo", fixture, []string{"-test.run=^TestMCPManagementStdioFixture$", "--", "project server", markerArgument}, "Saved, not activated")
	if _, err := os.Stat(filepath.Join(agentDir, "trust.json")); !os.IsNotExist(err) {
		t.Fatalf("project edit created a trust record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, ".pi", "mcp.json")); err != nil {
		t.Fatalf("project MCP file was not saved: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("untrusted project server launched: %v", err)
	}
	q.write("/reload\r")
	q.waitScreen("Reloaded themes, display settings")
	managementTurnExpect(t, q, provider.requests, true, "MCP_MANAGEMENT_FIXTURE|user server")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("/reload launched untrusted project server: %v", err)
	}
	q.write("/quit\r")
	q.finish()
	trustedArgs := append(append([]string(nil), appArgs...), "--allow-project")
	q = startManagementPTY(t, home, work, agentDir, tmp, trustedArgs...)
	q.prompt()
	managementTurnExpect(t, q, provider.requests, true, "MCP_MANAGEMENT_FIXTURE|project server")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("explicitly allowed project server did not launch: %v", err)
	}
	panelAddStdioMCP(t, q, "project", "demo", fixture, []string{"-test.run=^TestMCPManagementStdioFixture$", "--", "project server", markerArgument}, "MCP config edit failed (exists)")
	managementTurnExpect(t, q, provider.requests, true, "MCP_MANAGEMENT_FIXTURE|project server")
	panelRemoveMCP(t, q, "project", "demo")
	managementTurnExpect(t, q, provider.requests, true, "MCP_MANAGEMENT_FIXTURE|user server")
	q.write("/quit\r")
	q.finish()
	projectAdd := exec.Command(*reviewBinary, "mcp", "add", "--scope", "project", "--transport", "http", "cli-only", "https://example.invalid/mcp")
	projectAdd.Dir, projectAdd.Env = cliWork, cliEnv
	if output, err := projectAdd.CombinedOutput(); err != nil {
		t.Fatalf("project CLI add failed: %v: %s", err, output)
	}
	if data, err := os.ReadFile(filepath.Join(cliWork, ".pi", "mcp.json")); err != nil || !strings.Contains(string(data), `"cli-only"`) {
		t.Fatalf("CLI did not edit selected project cwd: %v", err)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "trust.json")); !os.IsNotExist(err) {
		t.Fatalf("CLI project edit changed trust: %v", err)
	}
}

func TestActualAppMCPManagementHTTP(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	agentDir := filepath.Join(base, "agent")
	work := filepath.Join(base, "work")
	tmp := filepath.Join(base, "tmp")
	for _, dir := range []string{home, agentDir, work, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "management-http-fixture", Version: "1"}, nil)
	mcpServer.AddTool(&sdk.Tool{Name: "echo", Description: "Return an HTTP fixture result", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "MCP_MANAGEMENT_HTTP|hello"}}}, nil
	})
	httpServer := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, nil))
	t.Cleanup(httpServer.Close)

	provider := newMCPManagementProvider()
	providerServer := httptest.NewServer(provider)
	t.Cleanup(providerServer.Close)
	writeMCPManagementProfile(t, agentDir, providerServer.URL)
	cliEnv := managementTestEnv(home, agentDir, tmp)
	add := exec.Command(*reviewBinary, "mcp", "add", "--scope", "user", "--transport", "http", "demo", httpServer.URL)
	add.Dir, add.Env = work, cliEnv
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("CLI HTTP add failed: %v: %s", err, output)
	}

	q := startManagementPTY(t, home, work, agentDir, tmp, "--deny-project", "--no-context-files", "--no-skills", "--no-themes", "--no-session")
	q.prompt()
	managementTurnExpect(t, q, provider.requests, true, "MCP_MANAGEMENT_HTTP|hello")
	panelRemoveMCP(t, q, "user", "demo")
	managementTurn(t, q, provider.requests, false)
	panelAddHTTPMCP(t, q, "user", "demo", httpServer.URL, "Saved. MCP live configuration is updating")
	managementTurnExpect(t, q, provider.requests, true, "MCP_MANAGEMENT_HTTP|hello")
	q.write("/quit\r")
	q.finish()

	remove := exec.Command(*reviewBinary, "mcp", "remove", "--scope", "user", "demo")
	remove.Dir, remove.Env = work, cliEnv
	if output, err := remove.CombinedOutput(); err != nil {
		t.Fatalf("CLI HTTP remove failed: %v: %s", err, output)
	}
	q = startManagementPTY(t, home, work, agentDir, tmp, "--deny-project", "--no-context-files", "--no-skills", "--no-themes", "--no-session")
	q.prompt()
	managementTurn(t, q, provider.requests, false)
	q.write("/quit\r")
	q.finish()
}

func TestActualAppMCPManagementRemovalOnReloadError(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home, agentDir, work, tmp := filepath.Join(base, "home"), filepath.Join(base, "agent"), filepath.Join(base, "work"), filepath.Join(base, "tmp")
	for _, dir := range []string{home, agentDir, filepath.Join(work, ".pi"), tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	provider := newMCPManagementProvider()
	providerServer := httptest.NewServer(provider)
	t.Cleanup(providerServer.Close)
	writeMCPManagementProfile(t, agentDir, providerServer.URL)
	fixture, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	add := exec.Command(*reviewBinary, "mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--", fixture,
		"-test.run=^TestMCPManagementStdioFixture$", "--", mcpManagementFixtureArgument)
	add.Dir, add.Env = work, managementTestEnv(home, agentDir, tmp)
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("CLI add failed: %v: %s", err, output)
	}
	projectConfig := filepath.Join(work, ".pi", "mcp.json")
	writeAppFile(t, projectConfig, `{"mcpServers":{}}`)
	q := startManagementPTY(t, home, work, agentDir, tmp, "--allow-project", "--no-context-files", "--no-skills", "--no-themes", "--no-session")
	q.prompt()
	managementTurn(t, q, provider.requests, true)
	writeAppFile(t, projectConfig, `{"mcpServers":`)
	panelRemoveMCP(t, q, "user", "demo")
	managementTurn(t, q, provider.requests, false)

	// Status is a query, not a notification. Observe successive queries until
	// the worker settles; do not assume it ran before the save notice.
	watchdog := time.NewTimer(8 * time.Second)
	defer watchdog.Stop()
	for !strings.Contains(q.screen.Text(), "mcp: reload error (json)") {
		select {
		case <-watchdog.C:
			t.Fatalf("expected MCP reload diagnostic: %s", q.screen.Text())
		default:
		}
		q.write("/mcp status\r")
		q.wait("Use /mcp add to add a server")
		q.prompt()
	}
	q.write("/quit\r")
	q.finish()
}

func writeMCPManagementProfile(t *testing.T, agentDir, providerURL string) {
	t.Helper()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","compaction":{"enabled":false}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"`+providerURL+`/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":100000}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-management-key"}}`)
}

func managementTestEnv(home, agentDir, tmp string) []string {
	return append(appTestEnv(home, agentDir), "PSI_CODING_AGENT_DIR="+agentDir, "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp)
}

func startManagementPTY(t *testing.T, home, work, agentDir, tmp string, args ...string) *reviewPTY {
	t.Helper()
	extraEnv := []string{"PSI_CODING_AGENT_DIR=" + agentDir, "TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp}
	return startReviewProcessEnv(t, home, work, agentDir, *reviewBinary, "", extraEnv, args...)
}

func prepareUntrustedMCPProjectSession(t *testing.T, q *reviewPTY) {
	t.Helper()
	watchdog := time.NewTimer(8 * time.Second)
	defer watchdog.Stop()
	for {
		text := q.screen.Text()
		if strings.Contains(text, "Trust project folder?") {
			q.write("\x1b[B\x1b[B\x1b[B\x1b[B\r") // deny this session without writing trust.json
			q.wait("esc interrupt")
			q.prompt()
			return
		}
		if semanticEditorReady(q.screen) {
			q.prompt()
			return
		}
		select {
		case chunk, ok := <-q.chunks:
			if !ok {
				t.Fatalf("app exited before the untrusted editor became ready: %q", q.raw.String())
			}
			q.pending += string(chunk)
			q.raw.Write(chunk)
			q.screen.Feed(chunk)
		case <-watchdog.C:
			t.Fatalf("app did not reach an editor or project-trust choice: %q", q.screen.Text())
		}
	}
}

func panelAddStdioMCP(t *testing.T, q *reviewPTY, scope, name, command string, args []string, wait string) {
	t.Helper()
	q.write("/mcp add\r")
	q.waitScreen("MCP configuration scope")
	if scope == "project" {
		q.write("\x1b[B\r")
	} else {
		q.write("\r")
	}
	q.waitScreen("MCP server name")
	q.write(name + "\r")
	q.waitScreen("MCP transport")
	q.write("\r")
	q.waitScreen("Command (one executable path or name)")
	q.write(command + "\r")
	for _, argument := range args {
		q.waitScreen("Stdio arguments")
		q.write("\x1b[A\r")
		q.waitScreen("One literal argument")
		q.write(argument + "\r")
	}
	q.waitScreen("Stdio arguments")
	q.write("\r")
	q.waitScreen(wait)
}

func panelAddHTTPMCP(t *testing.T, q *reviewPTY, scope, name, url, wait string) {
	t.Helper()
	q.write("/mcp add\r")
	q.waitScreen("MCP configuration scope")
	if scope == "project" {
		q.write("\x1b[B\r")
	} else {
		q.write("\r")
	}
	q.waitScreen("MCP server name")
	q.write(name + "\r")
	q.waitScreen("MCP transport")
	q.write("\x1b[B\r")
	q.waitScreen("Streamable HTTP URL")
	q.write(url + "\r")
	if scope == "user" {
		q.waitScreen("MCP authentication")
		q.write("\r") // None: the fixture does not require OAuth.
	}
	// The previous removal's save notice can still be visible on screen.
	q.wait(wait)
}

func panelRemoveMCP(t *testing.T, q *reviewPTY, scope, name string) {
	t.Helper()
	q.write("/mcp remove\r")
	q.waitScreen("MCP configuration scope")
	if scope == "project" {
		q.write("\x1b[B\r")
	} else {
		q.write("\r")
	}
	q.waitScreen("Remove MCP server from " + scope + " scope")
	q.write("\r")
	q.waitScreen("Remove " + name + "?")
	q.write("\x1b[A\r")
	q.waitScreen("Saved. MCP live configuration is updating")
}

func managementTurn(t *testing.T, q *reviewPTY, requests <-chan mcpManagementRequest, wantTool bool) {
	want := ""
	if wantTool {
		want = "MCP_MANAGEMENT_FIXTURE|" + mcpManagementFixtureArgument
	}
	managementTurnExpect(t, q, requests, wantTool, want)
}

func managementTurnExpect(t *testing.T, q *reviewPTY, requests <-chan mcpManagementRequest, wantTool bool, wantResult string) {
	t.Helper()
	attempts := 1
	if wantTool {
		attempts = 20 // bounded acceptance-only readiness polling
	}
	watchdog := time.NewTimer(15 * time.Second)
	defer watchdog.Stop()
	for attempt := 0; attempt < attempts; attempt++ {
		q.write("run MCP management check\r")
		var declared bool
		var result string
		for {
			var request mcpManagementRequest
			select {
			case request = <-requests:
			case <-watchdog.C:
				t.Fatal("provider did not complete the MCP management turn")
			}
			if request.result != "" {
				result = request.result
				break
			}
			if request.declared {
				declared = true
			}
			if !request.declared && !declared {
				break
			}
		}
		q.wait("MCP_MANAGEMENT_TURN_DONE")
		q.prompt()
		if declared != wantTool {
			if wantTool {
				continue
			}
			t.Fatalf("provider declaration = %v, want %v", declared, wantTool)
		}
		if wantTool && !strings.Contains(result, wantResult) {
			if attempt+1 < attempts {
				continue
			}
			t.Fatalf("actual tool result = %q, want %q", result, wantResult)
		}
		return
	}
	t.Fatalf("provider did not observe expected declaration/result %q after bounded readiness polling", wantResult)
}
