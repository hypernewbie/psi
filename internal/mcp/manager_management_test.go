package mcp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/tools"
)

func TestManagerRemovedRouteStaysStale(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp.json")
	writeConfig := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := `{"mcpServers":{"fixture":{` + testServerConfigFields("basic") + `}}}`
	writeConfig(entry)
	manager := NewManager(Options{Input: Input{UserPath: path, Cwd: dir, ReadAvailable: true}})
	manager.Start()
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	initial := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		_, ok := snapshot.Find("mcp__fixture__echo")
		return ok
	})
	old, _ := initial.Find("mcp__fixture__echo")

	writeConfig(`{"mcpServers":{}}`)
	manager.Reload(Input{UserPath: path, Cwd: dir, ReadAvailable: true})
	awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		_, ok := snapshot.Find(old.Name)
		return !ok
	})

	writeConfig(entry)
	manager.Reload(Input{UserPath: path, Cwd: dir, ReadAvailable: true})
	var replacement Tool
	awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		var ok bool
		replacement, ok = snapshot.Find(old.Name)
		return ok && replacement.Epoch != old.Epoch
	})
	stale := manager.Call(context.Background(), old, tools.Invocation{Name: old.Name, Arguments: map[string]any{"text": "old"}})
	if !stale.IsError {
		t.Fatalf("pre-removal route reached replacement: %+v", stale)
	}
	fresh := manager.Call(context.Background(), replacement, tools.Invocation{Name: replacement.Name, Arguments: map[string]any{"text": "new"}})
	if fresh.IsError || len(fresh.Content) != 1 || fresh.Content[0].Text != "new" {
		t.Fatalf("replacement route = %+v", fresh)
	}
}

func testServerConfigFields(fixture string) string {
	return `"command":` + jsonQuote(os.Args[0]) + `,"args":["-test.run=^TestMCPHelperProcess$"],"env":{"PSI_MCP_HELPER":"1","PSI_MCP_FIXTURE":` + jsonQuote(fixture) + `},"timeout":5`
}

func awaitMCPTestSnapshot(t *testing.T, manager *Manager, ready func(*Snapshot) bool) *Snapshot {
	t.Helper()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		snapshot := manager.Snapshot()
		if ready(snapshot) {
			return snapshot
		}
		select {
		case <-manager.snapshotChange:
		case <-timer.C:
			t.Fatalf("manager snapshot condition not reached: %+v", snapshot)
		}
	}
}
