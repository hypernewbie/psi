package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/tools"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestManagerHTTPManagementRemoval(t *testing.T) {
	t.Run("pending-initialize", func(t *testing.T) {
		initializeEntered := make(chan struct{})
		initializeCanceled := make(chan struct{})
		initializeRelease := make(chan struct{})
		var enterOnce, cancelOnce sync.Once
		server := httpFixture(t)
		mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
		httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read MCP request: %v", err)
				return
			}
			var request struct {
				Method string `json:"method"`
			}
			if r.Method == http.MethodPost && json.Unmarshal(body, &request) == nil && request.Method == "initialize" {
				enterOnce.Do(func() { close(initializeEntered) })
				select {
				case <-initializeRelease:
				case <-r.Context().Done():
					cancelOnce.Do(func() { close(initializeCanceled) })
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			mcpHandler.ServeHTTP(w, r)
		}))
		defer httpServer.Close()
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		input := Input{UserPath: path, Cwd: dir, ReadAvailable: true}
		data, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
			"pending": map[string]any{"url": httpServer.URL, "exposure": "direct", "timeout": 10},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		manager := NewManager(Options{Input: input})
		manager.Start()
		defer func() {
			close(initializeRelease)
			manager.Stop()
			manager.Wait()
		}()
		select {
		case <-initializeEntered:
		case <-time.After(10 * time.Second):
			t.Fatal("MCP initialize request did not reach its event gate")
		}
		if err := RemoveServer(context.Background(), path, "pending"); err != nil {
			t.Fatal(err)
		}
		manager.ReloadAfterRemoval(input, "user", "pending", true)
		awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
			return len(snapshot.Servers) == 0 && len(snapshot.Tools) == 0
		})
		select {
		case <-initializeCanceled:
		case <-time.After(10 * time.Second):
			t.Fatal("removal did not cancel the pending initialize request")
		}
		if snapshot := manager.Snapshot(); len(snapshot.Servers) != 0 || len(snapshot.Tools) != 0 {
			t.Fatalf("late initialize reply republished the removed server: %+v", snapshot)
		}
	})

	t.Run("stalled-delete", func(t *testing.T) {
		deleteEntered := make(chan struct{})
		deleteRelease := make(chan struct{})
		var releaseOnce sync.Once
		var deleteOnce sync.Once
		var deletes atomic.Int32
		server := httpFixture(t)
		mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
		deleteServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				deletes.Add(1)
				if r.Header.Get("Mcp-Session-Id") == "" {
					http.Error(w, "missing session id", http.StatusBadRequest)
					return
				}
				deleteOnce.Do(func() { close(deleteEntered) })
				select {
				case <-deleteRelease:
				case <-r.Context().Done():
				}
				return
			}
			mcpHandler.ServeHTTP(w, r)
		}))
		defer deleteServer.Close()

		healthyServer := sdk.NewServer(&sdk.Implementation{Name: "healthy", Version: "1"}, nil)
		healthyServer.AddTool(sdkTool("echo", "Healthy sibling", map[string]any{"type": "object"}), func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "healthy"}}}, nil
		})
		healthyHTTP := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return healthyServer }, nil))
		defer healthyHTTP.Close()

		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		projectPath := filepath.Join(dir, "project-mcp.json")
		input := Input{UserPath: path, ProjectPath: projectPath, ProjectTrusted: true, Cwd: dir, ReadAvailable: true}
		data, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
			"delete":  map[string]any{"url": deleteServer.URL, "exposure": "direct", "timeout": 10},
			"healthy": map[string]any{"url": healthyHTTP.URL, "exposure": "direct", "timeout": 10},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		manager := NewManager(Options{Input: input})
		manager.Start()
		defer func() {
			releaseOnce.Do(func() { close(deleteRelease) })
			manager.Stop()
			manager.Wait()
		}()
		initial := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
			return hasReadyMCPTool(snapshot, "mcp__delete__echo") && hasReadyMCPTool(snapshot, "mcp__healthy__echo")
		})
		healthyTool, ok := initial.Find("mcp__healthy__echo")
		if !ok {
			t.Fatal("healthy sibling tool missing before removal")
		}

		removedTool, ok := initial.Find("mcp__delete__echo")
		if !ok {
			t.Fatal("tool missing before removal")
		}
		// An unrelated malformed config must not keep this route callable.
		writeTestFile(t, dir, "project-mcp.json", `{"mcpServers":`)
		if err := RemoveServer(context.Background(), path, "delete"); err != nil {
			t.Fatal(err)
		}
		manager.ReloadAfterRemoval(input, "user", "delete", true)
		snapshot := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
			return snapshot.ReloadError != ""
		})
		if _, found := snapshot.Find(removedTool.Name); found || snapshot.ReloadError != "json" {
			t.Fatalf("malformed reload left the removed route or lost the diagnostic: %+v", snapshot)
		}
		if result := manager.Call(t.Context(), removedTool, tools.Invocation{Name: removedTool.Name}); !result.IsError || len(result.Content) != 1 || result.Content[0].Text != "MCP tool delete/echo is unavailable (stale)" {
			t.Fatalf("removed route after malformed reload = %+v", result)
		}

		select {
		case <-deleteEntered:
		case <-time.After(6 * time.Second):
			t.Fatal("management removal did not send the session DELETE")
		}
		result := manager.Call(context.Background(), healthyTool, tools.Invocation{Name: healthyTool.Name, Arguments: map[string]any{"text": "still-available"}})
		if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "healthy" {
			t.Fatalf("healthy sibling call during stalled DELETE = %+v", result)
		}
		releaseOnce.Do(func() { close(deleteRelease) })
		manager.Stop()
		manager.Wait()
		if got := deletes.Load(); got != 1 {
			t.Fatalf("session DELETE requests = %d, want exactly one", got)
		}
	})

	t.Run("preference-cleanup", func(t *testing.T) {
		dir := t.TempDir()
		input := Input{UserPath: filepath.Join(dir, "mcp.json"), Cwd: dir, ReadAvailable: true}
		makeManager := func(source string, disabled bool) *Manager {
			m := NewManager(Options{Input: input})
			if disabled {
				m.projectDisabled["target"] = true
			}
			m.servers["target"] = &serverState{
				cfg:    Server{Name: "target", Enabled: true, Source: source, ProjectDisabled: disabled},
				status: serverStateDisabled,
				epoch:  1,
			}
			m.order = []string{"target"}
			m.publishLocked()
			return m
		}
		for _, tc := range []struct {
			name         string
			liveSource   string
			removedScope string
			clear        bool
			wantServer   bool
			wantPref     bool
		}{
			{name: "matched cleanup failed", liveSource: "project", removedScope: "project", clear: false, wantServer: false, wantPref: true},
			{name: "matched cleanup succeeded", liveSource: "project", removedScope: "project", clear: true, wantServer: false, wantPref: false},
			{name: "different source cleanup succeeded", liveSource: "user", removedScope: "project", clear: true, wantServer: true, wantPref: false},
			{name: "different source cleanup failed", liveSource: "user", removedScope: "project", clear: false, wantServer: true, wantPref: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				manager := makeManager(tc.liveSource, true)
				defer func() {
					manager.Stop()
					manager.Wait()
				}()
				manager.ReloadAfterRemoval(input, tc.removedScope, "target", tc.clear)
				request := dequeueManagementTestReload(t, manager)
				if !request.management {
					t.Fatal("removal reload lost management mode")
				}
				present := false
				for _, status := range manager.Snapshot().Servers {
					if status.Name == "target" {
						present = true
					}
				}
				if present != tc.wantServer {
					t.Fatalf("target present = %v, want %v", present, tc.wantServer)
				}
				_, pref := manager.projectDisabled["target"]
				if pref != tc.wantPref {
					t.Fatalf("live preference = %v, want %v", pref, tc.wantPref)
				}
			})
		}
	})
}

func awaitMCPTestSnapshot(t *testing.T, manager *Manager, ready func(*Snapshot) bool) *Snapshot {
	t.Helper()
	watchdog := time.NewTimer(15 * time.Second)
	defer watchdog.Stop()
	for {
		snapshot := manager.Snapshot()
		if ready(snapshot) {
			return snapshot
		}
		select {
		case <-manager.snapshotChange:
		case <-watchdog.C:
			t.Fatalf("manager snapshot condition not reached: %+v", snapshot.Servers)
		}
	}
}

func hasReadyMCPTool(snapshot *Snapshot, name string) bool {
	if _, ok := snapshot.Find(name); !ok {
		return false
	}
	for _, server := range snapshot.Servers {
		if "mcp__"+server.Name+"__echo" == name {
			return server.State == serverStateReady
		}
	}
	return false
}
