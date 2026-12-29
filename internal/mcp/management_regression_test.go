package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hypernewbie/psi/internal/fileutil"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/tools"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestManagerManagementReloadPreservesUnchangedSibling(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp.json")
	const variable = "PSI_MCP_MANAGEMENT_TEST_TOKEN"
	t.Setenv(variable, "initial")
	config := `{"mcpServers":{"fixture":{"command":` + jsonQuote(os.Args[0]) + `,"args":["-test.run=^TestMCPHelperProcess$"],"env":{"PSI_MCP_HELPER":"1","PSI_MCP_FIXTURE":"basic","TOKEN":"${` + variable + `}"},"timeout":5}}}`
	writeTestFile(t, dir, "mcp.json", config)

	server := sdk.NewServer(&sdk.Implementation{Name: "management-sibling", Version: "1"}, nil)
	server.AddTool(sdkTool("probe", "Probe", map[string]any{"type": "object"}), func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "added"}}}, nil
	})
	httpServer := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer httpServer.Close()

	input := Input{UserPath: path, Cwd: dir, ReadAvailable: true}
	manager := NewManager(Options{Input: input})
	manager.Start()
	defer func() { manager.Stop(); manager.Wait() }()
	initial := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		return hasReadyMCPTool(snapshot, "mcp__fixture__echo")
	})
	fixtureTool, ok := initial.Find("mcp__fixture__echo")
	if !ok {
		t.Fatal("sibling tool missing before management edit")
	}
	// An explicit reload would pick up the new value and replace the route.
	// A management edit keeps the sibling's resolved environment and the
	// automatic reconnects it has already used.
	t.Setenv(variable, "changed")
	manager.mu.Lock()
	manager.servers["fixture"].reconnects = maxReconnects
	manager.mu.Unlock()

	if err := AddServer(context.Background(), path, Server{Name: "added", Transport: TransportHTTP, URL: httpServer.URL}); err != nil {
		t.Fatal(err)
	}
	manager.ReloadManagement(input)
	awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		found := false
		for _, item := range snapshot.Servers {
			if item.Name == "added" {
				found = true
			}
		}
		tool, ok := snapshot.Find(fixtureTool.Name)
		return found && ok && tool.Epoch == fixtureTool.Epoch
	})
	manager.mu.Lock()
	reconnects := manager.servers["fixture"].reconnects
	manager.mu.Unlock()
	if reconnects != maxReconnects {
		t.Fatalf("management edit reset the sibling's reconnect budget: used %d, want %d", reconnects, maxReconnects)
	}
	if result := manager.Call(context.Background(), fixtureTool, tools.Invocation{Name: fixtureTool.Name, Arguments: map[string]any{"text": "still-live"}}); result.IsError || len(result.Content) != 1 || result.Content[0].Text != "still-live" {
		t.Fatalf("unchanged sibling route after management edit = %+v", result)
	}
}

func TestManagerManagementReloadKeepsPendingExplicitReload(t *testing.T) {
	for _, phase := range []string{"queued", "in flight"} {
		t.Run(phase, func(t *testing.T) {
			manager := NewManager(Options{})
			defer manager.Stop()
			manager.Reload(Input{})
			if phase == "in flight" {
				// The worker took the request but has not applied it.
				dequeueManagementTestReload(t, manager)
			}
			latest := Input{Cwd: t.TempDir()}
			manager.ReloadManagement(latest)
			request := dequeueManagementTestReload(t, manager)
			effective := latest
			effective.OAuthTimeouts = effective.OAuthTimeouts.WithDefaults()
			if request.input != effective || request.management {
				t.Fatalf("coalesced request = %+v, want a full reload of the latest input", request)
			}
			manager.applyReload(request)
			manager.ReloadManagement(latest)
			if !dequeueManagementTestReload(t, manager).management {
				t.Fatal("a settled explicit reload affected the next management edit")
			}
		})
	}
}

func dequeueManagementTestReload(t *testing.T, manager *Manager) reloadRequest {
	t.Helper()
	select {
	case request := <-manager.reloads:
		return request
	default:
		t.Fatal("no reload queued")
		return reloadRequest{}
	}
}

func TestMCPConfigEditRejectsReplacedTarget(t *testing.T) {
	dir := t.TempDir()
	path := writeTestFile(t, dir, "mcp.json", `{"mcpServers":{}}`)
	before, err := readEditTarget(path, true)
	if err != nil || before.info == nil {
		t.Fatalf("read target = exists %v, err %v", before.info != nil, err)
	}
	defer secretmem.Wipe(before.data)
	parentInfo, err := fileutil.SnapshotDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	backup := path + ".observed"
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before.data, before.info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	err = writeEditedConfig(path, dir, parentInfo, before, []byte(`{"mcpServers":{"new":{"command":"fixture"}}}`), func() bool { return true })
	if ErrorClass(err) != "changed" {
		t.Fatalf("replacement with identical bytes returned %v, want changed", err)
	}
	assertFileBytes(t, path, before.data)
}
