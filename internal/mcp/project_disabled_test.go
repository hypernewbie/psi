package mcp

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
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypernewbie/psi/internal/tools"
)

func TestProjectDisabledStartup(t *testing.T) {
	dir := t.TempDir()
	var requests atomic.Int64
	server := sdk.NewServer(&sdk.Implementation{Name: "project-disabled-fixture", Version: "1"}, nil)
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	config := `{"mcpServers":{` +
		`"alpha":{"type":"http","url":` + jsonQuote(endpoint.URL) + `,"exposure":"direct","timeout":5},` +
		`"fixed":{"command":"psi-missing-fixture","enabled":false}` +
		`}}`
	userPath := writeTestFile(t, dir, "mcp.json", config)
	input := Input{UserPath: userPath, Cwd: dir, ReadAvailable: true}
	preference := map[string]bool{"alpha": true}
	manager := NewManager(Options{Input: input, ProjectDisabled: preference})
	preference["alpha"] = false
	preference["fixed"] = true
	manager.Reload(input)
	manager.applyReload(dequeueManagementTestReload(t, manager))

	snapshot := manager.Snapshot()
	if len(snapshot.Servers) != 2 || len(snapshot.Tools) != 0 {
		t.Fatalf("startup snapshot = %+v, want two rows and no routes", snapshot)
	}
	byName := map[string]ServerStatus{}
	for _, status := range snapshot.Servers {
		byName[status.Name] = status
	}
	alpha := byName["alpha"]
	if alpha.State != serverStateDisabled || !alpha.ConfigEnabled || !alpha.ProjectDisabled ||
		alpha.Source != "user" || alpha.EnabledSource != "" || alpha.Exposed != 0 || alpha.Discovered != 0 {
		t.Fatalf("project-disabled row = %+v", alpha)
	}
	manager.mu.Lock()
	state := manager.servers["alpha"]
	noSetup := state != nil && !state.setupActive && state.conn == nil && len(state.catalog) == 0 && state.status == serverStateDisabled
	pending := manager.pending
	manager.mu.Unlock()
	if !noSetup || pending != 0 {
		t.Fatalf("project-disabled target started work: noSetup=%v pending=%d", noSetup, pending)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("project-disabled target sent %d requests", got)
	}

	fixed := byName["fixed"]
	if fixed.State != serverStateDisabled || fixed.ConfigEnabled || fixed.EnabledSource != "user" || fixed.ProjectDisabled {
		t.Fatalf("config-off row = %+v", fixed)
	}
	if manager.SetProjectDisabled("fixed", false) {
		t.Fatal("config-off row accepted Enable")
	}
	if !manager.SetProjectDisabled("alpha", true) {
		t.Fatal("already-disabled row refused a valid disable")
	}
	manager.mu.Lock()
	idle := !manager.servers["alpha"].setupActive && manager.pending == 0
	manager.mu.Unlock()
	if !idle {
		t.Fatal("already-disabled request started work")
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("requests after startup = %d, want 0", got)
	}
}

// projectDisabledFixture serves distinct loopback endpoint paths and counts
// initialize requests per path across reconnects.
type projectDisabledFixture struct {
	server *httptest.Server
	mu     sync.Mutex
	paths  map[string]*projectDisabledEndpoint
}

type projectDisabledEndpoint struct {
	handler     http.Handler
	initializes atomic.Int64
}

func newProjectDisabledFixture(t *testing.T) *projectDisabledFixture {
	t.Helper()
	fixture := &projectDisabledFixture{paths: map[string]*projectDisabledEndpoint{}}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		endpoint := fixture.paths[r.URL.Path]
		fixture.mu.Unlock()
		if endpoint == nil {
			http.NotFound(w, r)
			return
		}
		endpoint.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *projectDisabledFixture) Add(path string) string {
	server := sdk.NewServer(&sdk.Implementation{Name: "project-disabled" + strings.ReplaceAll(path, "/", "-"), Version: "1"}, nil)
	server.AddTool(&sdk.Tool{
		Name:        "echo",
		Description: "Echo text",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
	}, func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var args struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: args.Text}}}, nil
	})
	endpoint := &projectDisabledEndpoint{}
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	endpoint.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Body != nil {
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body.Close()
			if err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var probe struct {
				Method string `json:"method"`
			}
			_ = json.Unmarshal(body, &probe)
			if probe.Method == "initialize" {
				endpoint.initializes.Add(1)
			}
		}
		mcpHandler.ServeHTTP(w, r)
	})
	f.mu.Lock()
	f.paths[path] = endpoint
	f.mu.Unlock()
	return f.server.URL + path
}

func (f *projectDisabledFixture) InitializeCount(path string) int64 {
	f.mu.Lock()
	endpoint := f.paths[path]
	f.mu.Unlock()
	if endpoint == nil {
		return 0
	}
	return endpoint.initializes.Load()
}

func projectDisabledHTTPEntry(name, url string) string {
	return fmt.Sprintf(`%q:{"type":"http","url":%s,"exposure":"direct","timeout":30}`, name, jsonQuote(url))
}

