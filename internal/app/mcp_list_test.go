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

	"github.com/hypernewbie/psi/internal/mcp"
)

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
		_, _ = fmt.Fprintln(os.Stderr, stderr)
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "list-stdio-fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "echo", Description: "Echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
	})
	if err := server.Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func writeMCPListConfig(t *testing.T, path string, servers map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func findMCPOutputRow(text, name string) string {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && fields[1] == name {
			return line
		}
	}
	return ""
}

func mcpListHTTPServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "list-fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "echo", Description: "Echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	var requests atomic.Int32
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	return httpServer, &requests
}

func TestMCPListCLIReportsHealthWithoutValues(t *testing.T) {
	base := t.TempDir()
	agentDir := filepath.Join(base, "agent")
	cwd := filepath.Join(base, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	httpServer, requests := mcpListHTTPServer(t)
	const urlSecret = "list-url-secret"
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"healthy": map[string]any{"url": httpServer.URL + "?token=" + urlSecret, "timeout": 5},
		"broken":  map[string]any{"command": filepath.Join(base, "missing-mcp-command"), "args": []string{"argument-secret"}, "timeout": 5},
		"off":     map[string]any{"command": filepath.Join(base, "disabled-mcp-command"), "enabled": false},
	})

	var out bytes.Buffer
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatalf("list failed: %v\n%s", err, out.String())
	}
	text := out.String()
	for name, state := range map[string]string{"healthy": "ready", "broken": "failed", "off": "disabled"} {
		row := findMCPOutputRow(text, name)
		fields := strings.Fields(row)
		if len(fields) < 4 || fields[0] != "user" || fields[3] != state {
			t.Errorf("row for %q = %q, want state %q", name, row, state)
		}
	}
	if requests.Load() == 0 {
		t.Error("health check did not contact the reachable server")
	}
	for _, secret := range []string{urlSecret, "argument-secret", "missing-mcp-command", "disabled-mcp-command"} {
		if strings.Contains(text, secret) {
			t.Errorf("listing exposed %q:\n%s", secret, text)
		}
	}
}

func TestMCPListOutputsSanitizeConfigAndStderr(t *testing.T) {
	base := t.TempDir()
	agentDir := filepath.Join(base, "agent")
	cwd := filepath.Join(base, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	httpServer, _ := mcpListHTTPServer(t)
	const (
		urlSentinel       = "url-sentinel-value"
		argumentSentinel  = "argument-sentinel-value"
		environmentSecret = "environment-sentinel-value"
		headerSentinel    = "header-sentinel-value"
		stderrSentinel    = "stderr-sentinel-value"
		commandSentinel   = "command-sentinel-value"
		nameSentinel      = "invalid-name-sentinel!"
		fieldSentinel     = "invalid-field-sentinel-value"
	)
	// The server starts in the fixture workspace, not the test runner's cwd.
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stderrMarker := filepath.Join(base, "stderr-server-started")
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"healthy": map[string]any{
			"url":     httpServer.URL + "?token=" + urlSentinel,
			"timeout": 5,
			"headers": map[string]string{"X-Token": headerSentinel},
		},
		"broken": map[string]any{
			"command": filepath.Join(base, commandSentinel),
			"args":    []string{argumentSentinel},
			"env":     map[string]string{"TOKEN": environmentSecret},
			"timeout": 5,
		},
		"off": map[string]any{"command": commandSentinel, "enabled": false},
		"stderr": map[string]any{
			"command": fixture,
			"args":    []string{"-test.run=^TestMCPListStdioFixture$"},
			"env":     map[string]string{"PSI_MCP_LIST_HELPER": "1", "PSI_MCP_LIST_MARKER": stderrMarker, "PSI_MCP_LIST_STDERR": stderrSentinel},
			"timeout": 5,
		},
		nameSentinel: map[string]any{"command": commandSentinel},
		"bad-field":  map[string]any{"command": commandSentinel, "exposure": fieldSentinel},
	})
	var cliOutput bytes.Buffer
	if err := runMCPListCLI(cwd, agentDir, "test", &cliOutput); err != nil {
		t.Fatalf("CLI listing failed: %v\n%s", err, cliOutput.String())
	}
	if row := findMCPOutputRow(cliOutput.String(), "stderr"); !strings.Contains(row, "ready") {
		t.Fatalf("stderr fixture row = %q", row)
	}
	if data, err := os.ReadFile(stderrMarker); err != nil || string(data) != "started" {
		t.Fatalf("stderr fixture did not start: %v: %q", err, data)
	}

	r := testRuntimeWithCwd(t, cwd)
	r.agentDir = agentDir
	r.projectTrust = projectTrusted
	manager := mcp.NewManager(mcp.Options{Input: r.mcpInput()})
	manager.Start()
	r.mcpAccount = &mcpAccount{current: manager}
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if snapshot, settled := manager.WaitSettled(ctx); !settled || snapshot == nil {
		t.Fatalf("interactive manager did not settle: %+v", snapshot)
	}
	var panelOutput bytes.Buffer
	if _, err := r.handleMCPCommand("", &panelOutput); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{cliOutput.String(), panelOutput.String()} {
		if !strings.Contains(findMCPOutputRow(output, "healthy"), "ready") || !strings.Contains(output, "configuration contains invalid entries") {
			t.Fatalf("expected a healthy HTTP server beside a safe diagnostic: %q", output)
		}
	}
	combined := cliOutput.String() + panelOutput.String()
	for _, sentinel := range []string{urlSentinel, argumentSentinel, environmentSecret, headerSentinel, stderrSentinel, commandSentinel, nameSentinel, fieldSentinel} {
		if strings.Contains(combined, sentinel) {
			t.Errorf("MCP output exposed %q:\n%s", sentinel, combined)
		}
	}
}

