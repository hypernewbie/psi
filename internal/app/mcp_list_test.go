package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
)

func mcpListServer() *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "list-fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "echo", Description: "Echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
	})
	return server
}

func TestMCPListStdioFixture(t *testing.T) {
	if os.Getenv("PSI_MCP_LIST_HELPER") != "1" {
		return
	}
	if marker := os.Getenv("PSI_MCP_LIST_MARKER"); marker != "" {
		if err := os.WriteFile(marker, []byte("started"), 0o600); err != nil {
			os.Exit(1)
		}
	}
	if stderr := os.Getenv("PSI_MCP_LIST_STDERR"); stderr != "" {
		fmt.Fprintln(os.Stderr, stderr)
	}
	if err := mcpListServer().Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func mcpListHTTPServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	server := mcpListServer()
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	var requests atomic.Int32
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	return httpServer, &requests
}

func writeMCPListConfig(t *testing.T, path string, servers map[string]any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, path, string(data))
}

// Names alone are ambiguous when the project defines a user server's name.
func requireMCPHealthRow(t *testing.T, output, scope, name, transport, state string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[0] == scope && fields[1] == name && fields[2] == transport && fields[3] == state {
			return line
		}
	}
	t.Fatalf("want %s %s %s %s in listing:\n%s", scope, name, transport, state, output)
	return ""
}

func startSettledMCP(t *testing.T, r *runtime) {
	t.Helper()
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.mcpAccount.wg.Wait()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if snapshot, ok := r.mcpManager().WaitSettled(ctx); !ok {
		t.Fatalf("manager did not settle: %+v", snapshot)
	}
}

func mcpCommandOutput(t *testing.T, r *runtime) string {
	t.Helper()
	var out bytes.Buffer
	if _, err := r.handleMCPCommand("", &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestMCPListCLIReportsHealthWithoutValues(t *testing.T) {
	r := testRuntime(t)
	r.projectTrust = approvedProject(t, r.store.Cwd())
	httpServer, requests := mcpListHTTPServer(t)
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "stderr-server-started")
	writeMCPListConfig(t, r.mcpInput().UserPath, map[string]any{
		"healthy": map[string]any{
			"url":     httpServer.URL + "?token=url-sentinel",
			"headers": map[string]string{"X-Token": "header-sentinel"},
		},
		"broken": map[string]any{
			"command": filepath.Join(t.TempDir(), "command-sentinel"),
			"args":    []string{"argument-sentinel"},
			"env":     map[string]string{"TOKEN": "environment-sentinel"},
		},
		"off": map[string]any{"command": "disabled-sentinel", "enabled": false},
		"stderr": map[string]any{
			"command": fixture,
			"args":    []string{"-test.run=^TestMCPListStdioFixture$"},
			"env":     map[string]string{"PSI_MCP_LIST_HELPER": "1", "PSI_MCP_LIST_MARKER": marker, "PSI_MCP_LIST_STDERR": "stderr-sentinel"},
		},
		"invalid-name-sentinel!": map[string]any{"command": "fixture"},
		"bad-field":              map[string]any{"command": "fixture", "exposure": "field-sentinel"},
	})
	var cli bytes.Buffer
	if err := runMCPListCLI(r.store.Cwd(), r.agentDir, "test", &cli); err != nil {
		t.Fatalf("CLI listing failed: %v\n%s", err, cli.String())
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started" || requests.Load() == 0 {
		t.Fatalf("expected both stdio and HTTP probes: marker=%q err=%v requests=%d", data, err, requests.Load())
	}
	startSettledMCP(t, r)
	for _, output := range []string{cli.String(), mcpCommandOutput(t, r)} {
		healthy := requireMCPHealthRow(t, output, "user", "healthy", "http", "ready")
		requireMCPHealthRow(t, output, "user", "broken", "stdio", "failed")
		requireMCPHealthRow(t, output, "user", "off", "stdio", "disabled")
		requireMCPHealthRow(t, output, "user", "stderr", "stdio", "ready")
		if !strings.Contains(healthy, "1 discovered, 1 exposed") || strings.Contains(output, "sentinel") {
			t.Fatalf("expected counts and a safe diagnostic without config values or stderr:\n%s", output)
		}
	}
	if !strings.Contains(cli.String(), "configuration contains invalid entries") {
		t.Fatalf("CLI listing omitted the invalid-entry warning: %q", cli.String())
	}
}

func TestMCPListCLIHonorsProjectDisable(t *testing.T) {
	cwd, agentDir := t.TempDir(), t.TempDir()
	server, requests := mcpListHTTPServer(t)
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"demo": map[string]any{"url": server.URL},
	})
	if err := newMCPDisabledStore(agentDir).set(cwd, "demo", true); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatal(err)
	}
	requireMCPHealthRow(t, out.String(), "user", "demo", "http", "disabled")
	if requests.Load() != 0 || !strings.Contains(out.String(), "disabled for this project") {
		t.Fatalf("health check ignored the project disable: requests=%d, output=%q", requests.Load(), out.String())
	}
}

