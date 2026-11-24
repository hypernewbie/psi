package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hypernewbie/psi/internal/tools"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestManagerManagementReloadPreservesUnchangedSibling(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp.json")
	marker := filepath.ToSlash(filepath.Join(dir, "interpolation-marker"))
	interpolation := "!printf x >> " + marker
	config := `{"mcpServers":{"fixture":{"command":` + jsonQuote(os.Args[0]) + `,"args":["-test.run=^TestMCPHelperProcess$"],"env":{"PSI_MCP_HELPER":"1","PSI_MCP_FIXTURE":"basic","TOKEN":` + jsonQuote(interpolation) + `},"timeout":5}}}`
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
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	initial := waitServerState(t, manager, "fixture", serverStateReady)
	fixtureTool, ok := initial.Find("mcp__fixture__echo")
	if !ok {
		t.Fatal("sibling tool missing before management edit")
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "x" {
		t.Fatalf("sibling interpolation after initial setup = %q, %v", data, err)
	}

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
	if data, err := os.ReadFile(marker); err != nil || string(data) != "x" {
		t.Fatalf("management reload repeated unchanged sibling interpolation: %q, %v", data, err)
	}
	if result := manager.Call(context.Background(), fixtureTool, tools.Invocation{Name: fixtureTool.Name, Arguments: map[string]any{"text": "still-live"}}); result.IsError || len(result.Content) != 1 || result.Content[0].Text != "still-live" {
		t.Fatalf("unchanged sibling route after management edit = %+v", result)
	}
}

func TestMCPConfigEditRejectsReplacedTarget(t *testing.T) {
	dir := t.TempDir()
	path := writeTestFile(t, dir, "mcp.json", `{"mcpServers":{}}`)
	before, mode, targetInfo, exists, err := readEditTarget(path)
	if err != nil || !exists {
		t.Fatalf("read target = exists %v, err %v", exists, err)
	}
	parentInfo, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	backup := path + ".observed"
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, mode); err != nil {
		t.Fatal(err)
	}
	err = writeEditedConfig(path, dir, parentInfo, targetInfo, before, true, mode, []byte(`{"mcpServers":{"new":{"command":"fixture"}}}`), func() bool { return true })
	if err == nil {
		t.Fatal("replacement with identical bytes was accepted")
	}
	assertFileBytes(t, path, before)
}