func TestMCPListCLIShowsUntrustedProjectWithoutStartingIt(t *testing.T) {
	base := t.TempDir()
	agentDir := filepath.Join(base, "agent")
	cwd := filepath.Join(base, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	httpServer, requests := mcpListHTTPServer(t)
	projectPath := filepath.Join(cwd, ".pi", "mcp.json")
	writeMCPListConfig(t, projectPath, map[string]any{
		"project-demo": map[string]any{"url": httpServer.URL, "timeout": 5},
	})

	var out bytes.Buffer
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatalf("list failed: %v\n%s", err, out.String())
	}
	text := out.String()
	if !strings.Contains(text, "project-demo") || !strings.Contains(text, "untrusted") || !strings.Contains(text, "project") {
		t.Fatalf("untrusted project listing = %q", text)
	}
	if requests.Load() != 0 {
		t.Fatalf("untrusted project server was contacted %d times", requests.Load())
	}

	trusted := true
	if err := newProjectTrustStore(agentDir).setMany([]projectTrustUpdate{{path: canonicalTrustPath(cwd), decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatalf("trusted list failed: %v\n%s", err, out.String())
	}
	text = out.String()
	if !strings.Contains(text, "project-demo") || !strings.Contains(text, "ready") {
		t.Fatalf("trusted project listing = %q", text)
	}
	if requests.Load() == 0 {
		t.Fatal("trusted project server was not checked")
	}
}

func TestMCPListCLIConfigReadErrorsAreNotEmptySuccess(t *testing.T) {
	base := t.TempDir()
	cwd := filepath.Join(base, "work")
	agentDir := filepath.Join(base, "agent")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{})
	var out bytes.Buffer
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err != nil {
		t.Fatalf("empty config failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "no servers configured") {
		t.Fatalf("empty config output = %q", out.String())
	}

	path := filepath.Join(agentDir, "mcp.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err == nil || !strings.Contains(err.Error(), "configuration error (json)") {
		t.Fatalf("malformed config error = %v", err)
	}
	if strings.Contains(out.String(), "no servers configured") {
		t.Fatalf("malformed config reported empty success: %q", out.String())
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runMCPListCLI(cwd, agentDir, "test", &out); err == nil {
		t.Fatal("unreadable config succeeded")
	}
	if strings.Contains(out.String(), "no servers configured") {
		t.Fatalf("unreadable config reported empty success: %q", out.String())
	}
}

func TestMCPListCLIContextCancellationWaitsForServerCleanup(t *testing.T) {
	base := t.TempDir()
	agentDir := filepath.Join(base, "agent")
	cwd := filepath.Join(base, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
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
	defer func() {
		close(release)
		httpServer.Close()
	}()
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
	base := t.TempDir()
	agentDir := filepath.Join(base, "agent")
	cwd := filepath.Join(base, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	handled, err := runMCPCLI([]string{"mcp"}, cwd, agentDir, "test", &out)
	if !handled || err != nil {
		t.Fatalf("bare mcp handled=%v err=%v", handled, err)
	}
	if !strings.Contains(out.String(), "no servers configured") {
		t.Fatalf("bare mcp output = %q", out.String())
	}
	out.Reset()
	handled, err = runMCPCLI([]string{"mcp", "--help"}, cwd, agentDir, "test", &out)
	if handled || err != nil {
		t.Fatalf("top-level help dispatch handled=%v err=%v", handled, err)
	}
	handled, err = runMCPCLI([]string{"mcp", "unknown"}, cwd, agentDir, "test", &out)
	if handled || err != nil {
		t.Fatalf("unknown subcommand changed base dispatch: handled=%v err=%v", handled, err)
	}
	handled, err = runMCPCLI([]string{"mcp", "list", "extra"}, cwd, agentDir, "test", &out)
	if handled || err != nil {
		t.Fatalf("non-exact list command started a health check: handled=%v err=%v", handled, err)
	}
	handled, err = runMCPCLI([]string{"prompt"}, cwd, agentDir, "test", &out)
	if handled || err != nil {
		t.Fatalf("non-mcp prompt handled=%v err=%v", handled, err)
	}
}

func TestMCPListCLIOutputFailurePreventsHealthCheck(t *testing.T) {
	server, requests := mcpListHTTPServer(t)
	agentDir := t.TempDir()
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"demo": map[string]any{"url": server.URL},
	})
	reader, writer := io.Pipe()
	reader.Close()
	defer writer.Close()
	if err := runMCPListCLIContext(t.Context(), t.TempDir(), agentDir, "test", writer); err != io.ErrClosedPipe || requests.Load() != 0 {
		t.Fatalf("closed output: err=%v, requests=%d", err, requests.Load())
	}
}

func TestMCPListAlreadyCancelledDoesNotStartServer(t *testing.T) {
	server, requests := mcpListHTTPServer(t)
	agentDir := t.TempDir()
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"demo": map[string]any{"url": server.URL},
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	err := runMCPListCLIContext(ctx, t.TempDir(), agentDir, "test", &out)
	if err == nil || requests.Load() != 0 || strings.Contains(out.String(), "checking server health") {
		t.Fatalf("cancelled check started: %v, %d requests, %q", err, requests.Load(), out.String())
	}
}

func TestMCPCommandLoadErrorIsNotEmptySuccess(t *testing.T) {
	r := testRuntime(t)
	if err := os.WriteFile(filepath.Join(r.agentDir, "mcp.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := mcp.NewManager(mcp.Options{Input: r.mcpInput()})
	r.mcpAccount = &mcpAccount{current: manager}
	manager.Start()
	defer manager.Wait()
	defer manager.Stop()
	if _, ok := manager.WaitSettled(t.Context()); !ok {
		t.Fatal("failed config read did not settle")
	}
	var out bytes.Buffer
	if _, err := r.handleMCPCommand("", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "reload error (json)") || strings.Contains(out.String(), "no servers configured") {
		t.Fatalf("incorrect status after load failure: %q", out.String())
	}
}

func TestMCPCommandListsLoadedEmptySnapshotWithoutRereading(t *testing.T) {
	r := testRuntime(t)
	r.projectTrust = projectTrusted
	manager := mcp.NewManager(mcp.Options{Input: r.mcpInput()})
	manager.Start()
	r.mcpAccount = &mcpAccount{current: manager}
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	snapshot, settled := manager.WaitSettled(ctx)
	if !settled || snapshot == nil || !snapshot.ConfigLoaded || len(snapshot.Servers) != 0 {
		t.Fatalf("empty config snapshot = %+v, settled=%v", snapshot, settled)
	}
	writeMCPListConfig(t, filepath.Join(r.agentDir, "mcp.json"), map[string]any{
		"appeared-later": map[string]any{"command": "fixture"},
	})
	var out bytes.Buffer
	if _, err := r.handleMCPCommand("", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no servers configured") || strings.Contains(out.String(), "appeared-later") {
		t.Fatalf("loaded empty snapshot was reread: %q", out.String())
	}
}

func TestReadMCPConfigRowsRejectsProjectSymlinkAndKeepsUserRow(t *testing.T) {
	base := t.TempDir()
	cwd := filepath.Join(base, "work")
	outside := filepath.Join(base, "outside")
	agentDir := filepath.Join(base, "agent")
	for _, dir := range []string{cwd, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"user-demo": map[string]any{"command": "fixture"},
	})
	writeMCPListConfig(t, filepath.Join(outside, "mcp.json"), map[string]any{
		"outside-target-sentinel": map[string]any{"command": "outside-command-sentinel"},
	})
	piDir := filepath.Join(cwd, ".pi")
	if err := os.Mkdir(piDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "mcp.json"), filepath.Join(piDir, "mcp.json")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	rows, warnings, err := readMCPConfigRows(mcp.Input{UserPath: filepath.Join(agentDir, "mcp.json"), ProjectPath: filepath.Join(piDir, "mcp.json"), ProjectTrusted: false, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "user-demo" || rows[0].Source != "user" {
		t.Fatalf("rows after project symlink rejection = %+v", rows)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "project configuration warning (io)") {
		t.Fatalf("project symlink warning = %q", warnings)
	}
	for _, warning := range warnings {
		if strings.Contains(warning, "sentinel") {
			t.Fatalf("project symlink warning leaked target data: %q", warning)
		}
	}
}

func TestMCPCommandListsUntrustedReplacementBesideLiveUser(t *testing.T) {
	r := testRuntime(t)
	r.projectTrust = projectUntrusted
	userPath := filepath.Join(r.agentDir, "mcp.json")
	writeMCPListConfig(t, userPath, map[string]any{
		"same": map[string]any{"command": "unused-user-command", "enabled": false},
	})
	writeMCPListConfig(t, filepath.Join(r.store.Cwd(), ".pi", "mcp.json"), map[string]any{
		"same": map[string]any{"url": "http://127.0.0.1:1/mcp"},
	})
	manager := mcp.NewManager(mcp.Options{Input: r.mcpInput()})
	manager.Start()
	r.mcpAccount = &mcpAccount{current: manager}
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if snapshot, settled := manager.WaitSettled(ctx); !settled || snapshot == nil {
		t.Fatalf("user manager did not settle: %+v", snapshot)
	}
	// A later edit must not affect either the live user row or display-only project rows.
	if err := os.WriteFile(userPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := r.handleMCPCommand("", &out); err != nil {
		t.Fatal(err)
	}
	var userRow, projectRow string
	for _, line := range strings.Split(out.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[1] != "same" {
			continue
		}
		if fields[0] == "user" {
			userRow = line
		} else if fields[0] == "project" {
			projectRow = line
		}
	}
	if !strings.Contains(userRow, "disabled") || !strings.Contains(projectRow, "untrusted (not checked)") {
		t.Fatalf("same-name live rows missing user and project states: %q", out.String())
	}
}

func TestReadMCPConfigRowsShowsUntrustedFullReplacementSeparately(t *testing.T) {
	base := t.TempDir()
	cwd := filepath.Join(base, "work")
	agentDir := filepath.Join(base, "agent")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"same": map[string]any{"command": "user-command"},
	})
	writeMCPListConfig(t, filepath.Join(cwd, ".pi", "mcp.json"), map[string]any{
		"same": map[string]any{"url": "http://127.0.0.1:1/mcp"},
	})
	rows, _, err := readMCPConfigRows(mcp.Input{UserPath: filepath.Join(agentDir, "mcp.json"), ProjectPath: filepath.Join(cwd, ".pi", "mcp.json"), ProjectTrusted: false, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]bool{}
	for _, row := range rows {
		states[row.Source+":"+row.State] = true
	}
	if len(rows) != 2 || !states["user:configured"] || !states["project:untrusted"] {
		t.Fatalf("same-name user and project display rows = %+v", rows)
	}
}

func TestReadMCPConfigRowsPreservesUserRowOnMalformedProject(t *testing.T) {
	base := t.TempDir()
	cwd := filepath.Join(base, "work")
	agentDir := filepath.Join(base, "agent")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeMCPListConfig(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"user-demo": map[string]any{"command": "fixture"},
	})
	projectPath := filepath.Join(cwd, ".pi", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(projectPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectPath, []byte(`{"sentinel-project-data":`), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, warnings, err := readMCPConfigRows(mcp.Input{UserPath: filepath.Join(agentDir, "mcp.json"), ProjectPath: projectPath, ProjectTrusted: false, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "user-demo" {
		t.Fatalf("malformed project removed user row: %+v", rows)
	}
	if len(warnings) != 1 || warnings[0] != "project configuration warning (json)" {
		t.Fatalf("malformed project warning = %q", warnings)
	}
}

func TestMCPCommandListsConfiguredServersBeforeManagerLoad(t *testing.T) {
	r := testRuntime(t)
	r.projectTrust = projectUntrusted
	writeMCPListConfig(t, filepath.Join(r.agentDir, "mcp.json"), map[string]any{
		"user-demo": map[string]any{"command": "fixture"},
	})
	projectPath := filepath.Join(r.store.Cwd(), ".pi", "mcp.json")
	writeMCPListConfig(t, projectPath, map[string]any{
		"project-demo": map[string]any{"command": "fixture"},
	})
	manager := mcp.NewManager(mcp.Options{Input: r.mcpInput()})
	r.mcpAccount = &mcpAccount{current: manager}
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	userPath := filepath.Join(r.agentDir, "mcp.json")
	if err := os.WriteFile(userPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.options.NoMCP = true
	var disabled bytes.Buffer
	if _, err := r.handleMCPCommand("", &disabled); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(disabled.String(), "disabled by --no-mcp") || manager.Snapshot().ConfigLoaded {
		t.Fatalf("--no-mcp performed a display read: %q, snapshot=%+v", disabled.String(), manager.Snapshot())
	}
	r.options.NoMCP = false
	writeMCPListConfig(t, userPath, map[string]any{"user-demo": map[string]any{"command": "fixture"}})

	var out bytes.Buffer
	if _, err := r.handleMCPCommand("", &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"user-demo", "configured", "project-demo", "untrusted (not checked)"} {
		if !strings.Contains(text, want) {
			t.Errorf("/mcp before config load missing %q:\n%s", want, text)
		}
	}
}

func TestReadMCPConfigRowsLeavesPartialProjectOverrideQuiet(t *testing.T) {
	base := t.TempDir()
	userPath := filepath.Join(base, "agent", "mcp.json")
	writeMCPListConfig(t, userPath, map[string]any{
		"demo": map[string]any{"command": "fixture"},
	})
	projectPath := filepath.Join(base, "work", ".pi", "mcp.json")
	writeMCPListConfig(t, projectPath, map[string]any{
		"demo":  map[string]any{"enabled": false},
		"other": map[string]any{"command": "fixture"},
	})
	rows, warnings, err := readMCPConfigRows(mcp.Input{UserPath: userPath, ProjectPath: projectPath, Cwd: filepath.Join(base, "work")})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Name != "demo" || rows[0].Source != "user" || rows[0].State != "configured" || rows[1].Name != "other" || rows[1].State != "untrusted" {
		t.Fatalf("untrusted partial override rows = %+v", rows)
	}
	if len(warnings) != 0 {
		t.Fatalf("partial override produced warnings: %q", warnings)
	}
}