func trustMCPProject(t *testing.T, cwd, agentDir string) {
	t.Helper()
	trusted := true
	if err := newProjectTrustStore(agentDir).snapshotForTest(t).setMany([]projectTrustUpdate{{path: canonicalTrustPath(cwd), decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
}

func TestMCPListCLIShowsUntrustedProjectWithoutStartingIt(t *testing.T) {
	cwd, agentDir := t.TempDir(), t.TempDir()
	httpServer, requests := mcpListHTTPServer(t)
	writeMCPListConfig(t, filepath.Join(cwd, ".pi", "mcp.json"), map[string]any{
		"demo": map[string]any{"url": httpServer.URL},
	})
	var out bytes.Buffer
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatal(err)
	}
	requireMCPHealthRow(t, out.String(), "project", "demo", "http", "untrusted")
	if requests.Load() != 0 {
		t.Fatal("contacted an untrusted server")
	}
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh"}`)
	writeAppFile(t, filepath.Join(cwd, ".pi", "settings.json"), `{"language":"en"}`)
	out.Reset()
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatal(err)
	}
	line := requireMCPHealthRow(t, out.String(), "project", "demo", "http", "untrusted")
	if !strings.Contains(line, "（未检查）") || !strings.Contains(out.String(), "mcp：正在检查服务器状态") || requests.Load() != 0 {
		t.Fatalf("saved language changed the health check boundary or was ignored: %q", out.String())
	}
	trustMCPProject(t, cwd, agentDir)
	out.Reset()
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatal(err)
	}
	requireMCPHealthRow(t, out.String(), "project", "demo", "http", "ready")
	if requests.Load() == 0 {
		t.Fatal("trusted project server was not checked")
	}
}

func TestMCPListCLIConfigReadErrorsAreNotEmptySuccess(t *testing.T) {
	cwd, agentDir := t.TempDir(), t.TempDir()
	path := filepath.Join(agentDir, "mcp.json")
	writeAppFile(t, path, "{")
	var out bytes.Buffer
	err := runMCPListCLI(cwd, agentDir, "test", &out)
	if err == nil || !strings.Contains(err.Error(), "configuration error (json)") || strings.Contains(out.String(), "no servers configured") {
		t.Fatalf("malformed config: %v, %q", err, out.String())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err == nil || strings.Contains(out.String(), "no servers configured") {
		t.Fatalf("unreadable config: %v, %q", err, out.String())
	}
}

func TestMCPListCLIContextCancellationWaitsForServerCleanup(t *testing.T) {
	cwd, agentDir := t.TempDir(), t.TempDir()
	entered := make(chan struct{})
	finished := make(chan struct{})
	release := make(chan struct{})
	var first atomic.Bool
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// HTTP/1 notices a disconnected peer only after reading the request body.
		if _, err := io.Copy(io.Discard, r.Body); err != nil || !first.CompareAndSwap(false, true) {
			return
		}
		close(entered)
		select {
		case <-r.Context().Done():
			close(finished)
		case <-release:
		}
	}))
	defer httpServer.Close()
	defer close(release)
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"stalled": map[string]any{"url": httpServer.URL, "timeout": 60},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runMCPListCLIContext(ctx, cwd, agentDir, "test", &out) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("health check did not reach the HTTP handler")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("cancelled check error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("health check did not return after manager shutdown")
	}
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("HTTP handler did not complete after cancellation")
	}
	if strings.Contains(out.String(), "no servers configured") || !strings.Contains(out.String(), "health check incomplete") {
		t.Fatalf("cancelled check output = %q", out.String())
	}
}

func TestRunMCPCLIDispatch(t *testing.T) {
	t.Chdir(t.TempDir())
	agentDir := t.TempDir()
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	writeAppFile(t, filepath.Join(agentDir, "mcp.json"), `{"mcpServers":{}}`)
	for _, args := range [][]string{{"mcp"}, {"mcp", "list"}} {
		var out bytes.Buffer
		handled, err := runMCPCLI(args, "test", &out, io.Discard)
		if !handled || err != nil || !strings.Contains(out.String(), "no servers configured") {
			t.Fatalf("%q: handled=%v err=%v output=%q", args, handled, err, out.String())
		}
	}
	for _, args := range [][]string{nil, {"prompt"}, {"--", "mcp", "add"}, {"mcp", "--help"}, {"mcp", "unknown"}, {"mcp", "list", "extra"}} {
		if handled, err := runMCPCLI(args, "test", io.Discard, io.Discard); handled || err != nil {
			t.Errorf("%q changed base dispatch: handled=%v err=%v", args, handled, err)
		}
	}
}