func projectDisabledHeaderEntry(name, url, headerValue string) string {
	return fmt.Sprintf(`%q:{"type":"http","url":%s,"headers":{"X-Marker":%s},"exposure":"direct","timeout":30}`, name, jsonQuote(url), jsonQuote(headerValue))
}

func writeProjectDisabledConfig(t *testing.T, path string, entries ...string) {
	t.Helper()
	writeTestFile(t, filepath.Dir(path), filepath.Base(path), `{"mcpServers":{`+strings.Join(entries, ",")+`}}`)
}

func findProjectDisabledStatus(t *testing.T, snapshot *Snapshot, name string) ServerStatus {
	t.Helper()
	if snapshot == nil {
		t.Fatal("nil snapshot")
	}
	for _, status := range snapshot.Servers {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("server %q missing from snapshot %+v", name, snapshot.Servers)
	return ServerStatus{}
}

func TestSetProjectDisabledIsolation(t *testing.T) {
	dir := t.TempDir()
	fixture := newProjectDisabledFixture(t)
	targetURL := fixture.Add("/target-a")
	siblingURL := fixture.Add("/sibling-a")
	configPath := filepath.Join(dir, "mcp.json")
	writeProjectDisabledConfig(t, configPath,
		projectDisabledHTTPEntry("target", targetURL),
		projectDisabledHTTPEntry("sibling", siblingURL))
	input := Input{UserPath: configPath, Cwd: dir, ReadAvailable: true}
	manager := NewManager(Options{Input: input})
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	manager.Reload(input)
	manager.applyReload(dequeueManagementTestReload(t, manager))
	initial := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		_, hasTarget := snapshot.Find("mcp__target__echo")
		_, hasSibling := snapshot.Find("mcp__sibling__echo")
		return hasTarget && hasSibling
	})
	targetTool, _ := initial.Find("mcp__target__echo")
	siblingTool, _ := initial.Find("mcp__sibling__echo")
	siblingEpoch := siblingTool.Epoch

	// Load and prepare another config before disabling the target.
	cfg, err := LoadConfig(configPath, "", false)
	if err != nil {
		t.Fatal(err)
	}
	resolutions := manager.prepareReloadResolutions(cfg, input)
	if !manager.SetProjectDisabled("target", true) {
		t.Fatal("disable was refused")
	}
	manager.mu.Lock()
	manager.acceptConfigLockedMode(cfg, input, resolutions, false)
	manager.publishLocked()
	manager.mu.Unlock()

	snapshot := manager.Snapshot()
	status := findProjectDisabledStatus(t, snapshot, "target")
	if status.State != serverStateDisabled || !status.ProjectDisabled || !status.ConfigEnabled {
		t.Fatalf("target after later config accept = %+v, want disabled for project", status)
	}
	if _, ok := snapshot.Find("mcp__target__echo"); ok {
		t.Fatal("disabled target kept a published route")
	}
	if _, ok := snapshot.Find("mcp__sibling__echo"); !ok {
		t.Fatal("later config accept dropped the sibling route")
	}
	if result := manager.Call(context.Background(), targetTool, tools.Invocation{Name: targetTool.Name, Arguments: map[string]any{"text": "stale"}}); !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "stale") {
		t.Fatalf("captured target route after disable = %+v, want stale", result)
	}
	if result := manager.Call(context.Background(), siblingTool, tools.Invocation{Name: siblingTool.Name, Arguments: map[string]any{"text": "sibling-reply"}}); result.IsError || len(result.Content) != 1 || result.Content[0].Text != "sibling-reply" {
		t.Fatalf("original sibling route after disable = %+v", result)
	}

	if !manager.SetProjectDisabled("target", false) {
		t.Fatal("enable was refused")
	}
	refreshed := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		tool, ok := snapshot.Find("mcp__target__echo")
		return ok && tool.Epoch != targetTool.Epoch
	})
	refreshedTarget, ok := refreshed.Find("mcp__target__echo")
	if !ok || refreshedTarget.Epoch == targetTool.Epoch {
		t.Fatalf("enabled target route = %+v, want a new epoch", refreshedTarget)
	}
	refreshedSibling, ok := refreshed.Find("mcp__sibling__echo")
	if !ok || refreshedSibling.Epoch != siblingEpoch {
		t.Fatalf("sibling route changed epoch: got %+v, want epoch %d", refreshedSibling, siblingEpoch)
	}
}