func TestMCPListCLIAbortedBeforeStartup(t *testing.T) {
	server, requests := mcpListHTTPServer(t)
	cwd, agentDir := t.TempDir(), t.TempDir()
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"demo": map[string]any{"url": server.URL},
	})
	reader, writer := io.Pipe()
	reader.Close()
	defer writer.Close()
	if err := runMCPListCLIContext(t.Context(), cwd, agentDir, "test", writer); err != io.ErrClosedPipe || requests.Load() != 0 {
		t.Fatalf("closed output: err=%v, requests=%d", err, requests.Load())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	err := runMCPListCLIContext(ctx, cwd, agentDir, "test", &out)
	if err == nil || requests.Load() != 0 || strings.Contains(out.String(), "checking server health") {
		t.Fatalf("cancelled check started: %v, %d requests, %q", err, requests.Load(), out.String())
	}
}

func TestMCPCommandLoadErrorIsNotEmptySuccess(t *testing.T) {
	r := testRuntime(t)
	writeAppFile(t, r.mcpInput().UserPath, "{")
	startSettledMCP(t, r)
	out := mcpCommandOutput(t, r)
	if !strings.Contains(out, "reload error (json)") || strings.Contains(out, "no servers configured") {
		t.Fatalf("incorrect status after load failure: %q", out)
	}
}

func TestMCPCommandListsLoadedEmptySnapshotWithoutRereading(t *testing.T) {
	r := testRuntime(t)
	r.projectTrust = approvedProject(t, r.store.Cwd())
	startSettledMCP(t, r)
	writeAppFile(t, r.mcpInput().UserPath, `{"mcpServers":{"appeared-later":{"command":"fixture"}}}`)
	out := mcpCommandOutput(t, r)
	if !strings.Contains(out, "no servers configured") || strings.Contains(out, "appeared-later") {
		t.Fatalf("loaded empty snapshot was reread: %q", out)
	}
}

func TestReadMCPConfigRowsPreservesUserOnProjectError(t *testing.T) {
	for _, kind := range []string{"malformed", "file symlink", "directory symlink", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			input := newMCPInput(t.TempDir(), t.TempDir(), projectTrustDecision{}, config.Settings{})
			writeAppFile(t, input.UserPath, `{"mcpServers":{"user-demo":{"command":"fixture"}}}`)
			class := "io"
			switch kind {
			case "malformed":
				writeAppFile(t, input.ProjectPath, `{"sentinel":`)
				class = "json"
			case "oversized":
				writeAppFile(t, input.ProjectPath, strings.Repeat(" ", 2<<20))
				class = "limit"
			default:
				outside := t.TempDir()
				writeAppFile(t, filepath.Join(outside, "mcp.json"), `{"mcpServers":{"sentinel":{"command":"fixture"}}}`)
				target, link := outside, filepath.Dir(input.ProjectPath)
				if kind == "file symlink" {
					if err := os.Mkdir(link, 0o700); err != nil {
						t.Fatal(err)
					}
					target, link = filepath.Join(outside, "mcp.json"), input.ProjectPath
				}
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			rows, warnings, err := mcp.DisplayRows(input, &mcp.Snapshot{})
			if err != nil || len(rows) != 1 || rows[0].Name != "user-demo" || len(warnings) != 1 || warnings[0] != "project configuration warning ("+class+")" {
				t.Fatalf("project error: rows=%+v warnings=%q err=%v", rows, warnings, err)
			}
		})
	}
}

func TestMCPCommandDoesNotReadUntrustedReplacement(t *testing.T) {
	r := testRuntime(t)
	input := r.mcpInput()
	writeAppFile(t, input.UserPath, `{"mcpServers":{"same":{"command":"fixture","enabled":false}}}`)
	writeAppFile(t, input.ProjectPath, `{"mcpServers":{"same":{"url":"https://example.invalid/mcp"}}}`)
	startSettledMCP(t, r)
	// Neither changing the saved user file nor adding an untrusted replacement
	// changes the live row. The panel reports only project file presence.
	writeAppFile(t, input.UserPath, "{")
	out := mcpCommandOutput(t, r)
	requireMCPHealthRow(t, out, "user", "same", "stdio", "disabled")
	if strings.Count(out, "same") != 1 || !strings.Contains(out, ".pi/mcp.json is present") {
		t.Fatalf("status showed more than project file presence: %q", out)
	}
}

func TestMCPCommandWaitsForFirstPublication(t *testing.T) {
	r := testRuntime(t)
	input := r.mcpInput()
	manager := mcp.NewManager(mcp.Options{Input: input})
	r.mcpAccount = &mcpAccount{current: manager}
	defer manager.Stop()
	writeAppFile(t, input.UserPath, `{"mcpServers":{"saved-only":{"command":"fixture"}}}`)
	out := mcpCommandOutput(t, r)
	if !strings.Contains(out, "loading configuration") || strings.Contains(out, "saved-only") || strings.Contains(out, "no servers configured") {
		t.Fatalf("initial status read definitions or reported an empty result: %q", out)
	}
}