func TestSetProjectDisabledReusesResolvedCommand(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "interpolation-marker")
	// The marker path reaches the interpolation shell as a redirect target, so
	// use forward slashes and quote the whole value as JSON.
	interpolation := "!printf x >> " + filepath.ToSlash(marker)
	fixture := newProjectDisabledFixture(t)
	targetURL := fixture.Add("/target")
	configPath := filepath.Join(dir, "mcp.json")
	writeProjectDisabledConfig(t, configPath, projectDisabledHeaderEntry("target", targetURL, interpolation))
	input := Input{UserPath: configPath, Cwd: dir, ReadAvailable: true}
	manager := NewManager(Options{Input: input})
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	manager.Reload(input)
	manager.applyReload(dequeueManagementTestReload(t, manager))
	initial := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		_, ok := snapshot.Find("mcp__target__echo")
		return ok
	})
	initialTool, _ := initial.Find("mcp__target__echo")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "x" {
		t.Fatalf("marker after initial resolution = %q, %v; want x", data, err)
	}

	if !manager.SetProjectDisabled("target", true) || !manager.SetProjectDisabled("target", false) {
		t.Fatal("warm toggle was refused")
	}
	awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		tool, ok := snapshot.Find("mcp__target__echo")
		return ok && tool.Epoch != initialTool.Epoch
	})
	if data, err := os.ReadFile(marker); err != nil || string(data) != "x" {
		t.Fatalf("marker after warm toggle = %q, %v; want x without a new resolution", data, err)
	}

	if !manager.SetProjectDisabled("target", true) {
		t.Fatal("cold disable was refused")
	}
	manager.Reload(input)
	manager.applyReload(dequeueManagementTestReload(t, manager))
	disabled := manager.Snapshot()
	status := findProjectDisabledStatus(t, disabled, "target")
	if status.State != serverStateDisabled || !status.ProjectDisabled {
		t.Fatalf("target after full reload while disabled = %+v", status)
	}
	if !manager.SetProjectDisabled("target", false) {
		t.Fatal("cold enable was refused")
	}
	awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		tool, ok := snapshot.Find("mcp__target__echo")
		return ok && tool.Epoch != initialTool.Epoch
	})
	if data, err := os.ReadFile(marker); err != nil || string(data) != "xx" {
		t.Fatalf("marker after full reload and enable = %q, %v; want xx", data, err)
	}
}

func TestSetProjectDisabledPolicyLoss(t *testing.T) {
	dir := t.TempDir()
	fixture := newProjectDisabledFixture(t)
	targetURL := fixture.Add("/target")
	projectDir := filepath.Join(dir, ".pi")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	projectPath := writeTestFile(t, projectDir, "mcp.json", `{"mcpServers":{`+projectDisabledHTTPEntry("target", targetURL)+`}}`)
	trusted := Input{ProjectPath: projectPath, ProjectTrusted: true, Cwd: dir, ReadAvailable: true}
	manager := NewManager(Options{Input: trusted})
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	manager.Reload(trusted)
	manager.applyReload(dequeueManagementTestReload(t, manager))
	awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		_, ok := snapshot.Find("mcp__target__echo")
		return ok && snapshot.ReloadError == "" && func() bool {
			for _, status := range snapshot.Servers {
				if status.Name == "target" {
					return status.Source == "project"
				}
			}
			return false
		}()
	})
	if !manager.SetProjectDisabled("target", true) {
		t.Fatal("disable was refused")
	}
	manager.mu.Lock()
	warm := manager.servers["target"]
	warmCached := warm != nil && warm.resolvedValid
	manager.mu.Unlock()
	if !warmCached {
		t.Fatal("disable did not preserve the warm resolution")
	}

	malformedUser := writeTestFile(t, dir, "bad-user.json", `{"mcpServers":`)
	untrusted := Input{UserPath: malformedUser, ProjectPath: projectPath, ProjectTrusted: false, Cwd: dir, ReadAvailable: true}
	manager.Reload(untrusted)
	manager.applyReload(dequeueManagementTestReload(t, manager))
	snapshot := manager.Snapshot()
	if snapshot.ReloadError == "" {
		t.Fatal("malformed reload did not report an error")
	}
	manager.mu.Lock()
	state := manager.servers["target"]
	cleared := state != nil && !state.resolvedValid && state.resolved.Name == "" && len(state.resolved.Env) == 0 && len(state.resolved.Headers) == 0
	stateAfter := ""
	if state != nil {
		stateAfter = state.status
	}
	manager.mu.Unlock()
	if !cleared {
		t.Fatal("policy loss kept the cached resolution while disabled")
	}
	if stateAfter != serverStateDisabled {
		t.Fatalf("inactive row after policy loss = %q, want disabled", stateAfter)
	}
	status := findProjectDisabledStatus(t, snapshot, "target")
	if status.State != serverStateDisabled || !status.ProjectDisabled {
		t.Fatalf("inactive row after policy loss = %+v", status)
	}

	if !manager.SetProjectDisabled("target", false) {
		t.Fatal("enable under denial was refused")
	}
	snapshot = manager.Snapshot()
	status = findProjectDisabledStatus(t, snapshot, "target")
	if status.State != serverStateFailed || status.ErrorClass != "permission" {
		t.Fatalf("enable under denial status = %+v, want failed/permission", status)
	}
	if _, ok := snapshot.Find("mcp__target__echo"); ok {
		t.Fatal("enable under denial published a route")
	}
	manager.mu.Lock()
	state = manager.servers["target"]
	stillNoSetup := state != nil && !state.setupActive && state.conn == nil && len(state.catalog) == 0
	manager.mu.Unlock()
	if !stillNoSetup {
		t.Fatal("enable under denial started setup or kept a connection")
	}
	if got := fixture.InitializeCount("/target"); got != 1 {
		t.Fatalf("initialize requests under denial = %d, want 1", got)
	}
}
